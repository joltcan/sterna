#!/usr/bin/env bash
#
# Find the shortest TXDelay this pair of radios actually needs.
#
# ############################################################################
# # READ THIS FIRST: THIS SCRIPT CANNOT ANSWER THE QUESTION ON ITS OWN.      #
# ############################################################################
#
# It counts ONE-WAY frames: the receiver runs with -ptt none and never
# replies. So it never has to recover from its own transmission -- and that
# recovery is exactly what TXDelay buys at the FAR end. A station that has
# just unkeyed is still flushing audio captured during its own transmission
# into a freshly reset demodulator, which is why an acknowledgement arriving
# too soon is lost.
#
# The consequence, measured on 2026-09-05 and not hypothetical: this script
# reported shorter as dramatically better across NINE consistent interleaved
# rounds (500 ms 23-55%, 150 ms 73-85%), the default was lowered on that
# evidence, and contrib/xfer-link.sh then moved a real file through ARQ and
# said the opposite --
#
#	200 ms   1740 of 2000 bytes in 136 s, 5 retries, never completed
#	500 ms   2000 of 2000 bytes in  19 s, 0 retries, completed
#
# -- seven times faster, and the only value that finished. The default was put
# back. Nine consistent rounds of the wrong measurement are still the wrong
# measurement.
#
# USE THIS ONLY to find the CLIFF -- the delay below which the preamble is
# clipped and frames vanish silently, which it does measure honestly (100 ms
# on that pair). Then choose a working value with contrib/xfer-link.sh, which
# has a turnaround in it.
#
# TXDelay is the single largest speed lever in the modem and it is pure
# overhead. Every transmission pays it, including every acknowledgement, so it
# is charged twice per round trip:
#
#   full frame QAM16-3/4:  500 ms of TXDelay in a 2299 ms round trip -- 43%
#   60-byte frame:         500 ms in 1494 ms                         -- 67%
#
# Dropping 500 ms to 150 ms is worth about +44% of throughput on full frames.
#
# WHAT FAILURE LOOKS LIKE, and why this must be measured rather than reasoned
# about: too little TXDelay takes the front off the burst, and the
# synchronisation symbol is at the front. Such a burst arrives at full
# strength and decodes as NOTHING -- no error, no partial frame, no counter.
# It is indistinguishable from a frame that was never sent, which is exactly
# the signature this project has chased more than once.
#
# The rules from CLAUDE.md apply and are encoded here: wait for the squelch to
# learn a floor rather than sleeping for a guess, never put a fixed timeout on
# the receiver, verify the transmitter actually put frames on the air, and
# INTERLEAVE -- this link has been measured swinging between 0% and 90% within
# minutes, so testing 500 ms then 150 ms in sequence would attribute that drift
# to the setting.
#
# Usage:
#   contrib/txdelay-sweep.sh <tx-host> <rx-host> [frames] [rounds] [mode]
#
# TXCALL, the transmitting station's callsign, is required: this keys a real
# transmitter for minutes, and the run identifies as it. It names the role of
# <tx-host>, so give it on the command line for each run rather than keeping it
# in an env file. Anything else that belongs to a bench can live in one; see
# contrib/bench.env.example.
#
# `sterna tx` sends its station identification in the same keyup as its first
# frame and its last, and again beside a frame that goes out nine minutes or
# more after the last one, always BEHIND the test frame and never ahead of it
# (cmd/sterna/txid.go). So frame 1 meets the clipped front like every other
# frame, which is what this sweep exists to find, and every frame is scored: a
# cell is N frames. An identification ahead of frame 1 would have sheltered it,
# and every cell would then read better than it is. rx reports an
# identification on a line of its own, so it is not counted as a test frame.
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

TX_HOST=${1:?tx host, e.g. user@host-a.example}
RX_HOST=${2:?rx host, e.g. user@host-b.example}
TXCALL=${TXCALL:?set TXCALL to the transmitting station callsign: it is what goes on the air (see contrib/bench.env.example)}
check_call TXCALL "$TXCALL"
N=${3:-10}
case $N in
  ''|*[!0-9]*) die "frames wants a number, not '$N'" ;;
