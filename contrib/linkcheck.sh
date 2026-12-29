#!/bin/bash
# linkcheck — prove the audio path between two stations before trusting
# anything else.
#
# Run this when a link misbehaves, and again before and after changing
# anything that could touch audio, PTT or levels. It answers two questions and
# no others:
#
#   1. Does a frame get from A to B, and from B to A, at all?
#   2. Are the levels and signal quality better or worse than last time?
#
# It uses the fsk1200 bring-up waveform on purpose. That waveform is slow,
# robust and has no mode ladder, no rate control and no ARQ, so a failure here
# is the audio path, the PTT wiring or the radios — never the protocol. If
# linkcheck passes and the real waveform still fails, the fault is above the
# audio path and worth chasing. If linkcheck fails, nothing measured above it
# means anything.
#
# Why this exists: on 2026-08-17 a bench spent most of a day chasing an
# acquisition bug that was, at least in part, a link whose audio path had
# changed underneath it. There was no quick way to rule the path in or out.
# This is that way.
#
# It follows the rules the other harnesses here were written to enforce (see
# docs/TESTING.md): it waits for a condition rather than sleeping for a guess,
# puts no fixed timeout on the receiver, stops remote processes with SIGINT and
# waits for them to exit, and refuses to start unless both ends are reachable,
# run the same build and have no sterna holding the sound card.
#
# Results append to a history file so each run can be compared with the last.
#
# Usage:  linkcheck.sh [-n frames] [-w waveform] [-q]
#
# Config: A_SSH, B_SSH, A_CALL and B_CALL are required, in the environment or
# in an env file (see contrib/bench.env.example). They are the two stations'
# ssh targets and callsigns; each station transmits as its own, because this
# keys a real transmitter at both ends. Everything else below has a default
# that can be overridden the same way.

set -u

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

A_SSH=${A_SSH:?set A_SSH to station A, e.g. user@host-a.example (see contrib/bench.env.example)}
A_CALL=${A_CALL:?set A_CALL to station A callsign: it is what goes on the air (see contrib/bench.env.example)}
B_SSH=${B_SSH:?set B_SSH to station B, e.g. user@host-b.example (see contrib/bench.env.example)}
B_CALL=${B_CALL:?set B_CALL to station B callsign: it is what goes on the air (see contrib/bench.env.example)}
check_call A_CALL "$A_CALL"
check_call B_CALL "$B_CALL"
[ "$A_SSH" != "$B_SSH" ] || die "station A and station B are the same host ($A_SSH)"

# A station that normally runs sterna as a service has to give up the sound
# card for the run and get it back after, however the run ends. Give the
# commands as they should run over ssh; leave them empty where no service runs,
# and the run refuses to start if it finds a sterna holding the card anyway.
A_STOP=${A_STOP:-}
A_START=${A_START:-}
B_STOP=${B_STOP:-}
B_START=${B_START:-}

# Single-quoted so $HOME is expanded on the far host, not here: the two hosts
# may have different users, and a non-interactive ssh shell often has no PATH
# entry for a build in a checkout.
BIN=${BIN:-'$HOME/src/sterna/sterna'}
# How a modem is found and stopped on a station, by every name it can have
# there, BIN's own included: see modem-procs.sh.
. "$(dirname "$0")/modem-procs.sh" || exit 1
MODEM_PROCS=$(modem_procs "$BIN")
# DEV names the sound card; IN and OUT split it for a card whose capture and
# playback names differ. The same DEV is what the other harnesses read, so one
# env file describes the whole bench.
DEV=${DEV:-'plughw:CARD=AllInOneCable,DEV=0'}
IN=${IN:-$DEV}
OUT=${OUT:-$DEV}
PTT=${PTT:-'serial:/dev/ttyACM0:dtr-rts'}

# Per-station hardware, for a rig whose two ends are not the same interface.
# A Digirig Mobile keys on RTS ONLY -- its DTR pin and HID GPIO are physically
# unconnected -- so an AIOC's "dtr-rts" keys nothing and the run reads as a
# dead link rather than a wiring mistake. Its audio card is named differently
# too, and its transmit audio must be on the left channel.
#
#   AIOC     plughw:CARD=AllInOneCable,DEV=0   serial:/dev/ttyACM0:dtr-rts
#   Digirig  plughw:CARD=digirig,DEV=0   serial:/dev/ttyUSB0:rts
IN_A=${IN_A:-${DEV_A:-$IN}}
OUT_A=${OUT_A:-${DEV_A:-$OUT}}
PTT_A=${PTT_A:-$PTT}
IN_B=${IN_B:-${DEV_B:-$IN}}
OUT_B=${OUT_B:-${DEV_B:-$OUT}}
PTT_B=${PTT_B:-$PTT}

