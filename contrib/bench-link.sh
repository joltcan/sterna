#!/usr/bin/env bash
#
# Two-station link test that cannot lie to you.
#
# Every false result this project has chased came from a test harness that
# guessed at time instead of waiting for a condition:
#
#   * a fixed `timeout` on the receiver truncated long runs, and the missing
#     tail read as lost frames — which became a multi-day hunt for a
#     "receiver degradation" bug that did not exist;
#   * eight seconds of settle was not enough for the squelch to learn the noise
#     floor, so the first transmission was delayed and the run scored 4/5
#     against a waveform that actually does 10/10;
#   * the receiver was stopped three seconds after the sender began, and an
#     entire file transfer was scored as a total failure while it was still
#     running.
#
# Three procedures, one mistake: sleeping for a guess rather than waiting for
# the thing you actually need. This script waits for conditions instead, and
# refuses to produce a number when a precondition is not met — a loud failure
# is worth more than a plausible measurement.
#
# Usage:
#   contrib/bench-link.sh <rx-host> <tx-host> <count> [waveform] [mode]
#
# TXCALL, the transmitting station's callsign, is required: `sterna tx` puts it
# on the air as a station identification, and the harness will not guess one.
# It names the role of <tx-host>, so give it on the command line for each run
# rather than keeping it in an env file, where it would stay put when the hosts
# are swapped. Anything else that belongs to a bench can live in an env file;
# see contrib/bench.env.example.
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
TXCALL=${TXCALL:?set TXCALL to the transmitting station callsign: it is what goes on the air (see contrib/bench.env.example)}
check_call TXCALL "$TXCALL"
COUNT=${3:-10}
WAVE=${4:-fsk1200}
MODE=${5:-QPSK-1/2}
DEV=${DEV:-plughw:CARD=Device,DEV=0}

# Per-station hardware, for a rig whose two ends are not the same interface.
# A Digirig Mobile keys on RTS ONLY -- its DTR pin and HID GPIO are physically
# unconnected -- so an AIOC's "dtr-rts" keys nothing and the run reads as a
# dead link rather than a wiring mistake. Its audio card is named differently
# too, and its transmit audio must be on the left channel.
#
#   AIOC     plughw:CARD=AllInOneCable,DEV=0   serial:/dev/ttyACM0:dtr-rts
#   Digirig  plughw:CARD=digirig,DEV=0   serial:/dev/ttyUSB0:rts
DEV_RX=${DEV_RX:-$DEV}
DEV_TX=${DEV_TX:-$DEV}
# Single-quoted so the tilde is not expanded here. This path is used on the
# remote hosts, and a bare ~ expands against the *local* home at assignment —
# which breaks whenever the local and remote usernames differ, and breaks as
# "no working binary" rather than as a visible path error.
BIN=${BIN:-'$HOME/src/sterna/sterna'}
# How a modem is found and stopped on a station, by every name it can have
# there, BIN's own included: see modem-procs.sh.
. "$(dirname "$0")/modem-procs.sh" || exit 1
MODEM_PROCS=$(modem_procs "$BIN")
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

# --- preconditions, all fatal ------------------------------------------------
for h in "$RX_HOST" "$TX_HOST"; do
  ssh -o ConnectTimeout=10 -o BatchMode=yes "$h" true 2>/dev/null || die "$h unreachable"
  ssh "$h" "$BIN version" >/dev/null 2>&1 || die "$h has no working $BIN"
done
# Same build at both ends, or a difference in results means nothing.
#
# By checksum, as link-asymmetry.sh and linkcheck.sh do, not by the version
# token: a plain go build inside a worktree nested in another checkout stamps
# the outer checkout's commit and calls it clean, so two different builds can
# report the same version. An empty checksum (no sha256sum there) is a
# failure, not a match.
a=$(ssh "$RX_HOST" "sha256sum \$(eval echo $BIN) | cut -c1-16")
b=$(ssh "$TX_HOST" "sha256sum \$(eval echo $BIN) | cut -c1-16")
[ -n "$a" ] && [ -n "$b" ] || die "could not checksum $BIN on both hosts (rx: '$a', tx: '$b')"
[ "$a" = "$b" ] || die "different builds: rx=$a $(ssh "$RX_HOST" "$BIN version") tx=$b $(ssh "$TX_HOST" "$BIN version")"
# A stale process holds the sound card and every later result is garbage.
# Every name a modem can have there: the systemd service runs the binary as
# "sterna-ab", so a check for "sterna" alone misses the very process most
# likely to be holding the card, and BIN may be named something else again.
for h in "$RX_HOST" "$TX_HOST"; do
  ssh "$h" "$MODEM_PROCS; modem_running" \
    && die "$h already has sterna running (check for the sterna-ab service too); it holds the sound card"