esac
[ "$N" -ge 1 ] || die "frames must be at least 1"
# Every one of the N frames is scored. tx puts its identification behind the
# test frame, so none of them is sheltered from the clipped front.
ROUNDS=${4:-3}
MODE=${5:-QAM16-3/4}
PROFILE=${PROFILE:-anyradio}
DEV=${DEV:-plughw:CARD=AllInOneCable,DEV=0}
PTT=${PTT:-serial:/dev/ttyACM0:dtr-rts}

# Per-station hardware, for a rig whose two ends are not the same interface.
# A Digirig Mobile keys on RTS ONLY -- its DTR pin and HID GPIO are physically
# unconnected -- so an AIOC's "dtr-rts" keys nothing and the run reads as a
# dead link. Its audio enumerates under a different card name too.
#
#   DEV=plughw:CARD=AllInOneCable,DEV=0   PTT=serial:/dev/ttyACM0:dtr-rts
#   DEV=plughw:CARD=digirig,DEV=0   PTT=serial:/dev/ttyUSB0:rts
DEV_TX=${DEV_TX:-$DEV}
DEV_RX=${DEV_RX:-$DEV}
PTT_TX=${PTT_TX:-$PTT}
BIN=${BIN:-'$HOME/src/sterna/sterna'}
# How a modem is found and stopped on a station, by every name it can have
# there, BIN's own included: see modem-procs.sh.
. "$(dirname "$0")/modem-procs.sh" || exit 1
MODEM_PROCS=$(modem_procs "$BIN")
# Descending, so the first value tried in each round is the safe one. A round
# that fails at 500 ms is a broken link, not a TXDelay finding.
DELAYS=${DELAYS:-"500ms 300ms 200ms 150ms 100ms"}
TEXT=${TEXT:-$(printf 'x%.0s' $(seq 1 60))}

for h in "$TX_HOST" "$RX_HOST"; do
  ssh -o ConnectTimeout=10 -o BatchMode=yes "$h" true 2>/dev/null || die "$h unreachable"
  ssh "$h" "$BIN version" >/dev/null 2>&1 || die "$h has no working $BIN"
  ssh "$h" "$MODEM_PROCS; modem_running" \
    && die "$h already has sterna running; it holds the sound card"
done
# Same build at both ends, by checksum: the version string embeds a local-time
# mtime, so two hosts in different timezones differ on identical files.
sa=$(ssh "$TX_HOST" "sha256sum \$(eval echo $BIN) | cut -c1-16")
sb=$(ssh "$RX_HOST" "sha256sum \$(eval echo $BIN) | cut -c1-16")
[ "$sa" = "$sb" ] || die "different builds: tx $sa, rx $sb"

echo "build: $(ssh "$TX_HOST" "$BIN version" | head -1)"
echo "mode: $MODE  profile: $PROFILE  ${N} frames x ${ROUNDS} rounds per value, every frame scored"
echo "delays: $DELAYS"
echo "$TX_HOST transmits as $TXCALL"
echo