# Map a station's ssh target to its own hardware, so a mixed rig works.
infor()  { [ "$1" = "$A_SSH" ] && echo "$IN_A"  || echo "$IN_B"; }
outfor() { [ "$1" = "$A_SSH" ] && echo "$OUT_A" || echo "$OUT_B"; }
pttfor() { [ "$1" = "$A_SSH" ] && echo "$PTT_A" || echo "$PTT_B"; }
# Transmit gain in dB. The binary's own default is 0; a station that needs
# more says so in the env file.
TXGAIN_A=${TXGAIN_A:-0}
TXGAIN_B=${TXGAIN_B:-0}
HISTORY=${HISTORY:-$HOME/.sterna-linkcheck.tsv}
# The receiver's log, on the receiving station. Unset, each direction makes
# its own with mktemp, so the name is one nobody else on the station can have
# made first; it used to be a fixed name in /tmp, which another account could
# create as a file or a link for the check to write through (security review
# 2026-12-28, L-27). Set, it is the operator's own choice of path.
RXLOG=${RXLOG:-}

FRAMES=5
WAVEFORM=fsk1200
QUIET=0
while getopts "n:w:q" o; do
  case $o in
    n) FRAMES=$OPTARG ;;
    w) WAVEFORM=$OPTARG ;;
    q) QUIET=1 ;;
    *) echo "usage: $0 [-n frames] [-w waveform] [-q]"; exit 2 ;;
  esac
done
case $FRAMES in
  ''|*[!0-9]*|0) die "-n wants a positive number of frames, not '$FRAMES'" ;;
esac

# macOS has no timeout(1) unless coreutils is installed, where it is gtimeout.
if ! command -v timeout >/dev/null 2>&1; then
  if command -v gtimeout >/dev/null 2>&1; then
    timeout() { gtimeout "$@"; }
  else
    die "timeout(1) not found; install coreutils"
  fi
fi

SSH="ssh -o ConnectTimeout=10 -o BatchMode=yes"
say() { [ "$QUIET" = 1 ] || echo "$@"; }

# The remote process checks are modem-procs.sh's: a sterna process holds the
# sound card whatever it is called. The waits are bounded by the condition
# they wait for -- the processes exiting -- and the count is only the ceiling
# for a process that never does.

# Always put the stations back, however this exits. A verification tool that
# leaves the bench down is worse than no verification tool.
#
# But only what this run did. STOPPED means a stop command was sent, so the
# service gets its start command back whether or not the stop took. OWNS means
# the card was verified free, so any sterna there now is a receiver this run
# started and may be interrupted. A run refused because somebody else's sterna
# holds the card owns nothing, and must not stop what it was refused for.
A_STOPPED=0; B_STOPPED=0
A_OWNS=0; B_OWNS=0
put_back() { # $1 ssh target  $2 start command  $3 owns  $4 stopped
  # SIGINT and wait, so a receiver shuts down properly rather than dying with
  # the ssh connection.
  [ "$3" != 1 ] || timeout 60 $SSH "$1" "$MODEM_PROCS; modem_stop; modem_wait_gone" >/dev/null 2>&1
  [ "$4" != 1 ] || [ -z "$2" ] || timeout 30 $SSH "$1" "$2" >/dev/null 2>&1
}
restore() {
  if [ "$A_OWNS$A_STOPPED$B_OWNS$B_STOPPED" != 0000 ]; then say "-- restoring the stations"; fi
  put_back "$A_SSH" "$A_START" "$A_OWNS" "$A_STOPPED"
  put_back "$B_SSH" "$B_START" "$B_OWNS" "$B_STOPPED"
}
trap restore EXIT

# --- preconditions, all fatal --------------------------------------------------
reachable() { timeout 12 $SSH "$1" 'echo up' 2>/dev/null | grep -q up; }
for s in "$A_SSH" "$B_SSH"; do
  reachable "$s" || { echo "FAIL: $s is not reachable"; exit 1; }
  timeout 20 $SSH "$s" "$BIN version" >/dev/null 2>&1 || die "$s has no working $BIN"
done
# Same build at both ends, or a difference between directions means nothing.
# By checksum, not by the version string: that string embeds the binary's mtime
# in local time, so two hosts in different timezones disagree about identical
# files. An empty checksum (no sha256sum there) is a failure, not a match.
sa=$(timeout 20 $SSH "$A_SSH" "sha256sum \$(eval echo $BIN) | cut -c1-16" 2>/dev/null)
sb=$(timeout 20 $SSH "$B_SSH" "sha256sum \$(eval echo $BIN) | cut -c1-16" 2>/dev/null)
[ -n "$sa" ] && [ -n "$sb" ] || die "could not checksum $BIN on both stations (A: '$sa', B: '$sb')"
[ "$sa" = "$sb" ] || die "different builds: A $sa, B $sb"

