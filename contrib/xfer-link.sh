#!/usr/bin/env bash
#
# Two-station ARQ file transfer that cannot lie to you.
#
# bench-link.sh measures frames: one station transmits N times, the other
# counts what it heard. That is not a session. A transfer adds the thing that
# actually broke — rapid turnaround, where each station transmits, stops, and
# must decode the other's reply within an acknowledgement timeout — and an
# 800-byte file that moved 537 bytes and then dropped the link was invisible to
# a frame count, because every frame it *did* send arrived.
#
# The same rule as bench-link.sh applies and is the only reason either script
# exists: wait for conditions, never sleep for a guess, and refuse to print a
# number when a precondition fails. Three separate multi-hour hunts in this
# project were harness faults rather than modem faults.
#
# Both modems run with -v, so internal/arq's retry, timeout and undecodable
# frame logging is on the record whether the transfer succeeds or not. A clean
# transfer with six retries in the log is a different result from a clean
# transfer with none, and only one of them is worth trusting on a radio.
#
# Usage:
#   contrib/xfer-link.sh <rx-host> <tx-host> [bytes] [waveform] [mode]
#
# The direction matters and is the point of naming the hosts separately: OFDM
# demodulation costs several times what fsk1200 does, so the receiving station
# is the one that has to keep up. Run it both ways before concluding anything
# about the waveform.
#
# RXCALL and TXCALL, the callsigns of <rx-host> and <tx-host>, are required:
# each modem identifies as its own on the air, and the harness will not guess
# one. They name a role, so swap them when you run the link the other way
# round, and give them on the command line for each run rather than keeping
# them in an env file, where they would stay put when the hosts are swapped.
# Anything else that belongs to a bench can live in an env file; see
# contrib/bench.env.example.
set -uo pipefail

# Station details belong to a bench, not to this script.
BENCH_ENV=${STERNA_BENCH_ENV:-$HOME/.config/sterna/bench.env}
if [ -r "$BENCH_ENV" ]; then
  # shellcheck source=/dev/null
  . "$BENCH_ENV"
elif [ -n "${STERNA_BENCH_ENV:-}" ]; then
  echo "STERNA_BENCH_ENV=$STERNA_BENCH_ENV is not a readable file" >&2; exit 1
fi

die() { echo "PRECONDITION FAILED: $*" >&2; exit 1; }
# A callsign is pasted into a shell command run on the far host, so hold it to
# the characters a callsign has, and never let it start with "-", where it
# would read as a flag.
check_call() { # $1 variable name, $2 value
  case $2 in
    ''|-*|*[!A-Za-z0-9/-]*) die "$1='$2' is not a callsign (letters, digits, / and -, not starting with -)" ;;
  esac
}

RX_HOST=${1:?rx host, e.g. user@host-b.example}
TX_HOST=${2:?tx host, e.g. user@host-a.example}
# What goes on the air as each station's identification. There is no default: a
# placeholder here is transmitted as if it were a callsign, on any radio that
# is keyed, and a VOX radio keys with PTT left at "none".
RXCALL=${RXCALL:?set RXCALL to the receiving station callsign: it is what goes on the air (see contrib/bench.env.example)}
TXCALL=${TXCALL:?set TXCALL to the transmitting station callsign: it is what goes on the air (see contrib/bench.env.example)}
check_call RXCALL "$RXCALL"
check_call TXCALL "$TXCALL"
BYTES=${3:-800}
WAVE=${4:-fsk1200}
MODE=${5:-QPSK-1/2}
DEV=${DEV:-plughw:CARD=Device,DEV=0}
# Single-quoted so the tilde is not expanded here: the path is used on the
# remote hosts, and a bare ~ expands against the local home at assignment.
BIN=${BIN:-'$HOME/src/sterna/sterna'}
# How a modem is found and stopped on a station, by every name it can have
# there, BIN's own included: see modem-procs.sh.
. "$(dirname "$0")/modem-procs.sh" || exit 1
MODEM_PROCS=$(modem_procs "$BIN")
WINDOW=${WINDOW:-0}   # frames per transmission; 0 keeps the modem default
BLOCKS=${BLOCKS:-0}   # OFDM payload blocks per frame; 0 keeps the mode default
# Retry-driven rate control at both ends. Default 0 here even though the
# modem now defaults it on, because a harness that screens modes has to pin
# the mode it is screening — a ladder that steps down mid-run turns "this
# mode passed" into "some mode passed", which is not a result.
# Carrier profile. Both stations must be set the same — the profile is not
# negotiated and cannot be, so a mismatch is a dead link rather than a slow
# one, and neither end is told why. That is exactly the failure this harness
# should never produce by accident, hence one variable driving both ends.
# anyradio, matching the modem's own default and the other harnesses here.
# This said "narrow" long after the profiles were renamed, so the script could
# not run at all without an override -- loudly, at least: the modem refuses an
# unknown profile and lists the real ones.
PROFILE=${PROFILE:-anyradio}
# TXDelay for both stations, so the setting that costs the most airtime can be
# compared end to end rather than by counting one-way frames. Empty keeps the
# binary's own default.
TXDELAY=${TXDELAY:-}
# How each station keys its transmitter. "none" means VOX or receive-only and
# is right for a cabled bench, which is what this harness was written for -- and
# it was HARD-CODED, so the moment radios entered the loop the script keyed
# nothing, transmitted nothing, and reported "0 of N bytes" as though the link
# had failed. A plausible number from a broken setup costs more than an error
# message, so PTT is now settable and a run that hears nothing says so.
PTT=${PTT:-none}

