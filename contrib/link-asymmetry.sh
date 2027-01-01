#!/usr/bin/env bash
#
# Measure a link in BOTH directions, interleaved, with enough samples to mean
# something.
#
# This exists because of an evening spent drawing conclusions from ten-frame
# runs. On 2026-09-04 a sweep of transmit drive read "-4 dB is best" from 8/10
# against 5/10, that setting was applied, and the link collapsed to 0/10 --
# whereupon the same setting that had scored 8/10 scored 7/20 twenty minutes
# later. The variance between identical runs was as large as the effect being
# measured. Nothing was learnt except how to break a working link.
#
# Three rules follow, and this script is all three:
#
#   1. INTERLEAVE. A link drifts -- radios warm, batteries sag, somebody walks
#      between the antennas. Measuring A then B attributes the drift to the
#      direction. Measuring A B A B A B does not.
#   2. ENOUGH SAMPLES. Ten frames cannot separate 60% from 80%. The default
#      here is 20 frames per cell and three rounds, so each direction gets 60,
#      and the per-round spread is printed so the reader can see the noise
#      rather than take the mean on trust.
#   3. WAIT FOR THE SQUELCH, NEVER SLEEP FOR IT. The gate reports "unlearned"
#      until it has measured a noise floor and treats unmeasured as busy, so a
#      station transmitted at too early is a station whose first frames are
#      delayed by carrier sense. This waits for the condition.
#
# The receiving station is run with `-ptt none` so it CANNOT transmit. That
# removes post-transmit deafness from the measurement entirely, which is worth
# more than it costs: a direction that fails here fails without any turnaround
# to blame.
#
# Usage:
#   contrib/link-asymmetry.sh <host-A> <host-B> [frames] [rounds] [mode]
#
# Example:
#   contrib/link-asymmetry.sh user@host-a.example user@host-b.example 20 3 QAM16-3/4
#
# Both stations transmit, each as its own callsign: A_CALL is <host-A>'s and
# B_CALL is <host-B>'s, and both are required. They, and anything else that
# belongs to a bench, can live in an env file; see contrib/bench.env.example.
# The calls go by the position of the host on the command line, so with A_SSH
# and B_SSH also set the hosts must come in that order: the opposite order is
# refused, because each station would identify with the other's call.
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

A=${1:?station A, e.g. user@host-a.example}
B=${2:?station B, e.g. user@host-b.example}
A_CALL=${A_CALL:?set A_CALL to station A callsign: it is what goes on the air (see contrib/bench.env.example)}
B_CALL=${B_CALL:?set B_CALL to station B callsign: it is what goes on the air (see contrib/bench.env.example)}
check_call A_CALL "$A_CALL"
check_call B_CALL "$B_CALL"
# A_CALL and B_CALL are paired with A_SSH and B_SSH wherever those are set
# (linkcheck.sh reads them that way), but here the hosts are arguments and the
# calls follow their position. Swapping the arguments to run the link the other
# way round would put each station on the air as the other, and nothing in the
# run would show it but the line printed before keying.
if [ "$A" = "${B_SSH:-}" ] || [ "$B" = "${A_SSH:-}" ]; then
  die "the hosts are in the opposite order to A_SSH (${A_SSH:-unset}) and B_SSH (${B_SSH:-unset}), so each station would identify with the other's call; give A_SSH first, or change A_CALL and B_CALL to match"
fi
N=${3:-20}
ROUNDS=${4:-3}
MODE=${5:-QAM16-3/4}
PROFILE=${PROFILE:-anyradio}
DEV=${DEV:-plughw:CARD=AllInOneCable,DEV=0}
PTT=${PTT:-serial:/dev/ttyACM0:dtr-rts}

# Per-station hardware. DEV and PTT stay the defaults for a matched pair; the
# role-specific variables below override them when the two stations are NOT the
# same interface -- which stopped being hypothetical when one AIOC's receive
# side failed and was replaced by a Digirig Mobile.
#
# The two are not interchangeable and the differences are silent. A Digirig
# keys on RTS ONLY: its DTR pin and its HID GPIO are physically unconnected, so
# an AIOC's "dtr-rts" keys nothing at all and the run reads as a dead link. Its
# audio also enumerates under a different card name, and its transmit audio
# must be on the left channel.
#
#   DEV=plughw:CARD=AllInOneCable,DEV=0   PTT=serial:/dev/ttyACM0:dtr-rts
#   DEV=plughw:CARD=digirig,DEV=0   PTT=serial:/dev/ttyUSB0:rts
DEV_A=${DEV_A:-$DEV}
DEV_B=${DEV_B:-$DEV}
PTT_A=${PTT_A:-$PTT}
PTT_B=${PTT_B:-$PTT}

