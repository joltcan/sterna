# Sourced by the link harnesses: how to find and stop the modems on a station.
#
#   . "$(dirname "$0")/modem-procs.sh"
#   MODEM_PROCS=$(modem_procs "$BIN")
#   ssh "$host" "$MODEM_PROCS; modem_running" && die "$host already has a modem running"
#   ssh "$host" "$MODEM_PROCS; modem_stop; modem_wait_gone"
#
# modem_procs prints shell text for the station's own shell to run; it defines
# the functions below there. The names are worked out there too, because BIN
# is a path on the station and may hold a $HOME that only it can expand.
#
# A modem holds the sound card whatever its file is called, so three names are
# looked for:
#   sterna     the usual build
#   sterna-ab  what the systemd service runs it as. A check for "sterna" alone
#              misses the process most likely to be holding the card, and the
#              run then fails much later with "squelch never settled", which
#              sends the reader after audio levels (2026-09-06).
#   BIN's own  a build passed as BIN=.../sterna-HASH was neither seen by the
#              stale-process check nor stopped afterwards, and the run hung.
#
# BIN's name is cut to 15 characters: that is all of a process name the Linux
# kernel keeps, and all pgrep -x and pkill -x compare. Asked for the whole of
# a longer name, they match nothing. The cost is that another program whose
# name starts with the same 15 characters reads as this modem; refusing a run
# for that is the safe direction.
#
# Each name once: BIN is usually one of the first two, and a modem sent
# SIGINT twice may not get to finish the shutdown the first one started.
#
# Exact names (-x), never -f on the modem: -f matches the whole command line,
# and that includes the ssh command line carrying the pattern.
#
#   modem_running       true if a modem is running
#   modem_stop          SIGINT every modem (and client), so each runs its
#                       shutdown; a -record WAV is only written there
#   modem_wait_gone     wait up to 20 s for them to exit; status 3 if one has not
#   modem_stop_connect  SIGINT only the `connect` clients. They are the same
#                       binary under the same name as the modem, so the
#                       command word (the first argument) is what tells them
#                       apart. BIN must not contain a space.
modem_procs() {
  cat <<REMOTE
modem_names=\$(printf '%s\n' sterna sterna-ab "\$(basename "\$(eval echo $1)" | cut -c1-15)" | sort -u | tr '\n' ' ')
modem_running() { for n in \$modem_names; do pgrep -x "\$n" >/dev/null && return 0; done; return 1; }
modem_stop() { for n in \$modem_names; do pkill -INT -x "\$n" 2>/dev/null; done; return 0; }
modem_wait_gone() { for i in \$(seq 1 20); do modem_running || return 0; sleep 1; done; return 3; }
modem_stop_connect() {
  for n in \$modem_names; do for p in \$(pgrep -x "\$n"); do
    set -- \$(ps -o args= -p "\$p" 2>/dev/null)
    [ "\${2:-}" = connect ] && kill -INT "\$p" 2>/dev/null
  done; done; return 0
}
REMOTE
}