# Per-station hardware, for a rig whose two ends are not the same interface.
# A Digirig Mobile keys on RTS ONLY -- its DTR pin and HID GPIO are physically
# unconnected -- so an AIOC's "dtr-rts" keys nothing and the run reads as a
# dead link. Its audio enumerates under a different card name too.
#
#   DEV=plughw:CARD=AllInOneCable,DEV=0   PTT=serial:/dev/ttyACM0:dtr-rts
#   DEV=plughw:CARD=digirig,DEV=0   PTT=serial:/dev/ttyUSB0:rts
DEV_RX=${DEV_RX:-$DEV}
DEV_TX=${DEV_TX:-$DEV}
PTT_RX=${PTT_RX:-$PTT}
PTT_TX=${PTT_TX:-$PTT}
ADAPT=${ADAPT:-0}
# Every run records under its own name. A fixed /tmp/xfer-rx.wav meant each
# run destroyed the previous run's evidence, and the recording that would have
# explained one failed run was overwritten by the run that came after it.
# Always explicit, never absent. Leaving the flag off used to mean "off"
# and now means "the modem's default", which changed to on: a screen written
# before that change would have silently stopped measuring what it named.
ADAPTFLAG="-adapt=false"
TXDELAYFLAG=""
[ -n "$TXDELAY" ] && TXDELAYFLAG="-txdelay $TXDELAY"
[ "$ADAPT" = 1 ] && ADAPTFLAG="-adapt=true"
STAMP=$(date +%Y%m%d-%H%M%S)

# The two bench hosts are not always on the same subnet as the machine running
# this, and a laptop that moves between networks loses the route to one of them
# while the other stays reachable. SSH_OPTS_RX and SSH_OPTS_TX are spliced into
# the ssh command for each end, so a jump host can be given for one of them
# without editing ~/.ssh/config:
#
#   SSH_OPTS_TX='-J user@jump.example' contrib/xfer-link.sh user@host-b.example user@host-a.example 800 ofdm
#
# Per-end rather than global because ssh refuses a jump host that is also the
# destination — "jumphost loop" — so one setting cannot serve both.
SSH_OPTS_RX=${SSH_OPTS_RX:-}
SSH_OPTS_TX=${SSH_OPTS_TX:-}

# Options go before the destination: ssh treats anything after it as the remote
# command, so a stray -o there is silently run on the far end instead.
# shellcheck disable=SC2086 # the options must word-split; they are the operator's own
rsh() {
  local h=$1; shift
  local common=(-o ConnectTimeout=10 -o BatchMode=yes)
  if [ "$h" = "$RX_HOST" ]; then
    ssh "${common[@]}" $SSH_OPTS_RX "$h" "$@"
  else
    ssh "${common[@]}" $SSH_OPTS_TX "$h" "$@"
  fi
}
WORK=$(mktemp -d)
# Keep the logs whatever happens. They used to be copied out only on failure,
# and then a run that *passed* with sixteen retransmissions — which is a
# finding, not a success — threw away the only record of it.
KEEP=$(mktemp -d)

