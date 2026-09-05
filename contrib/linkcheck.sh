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
# Results append to a history file so each run can be compared with the last.
#
# Usage:  linkcheck.sh [-n frames] [-w waveform] [-q]
# Config: edit the block below, or set the same names in the environment.

set -u

A_SSH=${A_SSH:-op@192.0.2.10}        # station A
A_CALL=${A_CALL:-TESTBF}
A_STOP=${A_STOP:-'export XDG_RUNTIME_DIR=/run/user/$(id -u); systemctl --user stop sterna'}
A_START=${A_START:-'export XDG_RUNTIME_DIR=/run/user/$(id -u); systemctl --user start sterna'}

B_SSH=${B_SSH:-op@192.0.2.30}         # station B
B_CALL=${B_CALL:-TESTQS}
B_STOP=${B_STOP:-'sudo systemctl stop sterna'}
B_START=${B_START:-'sudo systemctl start sterna'}

BIN=${BIN:-'~/sterna-ab'}
IN=${IN:-'plughw:CARD=AllInOneCable,DEV=0'}
OUT=${OUT:-'plughw:CARD=AllInOneCable,DEV=0'}
PTT=${PTT:-'serial:/dev/ttyACM0:dtr-rts'}

# Per-station hardware, for a rig whose two ends are not the same interface.
# A Digirig Mobile keys on RTS ONLY -- its DTR pin and HID GPIO are physically
# unconnected -- so an AIOC's "dtr-rts" keys nothing and the run reads as a
# dead link rather than a wiring mistake. Its audio card is named differently
# too, and its transmit audio must be on the left channel.
#
#   AIOC     plughw:CARD=AllInOneCable,DEV=0   serial:/dev/ttyACM0:dtr-rts
#   Digirig  plughw:CARD=digirig_m_dev,DEV=0   serial:/dev/ttyUSB0:rts
IN_A=${IN_A:-$IN}
OUT_A=${OUT_A:-$OUT}
PTT_A=${PTT_A:-$PTT}
IN_B=${IN_B:-$IN}
OUT_B=${OUT_B:-$OUT}
PTT_B=${PTT_B:-$PTT}

# Map a station's ssh target to its own hardware, so a mixed rig works.
infor()  { [ "$1" = "$A_SSH" ] && echo "$IN_A"  || echo "$IN_B"; }
outfor() { [ "$1" = "$A_SSH" ] && echo "$OUT_A" || echo "$OUT_B"; }
pttfor() { [ "$1" = "$A_SSH" ] && echo "$PTT_A" || echo "$PTT_B"; }
TXGAIN_A=${TXGAIN_A:-6}
TXGAIN_B=${TXGAIN_B:-0}
HISTORY=${HISTORY:-$HOME/.sterna-linkcheck.tsv}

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

SSH="ssh -o ConnectTimeout=10 -o BatchMode=yes"
say() { [ "$QUIET" = 1 ] || echo "$@"; }

# Always put the stations back, however this exits. A verification tool that
# leaves the bench down is worse than no verification tool.
restore() {
  say "-- restoring both stations"
  timeout 30 $SSH "$A_SSH" "$A_STOP; sleep 1; $A_START" >/dev/null 2>&1
  timeout 30 $SSH "$B_SSH" "$B_STOP; sleep 1; $B_START" >/dev/null 2>&1
}
trap restore EXIT

reachable() { timeout 12 $SSH "$1" 'echo up' 2>/dev/null | grep -q up; }
for s in "$A_SSH" "$B_SSH"; do
  reachable "$s" || { echo "FAIL: $s is not reachable"; exit 1; }
done

say "== linkcheck  $(date '+%Y-%m-%d %H:%M:%S')  waveform=$WAVEFORM frames=$FRAMES"
timeout 30 $SSH "$A_SSH" "$A_STOP" >/dev/null 2>&1
timeout 30 $SSH "$B_SSH" "$B_STOP" >/dev/null 2>&1
sleep 3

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
direction() { # $1 tx-ssh  $2 rx-ssh  $3 txgain  $4 label
  local txs=$1 rxs=$2 gain=$3 label=$4 out got snr
  timeout 20 $SSH "$rxs" "rm -f /tmp/linkcheck-rx.log; setsid nohup $BIN rx -waveform $WAVEFORM \
      -in '$(infor "$rxs")' -out '$(outfor "$rxs")' -ptt none > /tmp/linkcheck-rx.log 2>&1 & echo started" >/dev/null 2>&1
  sleep 4
  timeout 120 $SSH "$txs" "$BIN tx -waveform $WAVEFORM -count $FRAMES -interval 2s \
      -in '$(infor "$txs")' -out '$(outfor "$txs")' -ptt '$(pttfor "$txs")' -txgain $gain 2>&1 | tail -2" >/dev/null 2>&1
  sleep 3
  out=$(timeout 20 $SSH "$rxs" "pkill -INT -f 'rx -waveform'; sleep 2; cat /tmp/linkcheck-rx.log" 2>/dev/null)
  got=$(printf '%s' "$out" | grep -c 'msg=frame ')
  snr=$(printf '%s' "$out" | grep -oE 'snr="[^"]*"' | tail -1)
  echo "$got|${snr:-snr=unknown}"
}

AB=$(direction "$A_SSH" "$B_SSH" "$TXGAIN_A" "A->B")
BA=$(direction "$B_SSH" "$A_SSH" "$TXGAIN_B" "B->A")
AB_N=${AB%%|*}; AB_S=${AB#*|}
BA_N=${BA%%|*}; BA_S=${BA#*|}

say "-- $A_CALL -> $B_CALL : $AB_N/$FRAMES frames   $AB_S"
say "-- $B_CALL -> $A_CALL : $BA_N/$FRAMES frames   $BA_S"

# Compare against the previous run before recording this one.
verdict=PASS
[ "$AB_N" -eq "$FRAMES" ] && [ "$BA_N" -eq "$FRAMES" ] || verdict=FAIL
if [ -f "$HISTORY" ]; then
  prev=$(tail -1 "$HISTORY")
  p_ab=$(printf '%s' "$prev" | cut -f4); p_ba=$(printf '%s' "$prev" | cut -f6)
  say "-- previous run: A->B $p_ab, B->A $p_ba   ($(printf '%s' "$prev" | cut -f1))"
  if [ -n "$p_ab" ] && [ -n "$p_ba" ]; then
    if [ "$AB_N" -lt "$p_ab" ] || [ "$BA_N" -lt "$p_ba" ]; then
      say "-- WORSE than the previous run"
    elif [ "$AB_N" -gt "$p_ab" ] || [ "$BA_N" -gt "$p_ba" ]; then
      say "-- BETTER than the previous run"
    else
      say "-- unchanged"
    fi
  fi
fi
printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' \
  "$(date '+%Y-%m-%d %H:%M:%S')" "$WAVEFORM" "$FRAMES" \
  "$AB_N" "$AB_S" "$BA_N" "$BA_S" "idleA=${A_IDLE// /,} idleB=${B_IDLE// /,}" >> "$HISTORY"

say "== $verdict   history: $HISTORY"
[ "$verdict" = PASS ]