done

echo "build: $a   waveform: $WAVE   mode: $MODE   frames: $COUNT"
echo "$TX_HOST transmits as $TXCALL"

# Stop the remote receiver: SIGINT it and wait for it to exit before the ssh
# connection goes, or its shutdown never runs and the -record WAV is never
# written.
stop_rx() {
  ssh "$RX_HOST" "$MODEM_PROCS; modem_stop; modem_wait_gone"
  wait $RX_SSH 2>/dev/null
}

# The files a run leaves on a station go in a directory mktemp makes for it.
# They used to have fixed names in /tmp, which any other account on the
# station can create first, as a file or as a link: the run then wrote
# through it, or read back what that account had put there (security review
# 2026-12-28, L-27). A name mktemp made did not exist until it made it, and
# is the run's alone. The directories are left behind, like the recordings
# in them: they are the evidence of the run.
RXDIR=$(ssh "$RX_HOST" 'mktemp -d /tmp/sterna-bench.XXXXXX')
[ -n "$RXDIR" ] || die "$RX_HOST: mktemp could not make a directory under /tmp for this run's recording"
RXWAV=$RXDIR/bench.wav

# --- start the receiver and WAIT FOR IT TO BE READY --------------------------
ssh "$RX_HOST" "$BIN rx -waveform $WAVE -mode '$MODE' -audio alsa -in $DEV_RX -record $RXWAV" \
  > "$WORK/rx.log" 2>&1 &
RX_SSH=$!

# The squelch reports "still learning the noise floor" until it has measured
# one; transmitting before then means the sender's own carrier sense blocks and
# the first frame is late or lost. Wait for a level line that is NOT learning.
echo -n "waiting for the receiver's squelch to settle"
for _ in $(seq 1 60); do
  if grep -q 'msg="receive level"' "$WORK/rx.log" && \
     ! tail -3 "$WORK/rx.log" | grep -q 'still learning'; then
    echo " — ready"; READY=1; break
  fi
  echo -n .; sleep 1
done
[ "${READY:-}" = 1 ] || { stop_rx; die "squelch never settled; check audio levels"; }

# --- transmit, and wait for the SENDER to finish -----------------------------
ssh "$TX_HOST" "$BIN tx -mycall '$TXCALL' -waveform $WAVE -mode '$MODE' -audio alsa -in $DEV_TX -out $DEV_TX \
  -count $COUNT -interval 2s -text B" > "$WORK/tx.log" 2>&1
SENT=$(grep -c 'msg=sent' "$WORK/tx.log")
# A transmitter that put nothing on the air (a refused flag, a busy card) reads
# as a channel that heard nothing, which is the same number for the opposite
# reason. Say what it said.
if [ "$SENT" -eq 0 ]; then
  echo "the transmitter sent nothing; the end of its output:" >&2
  tail -5 "$WORK/tx.log" >&2
fi

# --- stop the receiver only after the air is quiet ---------------------------
# One frame's airtime plus a margin, so a transmission still in flight is not
# scored as lost. Then SIGINT the remote process and let it exit, or the
# -record WAV is never written.
sleep 8
stop_rx

# Test frames only. tx sends its station identification in the same keyup, and
# rx logs that as msg="station identified", which this pattern does not match,
# so the count stays the number of test frames that arrived.
GOT=$(grep -c 'msg=frame ' "$WORK/rx.log")
echo
echo "sent $SENT/$COUNT, received $GOT/$COUNT, overruns $(grep -c 'capture overrun' "$WORK/rx.log")"
grep 'receive level' "$WORK/rx.log" | tail -1 | grep -o 'peak="[^"]*"' || true

# --- offline decode of the same audio, which splits any loss in two ----------
if ssh "$RX_HOST" "test -s $RXWAV"; then
  OFF=$(ssh "$RX_HOST" "$BIN rx -waveform $WAVE -mode '$MODE' -audio wav -in $RXWAV" 2>&1 | grep -c 'msg=frame ')
  echo "offline decode of the recording ($RX_HOST:$RXWAV): $OFF/$COUNT"
  [ "$OFF" -gt "$GOT" ] && echo "  -> the audio was fine and the LIVE path lost frames"
  [ "$OFF" -eq "$GOT" ] && [ "$GOT" -lt "$COUNT" ] && echo "  -> the loss is in the waveform or the levels, not the capture path"
fi
[ "$SENT" -eq "$COUNT" ] && [ "$GOT" -eq "$COUNT" ] && echo "PASS" || echo "INCOMPLETE — see above before drawing any conclusion"
