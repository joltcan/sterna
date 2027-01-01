#!/usr/bin/env bash
#
# What the radio path did during one transfer, per direction, from the two
# stations' own modem logs — so a degraded path is named as one instead of
# being read as a protocol result.
#
# Why it exists: on 2026-09-28 two of four interleaved transfers failed
# outright, and they read exactly like a regression in the build under test.
# They were not. The recordings of the failed runs decoded the same with the
# previous build, and the far carrier was quieting the receiver ~10 dB less
# than in the runs either side of them: the RF path had weakened, minutes at
# a time. Finding that took an afternoon of reading audio by hand. Every
# number this prints was already in the logs.
#
# Usage:
#   contrib/link-report.sh <dir>        # dir holds rx-modem.log and tx-modem.log
#
# rx-modem.log is the receiving station's log (it answers), tx-modem.log the
# sending station's (it calls and sends the data), as contrib/xfer-link.sh
# names them. Both must have been run with -v.
set -uo pipefail

DIR=${1:?directory holding rx-modem.log and tx-modem.log}
RX="$DIR/rx-modem.log"
TX="$DIR/tx-modem.log"
for f in "$RX" "$TX"; do
  [ -r "$f" ] || { echo "link-report: cannot read $f" >&2; exit 2; }
done

# sent FILE: frames this station put on the air (every keyup logs its count).
sent() { grep 'msg=transmitting' "$1" | grep -oE 'frames=[0-9]+' | cut -d= -f2 | awk '{s+=$1} END {print s+0}'; }
# heard FILE: frames this station decoded and delivered.
heard() { grep -c 'msg="frame received"' "$1"; }
# failed FILE: frames whose header decoded and whose payload did not.
failed() {
  grep 'msg="frame quality"' "$1" | grep -oE 'blocks=[0-9]+/[0-9]+' |
    awk -F'[=/]' '$2 < $3 {n++} END {print n+0}'
}
# snrs FILE: in-band SNR of every frame whose header decoded, ascending.
snrs() {
  grep 'msg="frame quality"' "$1" | sed -nE 's/.*snr="([-0-9.]+) dB in-band.*/\1/p' | sort -g
}

# The verdict is calibrated on every transfer kept from 2026-09-25 to 28, in
# both directions. Each one that completed decoded at least 36% of what the
# far end sent. Under 30% there were only failed runs, of two kinds, and the
# SNR of whatever did decode tells them apart:
#   - the RF path: the two runs of 2026-09-28 whose path had weakened decoded
#     one frame at a best of 5.1 dB, or nothing at all;
#   - the receiver: the runs of 2026-09-25, before the streaming-scan fixes,
#     lost frames whose headers decoded at 15-26 dB.
# A direction that completed normally on the weak path still peaked at
# 9.9-16.5 dB, which is why the lines sit at 9 and 12 with a gap between.
# Nothing decoded at all gives no SNR to read, and happened both ways: a
# weakened path on 2026-09-28, and on 2026-09-25 a receiver that never
# scanned the replies (fixed in 2b47239). Only the recording tells them apart.
report() { # label sender-log receiver-log
  local s h f best med pct
  s=$(sent "$2"); h=$(heard "$3"); f=$(failed "$3")
  best=$(snrs "$3" | tail -1)
  med=$(snrs "$3" | awk '{v[NR]=$1} END {if (NR) print v[int((NR+1)/2)]}')
  pct=-; [ "$s" -gt 0 ] && pct=$((100 * h / s))
  printf '  %-26s sent %3d  decoded %3d (%s%%)  payload-failed %2d  SNR best %s median %s\n' \
    "$1" "$s" "$h" "$pct" "$f" "${best:-none}" "${med:-none}"
  [ "$s" -ge 3 ] && [ "$pct" != - ] && [ "$pct" -lt 30 ] || return 0
  DEGRADED=1
  if [ -z "$best" ]; then
    echo "    UNKNOWN: nothing $1 sent was decoded, not even a header, so the logs"
    echo "          cannot say why. Decode the receiving station's recording offline:"
    echo "          frames there mean the receiver lost them; none means the path did."
  elif awk -v b="$best" 'BEGIN {exit !(b < 9)}'; then
    echo "    PATH: $1 decoded $pct% and its best frame was $best dB. A weak signal:"
    echo "          suspect the RF path or the levels before the code."
  elif awk -v b="$best" 'BEGIN {exit !(b >= 12)}'; then
    echo "    RECEIVER: $1 decoded only $pct%, yet what did decode was strong ($best dB)."
    echo "          The path delivered; suspect the receiver or the turnaround timing."
  else
    echo "    UNCLEAR: $1 decoded $pct% at a best of $best dB, between a weak path and a"
    echo "          strong one. Read both recordings before believing either."
  fi
}

DEGRADED=0
echo "path, per direction (sender -> receiver):"
report "sender -> receiver (data)" "$TX" "$RX"
report "receiver -> sender (reply)" "$RX" "$TX"

# Retries of every kind. The harness used to count only the first of these,
# and on the recorded runs of 2026-09-25 that missed four of thirteen.
timeouts=$(grep -c 'msg="no acknowledgement; retransmitting"' "$TX")
srej=$(grep 'msg="frame received"' "$TX" | grep -c 'type=SREJ')
# A call's attempts are the sender's keyups before the first CONNACK arrived,
# less a first keyup that was the identification on its own. Builds before
# de39ce1 sent the ID as a keyup of its own just ahead of the CONNECT, as a
# routed call still does. Such a keyup is followed by the CONNECT without
# waiting for an answer, while a real retry comes only after the caller has
# waited out its acknowledgement timeout (4 s by default). So a first keyup
# followed by another within 4 s was the ID. Counted this way, the four
# transfers of 2026-09-25 that were analysed by hand give their 13 retries.
calls=$(awk '
  function secs(ts,  t) { split(substr(ts, 12, 12), t, ":"); return t[1]*3600 + t[2]*60 + t[3] }
  /msg="frame received"/ && /type=CONNACK/ {exit}
  /msg=transmitting/ { n++; match($0, /time=[^ ]+/); at[n] = secs(substr($0, RSTART+5, RLENGTH-5)) }
  END { if (n >= 2 && at[2] - at[1] < 4) n--; print n+0 }' "$TX")
connack=$(grep 'msg="frame received"' "$TX" | grep -c 'type=CONNACK')
steps=$(grep -c 'msg="rate control: no reply, stepping down"' "$TX")
echo "retries:"
if [ "$connack" -gt 0 ]; then
  echo "  call attempts      $calls (repeated CONNECTs: $((calls > 0 ? calls - 1 : 0)))"
else
  echo "  call attempts      $calls — no CONNACK was ever decoded"
fi
echo "  group timeouts     $timeouts"
echo "  SREJ resends       $srej"
echo "  rate steps down    $steps (no reply at the rung in use)"

[ "$DEGRADED" = 0 ] || echo "VERDICT: a direction delivered under 30%; read the lines above before taking this run as a result about the build."
exit 0