STARTED=0
cleanup() {
  cp "$WORK"/*.log "$KEEP/" 2>/dev/null
  # Only once this run has started its modems. A precondition that fails
  # because somebody else's sterna (or the sterna-ab service) holds the sound
  # card must not go on to interrupt it.
  if [ "$STARTED" = 1 ]; then
    for h in "$RX_HOST" "$TX_HOST"; do
      rsh "$h" "$MODEM_PROCS; modem_stop; modem_wait_gone" </dev/null >/dev/null 2>&1
    done
  fi
  rm -rf "$WORK"
}
trap cleanup EXIT

# --- preconditions, all fatal ------------------------------------------------
for h in "$RX_HOST" "$TX_HOST"; do
  rsh "$h" true 2>/dev/null || die "$h unreachable"
  rsh "$h" "$BIN version" >/dev/null 2>&1 || die "$h has no working $BIN"
done
# Same build at both ends, by checksum, as link-asymmetry.sh and linkcheck.sh
# do, not by the version token: a plain go build inside a worktree nested in
# another checkout stamps the outer checkout's commit and calls it clean, so
# two different builds can report the same version. An empty checksum (no
# sha256sum there) is a failure, not a match.
a=$(rsh "$RX_HOST" "sha256sum \$(eval echo $BIN) | cut -c1-16")
b=$(rsh "$TX_HOST" "sha256sum \$(eval echo $BIN) | cut -c1-16")
[ -n "$a" ] && [ -n "$b" ] || die "could not checksum $BIN on both hosts (rx: '$a', tx: '$b')"
[ "$a" = "$b" ] || die "different builds: rx=$a $(rsh "$RX_HOST" "$BIN version") tx=$b $(rsh "$TX_HOST" "$BIN version")"
for h in "$RX_HOST" "$TX_HOST"; do
  # Every name a modem can have there: the service's sterna-ab, which a check
  # for "sterna" alone missed (2026-09-06), and BIN's own.
  rsh "$h" "$MODEM_PROCS; modem_running" \
    && die "$h already has sterna running (check for the sterna-ab service too); it holds the sound card"
done

# A station that cannot decode the waveform faster than it arrives will fall
# behind and stay behind, and the symptom is a transfer that moves a few frames
# and then times out — which looks exactly like a waveform fault. Check it here
# rather than diagnosing it again later.
for h in "$RX_HOST" "$TX_HOST"; do
  if rsh "$h" 'command -v vcgencmd >/dev/null && vcgencmd get_throttled' 2>/dev/null | grep -qv 'throttled=0x0$'; then
    echo "WARNING: $h reports throttling; see \`vcgencmd get_throttled\`." >&2
    echo "         Any timing result from it is a lower bound." >&2
  fi
done

echo "build: $a   waveform: $WAVE   mode: $MODE   $BYTES bytes   $TX_HOST -> $RX_HOST"
echo "$TX_HOST identifies as $TXCALL, $RX_HOST as $RXCALL"

# The files a run leaves on a station go in a directory mktemp makes for it.
# They used to have fixed names in /tmp, which any other account on the
# station can create first, as a file or as a link: the run then wrote
# through it, or read back what that account had put there (security review
# 2026-12-28, L-27). A name mktemp made did not exist until it made it, and
# is the run's alone. The directories are left behind, like the recordings
# in them: they are the evidence of the run.
RXDIR=$(rsh "$RX_HOST" 'mktemp -d /tmp/sterna-xfer.XXXXXX' </dev/null)
TXDIR=$(rsh "$TX_HOST" 'mktemp -d /tmp/sterna-xfer.XXXXXX' </dev/null)
[ -n "$RXDIR" ] && [ -n "$TXDIR" ] || die "mktemp could not make a directory under /tmp on both stations (rx: '$RXDIR', tx: '$TXDIR')"
RXWAV=$RXDIR/xfer-rx-$STAMP.wav
TXWAV=$TXDIR/xfer-tx-$STAMP.wav
SRC=$TXDIR/xfer-src.bin
DST=$RXDIR/xfer-dst.bin

# --- both modems up ----------------------------------------------------------
STARTED=1
rsh "$RX_HOST" "$BIN run -v -mycall $RXCALL -waveform $WAVE -mode '$MODE' -window $WINDOW -blocks $BLOCKS -profile $PROFILE $ADAPTFLAG $TXDELAYFLAG \
  -audio alsa -in $DEV_RX -out $DEV_RX -ptt $PTT_RX -record $RXWAV" \
  </dev/null > "$WORK/rx-modem.log" 2>&1 &
# Record at BOTH ends. In a session every station is a receiver — the sending
# station has to decode the acknowledgements — so recording only the nominal
# receiver leaves the more likely failure with no audio to examine. That cost a
# diagnosis: the sender heard every acknowledgement at a healthy level and
# decoded none of them, and there was no recording of the one path that mattered.
rsh "$TX_HOST" "$BIN run -v -mycall $TXCALL -waveform $WAVE -mode '$MODE' -window $WINDOW -blocks $BLOCKS -profile $PROFILE $ADAPTFLAG $TXDELAYFLAG \
  -audio alsa -in $DEV_TX -out $DEV_TX -ptt $PTT_TX -record $TXWAV" \
  </dev/null > "$WORK/tx-modem.log" 2>&1 &

# The squelch treats an unmeasured floor as busy — the safe direction — so a
# station that transmits before it has settled is blocked by its own carrier
# sense, and the first frame is late rather than lost. That cost a run scored
# 4/5 against a waveform that does 10/10.
echo -n "waiting for both squelches to settle"
for _ in $(seq 1 90); do
  ok=0
  for f in "$WORK/rx-modem.log" "$WORK/tx-modem.log"; do
    grep -q 'msg="receive level"' "$f" 2>/dev/null &&
      ! tail -3 "$f" | grep -q 'still learning' && ok=$((ok + 1))
  done
  [ "$ok" = 2 ] && { echo " — ready"; READY=1; break; }
  echo -n .; sleep 1
done
[ "${READY:-}" = 1 ] || die "squelch never settled on both ends; check audio levels (sterna rx prints peak)"

# --- the transfer ------------------------------------------------------------
rsh "$TX_HOST" "head -c $BYTES /dev/urandom > $SRC; sha256sum $SRC" \
  </dev/null > "$WORK/src.sha" || die "could not create the source file"

# The receiving client first: it sends LISTEN ON, and a CONNECT that arrives
# before it is listening is simply not answered.
#
# The last run's file goes first. The client writes it only once a session
# opens, so after a call that never opened the old one was still there, and
# its size and checksum were read as this run's: on 2026-12-16 a dataport run
# that decoded nothing printed "received 8000/2000 bytes" and a throughput of
# 250 bytes/s, both from an earlier run's file. The verdict was right, because
# it compares checksums, and the numbers beside it were not.
rsh "$RX_HOST" "rm -f $DST $DST.2 && $BIN connect -v -mycall $RXCALL -recv $DST" \
  </dev/null > "$WORK/rx-connect.log" 2>&1 &
RXC_SSH=$!
for _ in $(seq 1 30); do
  grep -q 'Listening as' "$WORK/rx-connect.log" 2>/dev/null && break
  sleep 1
done
grep -q 'Listening as' "$WORK/rx-connect.log" 2>/dev/null || die "the receiving client never started listening"

# No timeout on the sender: it prints its own throughput when the far end has
# acknowledged everything, and it fails loudly when the link drops. A fixed
# timeout here is precisely the mistake that scored a running transfer as a
# total failure.
#
# But "no timeout" must not mean "no bound". A link that connects and then
# carries nothing leaves the sender waiting for the far end and the receiver
# waiting by rule, and both radios keep keying for as long as the modems'
# own timers allow: on 2026-12-09 a link in a sister harness keyed two
# stations in turn for 157 minutes with nothing delivered. So the transfer is
# stopped on a condition, not a clock: when the receiver's file has not grown
# for STALL seconds (counted from the start of the call, so a first byte
# later than that is cut too). The run is then reported as STALLED, never as
# a time. Both clients get SIGINT, and then both modems get ABORT on their
# freed command port, which drops the link at once instead of leaving it to
# the retry budget.
#
# The sender runs in the background so the guard can watch, and writes its
# own exit time: a guard that polls every 5 s would otherwise make "from the
# start of the call" up to 5 s late.
START=$(date +%s)
rm -f "$WORK/tx.end"
{
  rsh "$TX_HOST" "$BIN connect -v -mycall $TXCALL -target $RXCALL -send $SRC" \
    </dev/null > "$WORK/tx-connect.log" 2>&1
  rc=$?; date +%s > "$WORK/tx.end"; exit $rc
} &
TXC=$!
STALL=${STALL:-120}; STALLED=; last=0; lastt=$START
while kill -0 $TXC 2>/dev/null; do
  sleep 5
  n=$(rsh "$RX_HOST" "stat -c %s $DST 2>/dev/null || echo 0" </dev/null); now=$(date +%s)
  if [ "${n:-0}" -gt "$last" ]; then last=$n; lastt=$now; continue; fi
  [ $((now - lastt)) -ge "$STALL" ] || continue
  STALLED="no new byte at $RX_HOST for $((now - lastt)) s, $last of $BYTES received, $((now - START)) s after the call started"
  echo "STALLED: $STALLED; stopping both clients and aborting both modems" >&2
  for h in "$TX_HOST" "$RX_HOST"; do
    rsh "$h" "$MODEM_PROCS; modem_stop_connect" </dev/null >/dev/null 2>&1
  done
  for _ in $(seq 1 20); do kill -0 $TXC 2>/dev/null || break; sleep 1; done
  for h in "$TX_HOST" "$RX_HOST"; do
    rsh "$h" "bash -c 'exec 3<>/dev/tcp/127.0.0.1/8300 && printf \"ABORT\\r\" >&3 && sleep 3; exec 3>&-'" </dev/null >/dev/null 2>&1
  done
  break
done
wait $TXC; TX_RC=$?
ELAPSED=$(( $(cat "$WORK/tx.end" 2>/dev/null || date +%s) - START ))

# The receiving client does not exit when the session ends: a listening
# connect re-arms for the next caller (and would write a second session to
# xfer-dst.bin.2, never over this one). So wait, bounded, for it to report
# the session over, say so if it never does, and then stop it in order either
# way, waiting for it to exit before the ssh connection goes.
for _ in $(seq 1 60); do
  grep -q '^Session ended\.' "$WORK/rx-connect.log" 2>/dev/null && break
  kill -0 $RXC_SSH 2>/dev/null || break
  sleep 1
done
grep -q '^Session ended\.' "$WORK/rx-connect.log" 2>/dev/null ||
  echo "NOTE: the receiving client never reported the session ended; stopping it." >&2
if kill -0 $RXC_SSH 2>/dev/null; then
  # Only the client: the modem is the same binary under the same name, and
  # the results below still need it.
  rsh "$RX_HOST" "$MODEM_PROCS; modem_stop_connect" </dev/null >/dev/null 2>&1
  wait $RXC_SSH 2>/dev/null
fi

# --- results -----------------------------------------------------------------
echo
sed -n '/Sending/,$p' "$WORK/tx-connect.log"
[ "$TX_RC" = 0 ] || echo "the sender exited $TX_RC"

WANT=$(cut -d' ' -f1 < "$WORK/src.sha")
GOT=$(rsh "$RX_HOST" "sha256sum $DST 2>/dev/null" </dev/null | cut -d' ' -f1)
SIZE=$(rsh "$RX_HOST" "stat -c %s $DST 2>/dev/null" </dev/null)

echo
if [ -n "$STALLED" ]; then
  echo "STALLED: $STALLED"
  echo "received ${SIZE:-0}/$BYTES bytes before the transfer was stopped"
else
  echo "received ${SIZE:-0}/$BYTES bytes in ${ELAPSED}s"
  [ -n "${SIZE:-}" ] && [ "${SIZE:-0}" -gt 0 ] && [ "$ELAPSED" -gt 0 ] &&
    echo "throughput $((SIZE / ELAPSED)) bytes/s"
fi

# Retries are the measurement the stall needed and nobody had: a transfer can
# complete and still be one retry from failing.
#
# These patterns must match what internal/arq and internal/audio actually
# print. A count of a message that is never emitted reads as a clean run, and
# the first version of this script reported "0 retries" for exactly that reason
# — the ARQ layer logged no retries at all, so the number could only ever be
# zero however badly the link was behaving.
for who in rx tx; do
  f="$WORK/$who-modem.log"
  echo "$who: $(grep -c 'msg="no acknowledgement; retransmitting"' "$f") retries," \
       "$(grep -c 'capture overrun' "$f") overruns," \
       "$(grep -c 'msg="heard an undecodable frame"' "$f") undecodable"
done
echo "logs: $KEEP"

# What the path did, per direction, and every kind of retry. See
# contrib/link-report.sh for why a run's outcome is not read on its own.
echo
"$(dirname "$0")/link-report.sh" "$WORK" | tee "$WORK/link-report.txt"
cp "$WORK/link-report.txt" "$KEEP/" 2>/dev/null

# When a direction delivered badly or the file did not arrive, split the loss
# the way this script's rules say to: decode each station's recording offline
# and set it beside what the station decoded live. More offline than live
# means the receiver lost frames the air delivered; the same means the air did
# not deliver them. Only on a bad run, because the decode costs about a third
# of the recording's length on each host.
if grep -q '^VERDICT:' "$WORK/link-report.txt" || [ "$WANT" != "${GOT:-}" ]; then
  echo "live vs offline, per receiving station:"
  for spec in "rx:$RX_HOST:$RXWAV" "tx:$TX_HOST:$TXWAV"; do
    who=${spec%%:*}; rest=${spec#*:}; host=${rest%%:*}; wav=${rest#*:}
    live=$(grep -c 'msg="frame received"' "$WORK/$who-modem.log")
    off=$(rsh "$host" "$BIN rx -waveform $WAVE -mode '$MODE' -profile $PROFILE -audio wav -in $wav 2>&1" </dev/null |
      grep -c 'msg=frame ')
    printf '  %-24s live %3d  offline %3d' "$host" "$live" "$off"
    if [ "$off" -gt "$live" ]; then
      echo "  <- the recording holds $((off - live)) more: this receiver lost them"
    else
      echo "  (the air delivered no more than was decoded)"
    fi
  done
fi

if [ "$WANT" = "${GOT:-}" ] && [ -n "${GOT:-}" ]; then
  echo "PASS — sha256 matches at both ends"
else
  echo "FAIL — sha256 differs or no file arrived"
  echo "  sent     $WANT"
  echo "  received ${GOT:-<nothing>}"
  # Name the commonest broken setup before offering a protocol diagnosis. A
  # receiving station whose burst counter never moved did not hear a weak or
  # corrupt signal, it heard NOTHING, and no amount of offline decoding of its
  # recording will show otherwise. The usual cause with radios in the loop is
  # PTT: this harness defaults to "none", which keys nothing.
  rxb=$(grep -o 'bursts=[0-9]*' "$WORK/rx-modem.log" 2>/dev/null | tail -1 | cut -d= -f2)
  if [ "${rxb:-0}" = "0" ]; then
    echo
    echo "  THE RECEIVING STATION HEARD NOTHING AT ALL: its burst gate never fired."
    echo "  That is not a link result. Check, in this order:"
    echo "    - PTT. This run used -ptt $PTT_RX / $PTT_TX. With radios in the loop"
    echo "      \"none\" keys nothing, and a Digirig ignores dtr-rts entirely, so the"
    echo "      sender plays audio into a transmitter that never keys."
    echo "    - that the two stations are on the same frequency and profile"
    echo "    - that the transmitting station's audio actually reaches its radio"
  fi
  echo
  echo "Logs kept for inspection:"
  echo "  $KEEP"
  echo
  echo "Both ends recorded what they heard. Decode each offline:"
  echo "  ssh $RX_HOST \"$BIN rx -waveform $WAVE -mode '$MODE' -audio wav -in $RXWAV\""
  echo "  ssh $TX_HOST \"$BIN rx -waveform $WAVE -mode '$MODE' -audio wav -in $TXWAV\""
  echo "More offline than live means the capture path; the same means the waveform or the levels."
  echo "The sending station's recording is the one to look at when it is the"
  echo "acknowledgements that went missing."
  # A failed or stalled transfer is a failed run to whatever started this:
  # the script used to end on the echo above, so a loop or a CI step around
  # it read a stalled link as a pass. The EXIT trap still stops the modems
  # and keeps the logs.
  exit 1
fi