# The files a run leaves on a station go in a directory mktemp makes for it.
# They used to have fixed names in /tmp, which any other account on the
# station can create first, as a file or as a link: the run then wrote
# through it, or read back what that account had put there (security review
# 2026-12-28, L-27). A name mktemp made did not exist until it made it, and
# is the run's alone. The directories are left behind, like the recordings
# in them: they are the evidence of the run.
RXDIR=$(ssh "$RX_HOST" 'mktemp -d /tmp/sterna-txdelay.XXXXXX')
[ -n "$RXDIR" ] || die "$RX_HOST: mktemp could not make a directory under /tmp for this run's logs"
RXLOG=$RXDIR/rx.log
rx_start() {
  ssh "$RX_HOST" "setsid nohup $BIN rx -v -waveform ofdm -mode '$MODE' -profile $PROFILE \
      -ptt none -in $DEV_RX > $RXLOG 2>&1 < /dev/null & echo started" >/dev/null
  # Wait for a LEARNED floor. The gate treats unmeasured as busy, so a station
  # transmitted at too early has its first frames delayed by carrier sense --
  # which would be scored here as the TXDelay being too short.
  ssh "$RX_HOST" "for i in \$(seq 1 60); do
                    L=\$(grep 'msg=path' $RXLOG 2>/dev/null | tail -1)
                    case \"\$L\" in *unlearned*|'') ;; *) exit 0;; esac
                    sleep 2
                  done
                  exit 1" \
    || die "$RX_HOST never learned a noise floor; it treats the channel as busy"
}
# Counted with awk, not `grep -c ... || echo 0`, which prints two lines when
# nothing matches. Every test frame counts, the first included: tx's
# identification goes behind the test frame, and rx reports it as "station
# identified", which this pattern does not match.
rx_count() { ssh "$RX_HOST" "awk '/msg=frame /{n++} END{print n+0}' $RXLOG 2>/dev/null || echo 0"; }
# Stop the receiver: SIGINT it and wait for it to exit, so that its shutdown
# has run and the sound card is free before the next cell, rather than
# sleeping for a guess. By exact name, every name it can have (see
# modem-procs.sh); -f would match the ssh command line carrying it. The
# wait is bounded and fails loudly: a receiver that will not exit still holds
# the card, and the next cell's count would be garbage.
rx_stop() {
  local rc
  ssh "$RX_HOST" "$MODEM_PROCS; modem_stop; modem_wait_gone" >/dev/null 2>&1
  rc=$?
  [ "$rc" = 0 ] || die "$RX_HOST: sterna did not stop (ssh exit $rc; 3 = still running 20 s after SIGINT); it may be holding the sound card"
}

declare -A GOT
for d in $DELAYS; do GOT[$d]=""; done

for r in $(seq 1 "$ROUNDS"); do
  line="round $r:"
  for d in $DELAYS; do
    rx_stop; rx_start
    before=$(rx_count)
    sent=$(ssh "$TX_HOST" "$BIN tx -mycall '$TXCALL' -waveform ofdm -mode '$MODE' -profile $PROFILE \
        -count $N -interval 1s -txdelay $d -text '$TEXT' -in $DEV_TX -out $DEV_TX -ptt $PTT_TX 2>&1 \
        | grep -c 'msg=sent'")
    if [ "${sent:-0}" -ne "$N" ]; then
      rx_stop
      die "$TX_HOST put $sent of $N frames on the air at txdelay $d"
    fi
    after=$(rx_count)
    # The receiver's own view of this cell, saved before the next cell
    # truncates the log. Without it a surprising result -- and this sweep
    # produced one on its first run -- cannot be explained without
    # transmitting all over again.
    ssh "$RX_HOST" "grep 'msg=path' $RXLOG 2>/dev/null | tail -1 > ${RXLOG}.$d.r$r" 2>/dev/null
    rx_stop
    n=$((after - before))
    GOT[$d]="${GOT[$d]} $n"
    line="$line  ${d}=${n}/${N}"
  done
  echo "$line"
done

echo
tot=$((N * ROUNDS))
for d in $DELAYS; do
  s=0; for v in ${GOT[$d]}; do s=$((s+v)); done
  printf '%-8s %2d/%d  (%3d%%)   per round:%s\n' "$d" "$s" "$tot" $((100*s/tot)) "${GOT[$d]}"
done
echo
echo "--- what the receiver saw (last path line of each cell) ---"
for d in $DELAYS; do
  for r in $(seq 1 "$ROUNDS"); do
    l=$(ssh "$RX_HOST" "cat ${RXLOG}.$d.r$r 2>/dev/null" |
        grep -oE 'frames=[0-9]+|bursts=[0-9]+|header_fails=[0-9]+|above_gate="[^"]*"|gate_floor="[^"]*"' |
        tr '\n' ' ')
    [ -n "$l" ] && echo "  $d round $r: $l"
  done
done
echo
echo "Read the per-round spread before believing the totals. This link has been"
echo "measured swinging between 0% and 90% within minutes, so a value is only"
echo "worse than another if it is worse in most rounds, not on the mean."