say "== linkcheck  $(date '+%Y-%m-%d %H:%M:%S')  waveform=$WAVEFORM frames=$FRAMES"
say "-- $A_SSH transmits as $A_CALL, $B_SSH as $B_CALL"

# Take the sound card at each station: stop its service if it has one, wait for
# the process to be gone, and refuse to go on if something still holds it.
take_card() { # $1 ssh target  $2 stop command
  [ -z "$2" ] || timeout 30 $SSH "$1" "$2" >/dev/null 2>&1
  timeout 60 $SSH "$1" "$MODEM_PROCS; modem_wait_gone; if modem_running; then exit 1; fi" >/dev/null 2>&1 ||
    die "$1 has a sterna process holding the sound card (the sterna-ab service?); set its stop command in the env file, or stop it by hand"
}
[ -z "$A_STOP" ] || A_STOPPED=1
take_card "$A_SSH" "$A_STOP"; A_OWNS=1
[ -z "$B_STOP" ] || B_STOPPED=1
take_card "$B_SSH" "$B_STOP"; B_OWNS=1

# Idle levels first. A path whose noise floor has moved is a different path,
# and every number below has to be read against it.
levels() { # $1 ssh  -> "peak floor"
  timeout 40 $SSH "$1" "$BIN levels -in '$(infor "$1")' -plain -detail -interval 1s 2>&1 | head -4" 2>/dev/null |
    grep -oE '[-0-9]+\.[0-9] dBFS' | head -2 | tr '\n' ' '
}
A_IDLE=$(levels "$A_SSH"); B_IDLE=$(levels "$B_SSH")
say "-- idle A: ${A_IDLE:-unknown}"
say "-- idle B: ${B_IDLE:-unknown}"

# One direction: listener up first, then the sender, then count what arrived.
# The result is left in D_GOT, D_SNR and D_SENT rather than printed, so that a
# failed precondition in here can die for the whole script; run in a command
# substitution it could only end a subshell, and the script would go on to
# score a direction that was never measured.
direction() { # $1 tx-ssh  $2 rx-ssh  $3 txgain  $4 tx-call
  local txs=$1 rxs=$2 gain=$3 call=$4 out txout log=$RXLOG
  if [ -z "$log" ]; then
    log=$(timeout 20 $SSH "$rxs" 'mktemp /tmp/sterna-linkcheck.XXXXXX' 2>/dev/null)
    [ -n "$log" ] || die "$rxs: mktemp could not make a log file under /tmp"
  fi
  # Truncated by the redirection, not removed first: removing a file mktemp
  # made would give its name away again.
  timeout 20 $SSH "$rxs" "setsid nohup $BIN rx -waveform $WAVEFORM \
      -in '$(infor "$rxs")' -out '$(outfor "$rxs")' -ptt none > $log 2>&1 < /dev/null & echo started" >/dev/null 2>&1

  # The squelch reports "still learning the noise floor" until it has measured
  # one and treats unmeasured as busy, so a sender that goes first has its
  # opening frames delayed by carrier sense. Wait for the latest level line to
  # be one that is not learning, not for a guess at how long that takes.
  timeout 90 $SSH "$rxs" "for i in \$(seq 1 60); do
      L=\$(grep 'msg=\"receive level\"' $log 2>/dev/null | tail -1)
      case \"\$L\" in ''|*'still learning'*) ;; *) exit 0 ;; esac
      sleep 1
    done
    exit 1" >/dev/null 2>&1 ||
    die "the receiver at $rxs never learned a noise floor; it would treat the channel as busy. Check its audio levels"

  # No timeout on the sender: it ends when its frames are out, and cutting it
  # short would read as frames lost. The keepalive only notices a dead
  # connection.
  txout=$($SSH -o ServerAliveInterval=15 "$txs" "$BIN tx -mycall '$call' -waveform $WAVEFORM -count $FRAMES -interval 2s \
      -in '$(infor "$txs")' -out '$(outfor "$txs")' -ptt '$(pttfor "$txs")' -txgain $gain 2>&1" 2>&1)
  # What the transmitter says it put on the air, checked rather than assumed: a
  # keyer that will not open or a busy card sends nothing, and a direction that
  # transmitted nothing reads as a channel that heard nothing -- the same count
  # for the opposite reason.
  D_SENT=$(printf '%s\n' "$txout" | grep -c 'msg=sent')
  if [ "$D_SENT" -ne "$FRAMES" ]; then
    echo "-- $txs put $D_SENT of $FRAMES frames on the air; the end of its output:" >&2
    printf '%s\n' "$txout" | tail -3 | sed 's/^/     /' >&2
  fi

  # The sender has finished, so everything it sent is already on the air; the
  # receiver may still be decoding the last of it. Wait until the count reaches
  # what was sent, or has stopped moving for long enough that nothing more is
  # coming (a frame lost for good). Either way the sender is done, so nothing
  # is cut short.
  if [ "$D_SENT" -gt 0 ]; then
    $SSH "$rxs" sh -s -- "$log" "$D_SENT" >/dev/null 2>&1 <<'EOF'
log=$1 want=$2 last=-1 idle=0
for i in $(seq 1 120); do
  n=$(grep -c 'msg=frame ' "$log" 2>/dev/null)
  [ "${n:-0}" -ge "$want" ] && exit 0
  if [ "${n:-0}" = "$last" ]; then idle=$((idle + 1)); else idle=0; fi
  [ "$idle" -ge 8 ] && exit 0
  last=${n:-0}; sleep 1
done
EOF
  fi

  # SIGINT the receiver and wait for it to exit before reading its log.
  out=$(timeout 60 $SSH "$rxs" "$MODEM_PROCS; modem_stop; modem_wait_gone; cat $log" 2>/dev/null)
  # Test frames only. A decoded station identification is logged as
  # msg="station identified", which this pattern does not match.
  D_GOT=$(printf '%s\n' "$out" | grep -c 'msg=frame ')
  D_SNR=$(printf '%s' "$out" | grep -oE 'snr="[^"]*"' | tail -1)
  D_SNR=${D_SNR:-snr=unknown}
}