# devfor/pttfor map a station to its own hardware.
devfor() { [ "$1" = "$A" ] && echo "$DEV_A" || echo "$DEV_B"; }
pttfor() { [ "$1" = "$A" ] && echo "$PTT_A" || echo "$PTT_B"; }
callfor() { [ "$1" = "$A" ] && echo "$A_CALL" || echo "$B_CALL"; }
BIN=${BIN:-'$HOME/src/sterna/sterna'}
# How a modem is found and stopped on a station, by every name it can have
# there, BIN's own included: see modem-procs.sh.
. "$(dirname "$0")/modem-procs.sh" || exit 1
MODEM_PROCS=$(modem_procs "$BIN")
# 60 printable bytes, which fits EVERY mode's payload -- BPSK-1/2 carries 64,
# against QAM16-3/4's 448. A fixed payload is also what makes a comparison
# across modes fair: same data, different modulation.
#
# The first version used 400 bytes and reported 0/40 at BPSK-1/2 while
# QAM16-3/4 managed 75%, which reads as the robust mode being catastrophically
# worse. It was not: every transmission failed to build, and the script threw
# the transmitter's output away without looking. Override with TEXT= for a
# full-size data frame on a mode that can carry one.
TEXT=${TEXT:-$(printf 'x%.0s' $(seq 1 60))}

[ "$A" != "$B" ] || die "station A and station B are the same host ($A)"

for h in "$A" "$B"; do
  ssh -o ConnectTimeout=10 -o BatchMode=yes "$h" true 2>/dev/null || die "$h unreachable"
  ssh "$h" "$BIN version" >/dev/null 2>&1 || die "$h has no working $BIN"
done
# Same build at both ends, or a difference between directions means nothing.
#
# Compared by checksum, not by the version string: that string embeds the
# binary's mtime rendered in LOCAL time, so two hosts in different timezones
# report different versions for byte-identical files. This check failed that
# way on its first run, with one station on CEST and the other on BST three
# seconds apart.
sa=$(ssh "$A" "sha256sum \$(eval echo $BIN) | cut -c1-16")
sb=$(ssh "$B" "sha256sum \$(eval echo $BIN) | cut -c1-16")
[ "$sa" = "$sb" ] || die "different builds:
  A: $sa  $(ssh "$A" "$BIN version")
  B: $sb  $(ssh "$B" "$BIN version")"
va=$(ssh "$A" "$BIN version" | head -1)
for h in "$A" "$B"; do
  ssh "$h" "$MODEM_PROCS; modem_running" \
    && die "$h already has sterna running; it holds the sound card"
done
echo "build: $va"
echo "mode: $MODE  profile: $PROFILE  ${N} frames x ${ROUNDS} rounds each way"
echo "$A transmits as $A_CALL, $B as $B_CALL"
echo

# rx_start <host> <logfile> -- receive-only, then WAIT for a learned floor.
rx_start() {
  local h=$1 log=$2
  ssh "$h" "setsid nohup $BIN rx -v -waveform ofdm -mode '$MODE' -profile $PROFILE \
      -ptt none -in $(devfor "$h") > $log 2>&1 < /dev/null & echo started" >/dev/null
  ssh "$h" "for i in \$(seq 1 60); do
              L=\$(grep 'msg=path' $log 2>/dev/null | tail -1)
              case \"\$L\" in *unlearned*|'') ;; *) exit 0;; esac
              sleep 2
            done
            exit 1" \
    || die "$h never learned a noise floor; it will treat the channel as busy"
}
# Counted with awk, not `grep -c ... || echo 0`: grep prints "0" AND exits
# non-zero when it matches nothing, so the fallback fires as well and the
# caller receives two lines. That turned every cell into an arithmetic error
# and every count into an empty string on this script's first real run.
rx_count() { ssh "$1" "awk '/msg=frame /{n++} END{print n+0}' $2 2>/dev/null || echo 0"; }
# The loudest peak this receiver saw while frames were arriving, and its
# median in-band SNR. Level and SNR together are what separate "too quiet"
# from "overloaded" from "genuinely worse path": raising gain moves the peak
# and leaves the SNR alone, so a direction that is down on SNR is not fixable
# with a knob. Reported per cell because that is the pair of numbers this
# script exists to put side by side.
rx_quality() {
  ssh "$1" "grep 'msg=path' $2 2>/dev/null | grep -o 'peak=\"[-0-9.]*' | tr -d 'peak=\"' | sort -n | tail -1 | tr -d '\n'
            echo -n ' '
            grep 'frame quality' $2 2>/dev/null | grep -o 'snr=\"[0-9.]*' | tr -d 'snr=\"' | sort -n | awk '{a[NR]=\$1} END{if(NR)printf \"%.1f\", a[int((NR+1)/2)]; else printf \"-\"}'"
}
# rx_stop <host> -- SIGINT the receiver and wait for it to exit, so that its
# shutdown has run and the sound card is free before the next cell, rather than
# sleeping for a guess. By exact name, every name it can have (see
# modem-procs.sh); -f would match the ssh command line carrying it. The
# wait is bounded and fails loudly: a receiver that will not exit still holds
# the card, and the next cell's count would be garbage.
rx_stop() {
  local rc
  ssh "$1" "$MODEM_PROCS; modem_stop; modem_wait_gone" >/dev/null 2>&1
  rc=$?
  [ "$rc" = 0 ] || die "$1: sterna did not stop (ssh exit $rc; 3 = still running 20 s after SIGINT); it may be holding the sound card"
}

