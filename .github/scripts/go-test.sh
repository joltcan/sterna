#!/usr/bin/env bash
#
# Run `go test` with the arguments given, show everything it prints, and then
# list the tests that were skipped with their reasons.
#
#   .github/scripts/go-test.sh -race -timeout 60m ./...
#
# Why this exists: without -v, go test prints only "ok" for a package, so a
# runner that has none of debug/'s recordings, or runs under -race, skips tens
# of tests and the log says nothing about it (docs/TESTING.md, "What a fresh
# clone and CI do not run"). A green run that did not run what a reader
# supposed it ran is worth less than it looks, and that is invisible unless
# somebody asks. Listing the skips after every run makes it visible.
#
# What it must never do is change the answer. The exit status is go test's,
# whatever the summary below finds or fails to find, and -v only adds to what
# go test prints. Nothing is filtered out of the log: the list is read from a
# copy of it.
#
# POSIX awk only: ubuntu-latest has mawk, macos-latest BSD awk, windows-latest
# (Git Bash) gawk. Everything else is in bash, go and tee, which every runner
# has; there is nothing to install.
set -uo pipefail

log=$(mktemp "${TMPDIR:-/tmp}/go-test.XXXXXX") || exit 2
trap 'rm -f "$log"' EXIT

# A pipeline's status under pipefail is that of the last command in it to fail:
# go test's, unless tee failed too. Either way it is non-zero, and a log that
# could not be written fails the run as well.
status=0
go test -v "$@" 2>&1 | tee "$log" || status=$?

# The module path, to shorten the package names in the list. Through the
# environment and not -v: awk reads escape sequences in a -v value, which would
# corrupt a Windows path.
SKIP_MODULE=$(go list -m 2>/dev/null || true)
export SKIP_MODULE

# go test -v prints a test's log lines as they happen, under a header naming
# the test (=== RUN, === CONT or === NAME, the last two when parallel tests
# interleave), indented four columns; a reason that runs to several lines
# continues at eight. The "--- SKIP:" line comes after, so the reason is the
# last log call under the most recent header for that test. A package's tests
# are followed by its "ok", "FAIL" or "?" line, which is where its name is.
# Subtests print their "--- SKIP:" lines in a block after the parent's.
{
  echo
  awk '
    function flush(pkg,   i) {
      for (i = assigned + 1; i <= n; i++) pkgs[i] = pkg
      assigned = n
      split("", reason)
      cur = ""
    }
    function esc(s,   out, i) { # a pipe would end a markdown table cell
      out = ""
      while ((i = index(s, "|")) > 0) { out = out substr(s, 1, i - 1) "\\|"; s = substr(s, i + 1) }
      return out s
    }
    { sub(/\r$/, "") }
    # The result line of a subtest is indented too, so these come before the
    # log rules below.
    /^[ \t]*--- (PASS|FAIL):/ { next }
    /^[ \t]*--- SKIP: / {
      n++
      names[n] = $3
      reasons[n] = ($3 in reason) ? reason[$3] : "(no reason given)"
      delete reason[$3]
      next
    }
    /^=== (RUN|NAME|CONT)[ \t]/ { cur = $3; next }
    /^    [^ \t]/ { if (cur != "") reason[cur] = substr($0, 5); next }
    /^        / {
      if (cur != "" && (cur in reason)) { s = $0; sub(/^[ \t]+/, "", s); reason[cur] = reason[cur] " / " s }
      next
    }
    /^(ok|FAIL|\?)[ \t]+[^ \t]+[ \t]/ { flush($2); next }
    END {
      flush("(package not reported: the run ended inside it)")
      mod = ENVIRON["SKIP_MODULE"]
      md = ENVIRON["GITHUB_STEP_SUMMARY"]
      if (n == 0) {
        print "=== no test was skipped"
        if (md != "") print "### Skipped tests\n\nNone." >> md
        exit
      }
      print "=== SKIPPED: " n (n == 1 ? " test" : " tests") ", each with its own reason"
      if (md != "") print "### Skipped tests (" n ")\n\n| package | test | reason |\n|---|---|---|" >> md
      for (i = 1; i <= n; i++) {
        p = pkgs[i]
        if (mod != "" && index(p, mod "/") == 1) p = substr(p, length(mod) + 2)
        r = reasons[i]
        if (length(r) > 240) r = substr(r, 1, 237) "..."
        print "  " p ": " names[i] ": " r
        if (md != "") print "| `" p "` | `" names[i] "` | " esc(r) " |" >> md
      }
    }
  ' "$log"
  if [ "$status" != 0 ]; then
    echo "=== go test failed (exit $status), so this list may be incomplete"
  fi
}

exit "$status"