direction "$A_SSH" "$B_SSH" "$TXGAIN_A" "$A_CALL"
AB_N=$D_GOT; AB_S=$D_SNR; AB_T=$D_SENT
direction "$B_SSH" "$A_SSH" "$TXGAIN_B" "$B_CALL"
BA_N=$D_GOT; BA_S=$D_SNR; BA_T=$D_SENT

say "-- $A_CALL -> $B_CALL : $AB_N/$FRAMES frames   $AB_S"
say "-- $B_CALL -> $A_CALL : $BA_N/$FRAMES frames   $BA_S"

# Compare against the previous run before recording this one.
verdict=PASS
[ "$AB_N" -eq "$FRAMES" ] && [ "$BA_N" -eq "$FRAMES" ] || verdict=FAIL
# A direction whose transmitter put fewer frames on the air than asked is not
# a result about the path, whatever the receiver counted.
[ "$AB_T" -eq "$FRAMES" ] && [ "$BA_T" -eq "$FRAMES" ] || verdict=FAIL
# The history keeps how many frames each transmitter put on the air (columns 9
# and 10) beside how many arrived. A run whose keyer failed received nothing
# because nothing was sent, not because the path got worse, and recorded as a
# bare 0 it would make the next healthy run read as BETTER. Such a run is not
# compared, and is not a baseline for the next one either. Rows from before
# these columns existed have no sent count and are compared as they always were.
comparable=1
[ "$AB_T" -eq "$FRAMES" ] && [ "$BA_T" -eq "$FRAMES" ] || comparable=0
if [ -f "$HISTORY" ]; then
  prev=$(tail -1 "$HISTORY")
  p_ab=$(printf '%s' "$prev" | cut -f4); p_ba=$(printf '%s' "$prev" | cut -f6)
  p_fr=$(printf '%s' "$prev" | cut -f3)
  p_abt=$(printf '%s' "$prev" | cut -f9); p_bat=$(printf '%s' "$prev" | cut -f10)
  say "-- previous run: A->B $p_ab, B->A $p_ba   ($(printf '%s' "$prev" | cut -f1))"
  if [ -n "$p_abt" ] && [ -n "$p_bat" ] && { [ "$p_abt" -lt "$p_fr" ] || [ "$p_bat" -lt "$p_fr" ]; }; then
    say "-- the previous run's transmitter did not send every frame; not comparing"
  elif [ "$comparable" = 0 ]; then
    say "-- this run's transmitter did not send every frame; not comparing"
  elif [ -n "$p_ab" ] && [ -n "$p_ba" ]; then
    if [ "$AB_N" -lt "$p_ab" ] || [ "$BA_N" -lt "$p_ba" ]; then
      say "-- WORSE than the previous run"
    elif [ "$AB_N" -gt "$p_ab" ] || [ "$BA_N" -gt "$p_ba" ]; then
      say "-- BETTER than the previous run"
    else
      say "-- unchanged"
    fi
  fi
fi
printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' \
  "$(date '+%Y-%m-%d %H:%M:%S')" "$WAVEFORM" "$FRAMES" \
  "$AB_N" "$AB_S" "$BA_N" "$BA_S" "idleA=${A_IDLE// /,} idleB=${B_IDLE// /,}" \
  "$AB_T" "$BA_T" >> "$HISTORY"

say "== $verdict   history: $HISTORY"
[ "$verdict" = PASS ]