# one_cell <tx-host> <rx-host> <rx-log> -- leaves the number of frames decoded
# in CELL. It is not printed and captured with $(...), because a die inside a
# command substitution ends only that subshell: a transmitter that sent fewer
# frames than asked would print its failure and the script would go on to key
# the other direction and print a round that was never measured.
CELL=0
one_cell() {
  local tx=$1 rx=$2 log=$3
  local before after
  before=$(rx_count "$rx" "$log")
  # The transmitter's own count of what it put on the air, checked rather
  # than assumed. A payload that does not fit the mode, a busy card or a
  # keyer that will not open all report zero frames sent -- and a cell that
  # silently transmitted nothing reads as a channel that heard nothing, which
  # is the same number for the opposite reason.
  local sent
  local d p c
  d=$(devfor "$tx"); p=$(pttfor "$tx"); c=$(callfor "$tx")
  # -mycall is not optional: this keys a real transmitter, and tx identifies
  # it: in the first keyup and the last, and again beside a frame sent nine
  # minutes or more after the last identification, each time behind the test
  # frame in the same keyup. rx reports an identification on a line of its own,
  # so the count below is test frames only.
  sent=$(ssh "$tx" "$BIN tx -mycall '$c' -waveform ofdm -mode '$MODE' -profile $PROFILE \
      -count $N -interval 1s -text '$TEXT' -in $d -out $d -ptt $p 2>&1 \
      | grep -c 'msg=sent'")
  if [ "${sent:-0}" -ne "$N" ]; then
    # The receiver is still up and holding its sound card; the script is about
    # to end, so stop it here.
    rx_stop "$rx"
    die "$tx put $sent of $N frames on the air at $MODE; the payload may not fit
  the mode (BPSK-1/2 carries 64 bytes, QAM16-3/4 carries 448) or the card is busy"
  fi
  after=$(rx_count "$rx" "$log")
  CELL=$((after - before))
}

# The files a run leaves on a station go in a directory mktemp makes for it.
# They used to have fixed names in /tmp, which any other account on the
# station can create first, as a file or as a link: the run then wrote
# through it, or read back what that account had put there (security review
# 2026-12-28, L-27). A name mktemp made did not exist until it made it, and
# is the run's alone. The directories are left behind, like the recordings
# in them: they are the evidence of the run.
ALOG=$(ssh "$A" 'mktemp -d /tmp/sterna-asym.XXXXXX')
BLOG=$(ssh "$B" 'mktemp -d /tmp/sterna-asym.XXXXXX')
[ -n "$ALOG" ] && [ -n "$BLOG" ] || die "mktemp could not make a directory under /tmp on both stations ($A: '$ALOG', $B: '$BLOG')"
ALOG=$ALOG/rx.log
BLOG=$BLOG/rx.log

declare -a AB BA
for r in $(seq 1 "$ROUNDS"); do
  # A -> B
  rx_stop "$B"; rx_start "$B" "$BLOG"
  one_cell "$A" "$B" "$BLOG"; ab=$CELL
  qab=$(rx_quality "$B" "$BLOG")
  rx_stop "$B"
  # B -> A
  rx_stop "$A"; rx_start "$A" "$ALOG"
  one_cell "$B" "$A" "$ALOG"; ba=$CELL
  qba=$(rx_quality "$A" "$ALOG")
  rx_stop "$A"
  AB+=("$ab"); BA+=("$ba")
  printf 'round %d:  A->B %2d/%d [peak %s dBFS, SNR %s dB]   B->A %2d/%d [peak %s dBFS, SNR %s dB]\n' \
    "$r" "$ab" "$N" ${qab:-? ?} "$ba" "$N" ${qba:-? ?}
done

sum() { local t=0; for v in "$@"; do t=$((t+v)); done; echo "$t"; }
tot=$((N * ROUNDS))
sab=$(sum "${AB[@]}"); sba=$(sum "${BA[@]}")
echo
printf 'A -> B : %d/%d  (%d%%)   per round: %s\n' "$sab" "$tot" $((100*sab/tot)) "${AB[*]}"
printf 'B -> A : %d/%d  (%d%%)   per round: %s\n' "$sba" "$tot" $((100*sba/tot)) "${BA[*]}"
echo
echo "Read the per-round figures before believing the totals. If the spread"
echo "within one direction is as wide as the gap between directions, this run"
echo "has not measured an asymmetry -- it has measured the noise, and the"
echo "answer is more rounds rather than a conclusion."
