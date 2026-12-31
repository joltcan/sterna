# Releasing

How a release is made, what is in it, how to check it, and what has to be done
once, before the repository goes public. Merging into `main` and tagging are
the maintainer's: nothing here is run by an automated session.

The release workflow is [`.github/workflows/release.yml`](../.github/workflows/release.yml).
It runs when a tag starting with `v` is pushed, and it has not yet run on a real
tag, which is why the dry run below comes first.

## Naming

Versions are `v0.1.0-alpha.N`, counting `N` up from 1. The suffix is a semver
pre-release marker, and the workflow reads it: a tag containing `-` publishes a
**pre-release**, so GitHub never offers an alpha as the latest stable release.
`v0.1.0-alpha.1` also sorts before `v0.1.0`, so the first stable release
supersedes the alphas without renumbering anything.

A tag is permanent once the repository is public: the Go module proxy caches a
version the first time anyone fetches it, and moving the tag would give two
people different code under the same name. If a
public release is wrong, ship `alpha.N+1`. While the repository is private a tag
can still be deleted and made again.

## Before tagging

Everything below is the maintainer's to run. The release gate re-runs vet and
the race suite, but a failure there lands on the tag, so find it first.

1. **Write the release notes.** Add the version's section to
   [`RELEASE-NOTES.md`](RELEASE-NOTES.md), newest first, and date it in the
   commit that will be tagged, in place of "not yet tagged". It is what the
   draft release's notes are made from (see
   [Tagging the release](#tagging-the-release)), so write it for that page:
   name files by their path in the repository, in backticks, as the
   workflow's body does, and say what was measured rather than what has not
   run yet, which the checks below change before the release is published.

2. **Get the commit onto `main`, by pull request.** Nobody pushes `main`
   directly: the work is on a branch, the branch is pushed, and the maintainer
   merges its pull request. Sterna Bot's commits carry no sign-off and need
   none, as long as the bot is both their author and their committer, so do
   not rebase or amend them on the way. A person's commit needs that person's
   `Signed-off-by` (`git commit -s`). The pre-push hook refuses any other
   unsigned commit, and a tag over one, and the `dco` job in `ci.yml` makes
   the same check on the pull request (step 4).
   [`AI_POLICY.md`](../AI_POLICY.md) says why the sign-off is a human's act,
   and what merging a pull request of the bot's does and does not promise.

   This step assumes the pull request is merged with a merge commit, which
   leaves its commits as they are. A squash or a rebase merge makes new
   commits on GitHub, and nothing checks those: the `dco` job does not run on
   a push to `main`, and the hook has no part in a merge made there. With a
   merge commit, the commit to be tagged is the tip of `main` after the
   merge, the merge commit itself: the release notes' date from step 1 goes
   in with the pull request, and the steps below are run on the merge commit.
   Of the hosted checks in step 4, the runs to read are those of the push to
   `main`, which ran on the commit that landed; the pull request's ran before
   that commit existed. `ci.yml` and `lint.yml` cancel a run still in
   progress only on a pull request, when a newer push to it starts another; a
   run on a push to `main` is left to finish, also when a second merge
   follows soon after the first.

   A branch that is already on the remote can be brought up to a newer `main`
   and pushed again, also when `main` holds a commit that is neither the
   bot's own nor signed off by a person, which a merge commit made on GitHub
   is likely to be: the hook checks only the commits that no branch of a
   remote has, as of the last fetch ([`TESTING.md`](TESTING.md)). Until 2026-12-28 it checked
   everything between the remote's tip of the branch and the new one, and
   refused such a push.

3. **The local gate**, from a clean tree at the commit to be tagged:

   ```bash
   git ls-files -z -- '*.go' | xargs -0 gofmt -l && go vet ./... && go test -race -count=1 -timeout 60m ./...
   ```

   gofmt runs over the tracked files, as the pre-push hook runs it, and not
   over `.`, where it walks into dot-directories that are no part of the
   repository. It must print nothing. `phy/ofdm` took 1042 s of the race run
   on a 12-core Apple M4 Pro on 2026-12-29; `-timeout 60m` matters, because
   `go test`'s default of ten minutes is a hang detector, not a limit this
   suite is meant to fit in.
   Run it where `debug/` (the recorded on-air evidence the fixture tests read)
   exists: without it those tests skip, silently, and the gate passes on less
   than it looks like.

4. **The hosted checks.** `CI`, `Lint`, `Vulnerabilities` and `Licenses` run
   on the pull request, and again on the push to `main` that merging it makes.
   See that all four passed on the commit to be tagged, or dispatch them on it
   from the Actions tab. The `-timeout 60m` on the race suite was set from a
   workstation's measurements, not a hosted runner's, so on the first run note
   how long `phy/ofdm` and `internal/link` take under `-race`, and raise the
   timeout in `ci.yml` and `release.yml` if either is anywhere near it.

5. **The slow contracts, by hand.** A few tests in `internal/link` wait out
   timers built for a real channel, or a physical period, and skip unless
   `LINK_SOAK=1`. They are not part of any gate. They cover a session that
   failed to tear down (on the bench both stations went on beaconing their
   identification into a dead link every nine minutes for two hours) and long
   frames through clock wander. Run them without `-race`, which
   the clock-wander one is written for, with the evidence fixtures in `debug/`:

   ```bash
   LINK_SOAK=1 go test -count=1 -timeout 30m -v ./internal/link/ 2>&1 | grep -E 'set LINK_SOAK=1 to run|^(ok|FAIL)'
   ```

   `grep -n 'soakOnly(t' internal/link/*_test.go` lists which tests they are. Any
   line saying `set LINK_SOAK=1 to run` means the variable did not reach a test.

6. **Look for what should not ship.** The archives carry `docs/` and `contrib/`
   whole, so anything in either is published. Search the tree for the
   maintainer's private paths and home-network addresses:

   ```bash
   git grep -n -i -E 'seafile|/Users/' ; git grep -n -E '(^|[^0-9.])(10\.[0-9]{1,3}|192\.168|172\.(1[6-9]|2[0-9]|3[01]))\.[0-9]{1,3}\.[0-9]{1,3}($|[^0-9])'
   ```

   The second search will also match documentation addresses and test data;
   read each hit rather than expecting none.

## The dry run

`release.yml` has never run, so its publish path (artifact download, archive
assembly, checksums, the release action) is untested, and a tag that fails
there is a tag that has to be deleted. Find out on a throwaway one, **while the
repository is still private**:

```bash
git fetch origin ; SHA=$(git rev-parse origin/main) ; git tag -a v0.0.0-dryrun.1 -m "throwaway: dry run of release.yml" "$SHA" ; git push origin v0.0.0-dryrun.1
```

The tag has to be on a commit that is **already on `origin/main`**: the pre-push
hook checks the sign-off of every commit a push would newly put on the remote,
tag or not. It also has to contain the workflow being tried, because a tag push
runs the workflow file as it is at that commit. Watch the run from the Actions
tab, or with `gh run list --workflow release.yml`.

The release it makes is a draft and a pre-release, so nobody else sees it. Check:

- All six archives are there, plus `SHA256SUMS`.
- `SHA256SUMS` verifies (see below), and an unpacked archive passes it too.
- `sterna version` in an unpacked binary prints `v0.0.0-dryrun.1`.
- The macOS build is the CoreAudio one: `otool -L sterna` lists `CoreAudio.framework`,
  and `sterna rx -h` shows `coreaudio` as the default backend. (The workflow
  fails the job if the framework is missing; this is the same check by eye.)
- The archive holds what the list below says and nothing else.

Then remove the release and the tag:

```bash
gh release delete v0.0.0-dryrun.1 --yes ; git push origin --delete v0.0.0-dryrun.1 ; git tag -d v0.0.0-dryrun.1
```

Deleting a tag is safe only while the repository is private and the module proxy
has never fetched it; after that, never. If the dry run was green, the real tag
can go on **the same commit**: it is already on `origin/main` and has already
been through the workflow.

## Tagging the release

```bash
git tag -s v0.1.0-alpha.1 -m "first alpha" ; git push origin v0.1.0-alpha.1
```

The workflow then:

1. runs `go vet` and `go test -race -count=1 -timeout 60m ./...` on the newest
   Go (not on the 1.23 that `go.mod` declares as the floor: that one no longer
   gets security fixes, and a release carries the standard library it was built
   with);
2. builds six targets, the four Linux and Windows ones on Linux with
   `CGO_ENABLED=0`, the two macOS ones on a macOS runner with cgo, which is how
   they get CoreAudio;
3. assembles the archives and `SHA256SUMS` in one job;
4. publishes a **draft** pre-release.

Read the draft, edit the notes, and publish it by hand. Nothing is public until
you do. The notes are the version's section of
[`RELEASE-NOTES.md`](RELEASE-NOTES.md), added to the draft beside the body the
workflow writes, which is generic across releases; check its known issues
against what has been done since it was written, a decision from
[Going public](#going-public) among them. To run a release again, dispatch
`Release` from the Actions tab with the **tag** chosen in "Use workflow from";
run from a branch it does nothing. It uses the workflow file as it is at that
tag, so a workflow fix needs a new tag.

## What is in a release

Six archives, named `sterna-TAG-OS-ARCH`:

| OS | Archives |
|---|---|
| Linux | `linux-amd64`, `linux-arm64` (64-bit Raspberry Pi OS), `linux-armv7` (32-bit) — `.tar.gz` |
| Windows | `windows-amd64` — `.zip` |
| macOS | `darwin-arm64` (Apple silicon), `darwin-amd64` (Intel) — `.tar.gz`; macOS 13 (Ventura) or later |

`armv7` is spelled with the `v` on purpose: a 64-bit Pi runs the 32-bit binary
without complaint, about a third slower, so one character should not be all that
tells the two apart.

Each unpacks to one directory holding `sterna` (`sterna.exe` on Windows),
`README.md`, `LICENSE`, `LICENSE-go`, `AI_POLICY.md`, `CONTRIBUTING.md`,
`SECURITY.md`, `docs/` and `contrib/`. `LICENSE-go` is the Go licence of the
toolchain that built the binary: the runtime and standard library are linked in
statically, and their BSD-3-Clause terms ask for the notice to travel with a
binary. The Linux and Windows binaries are static; the macOS ones link only
Apple's own frameworks.

The macOS binaries are not signed by Apple or notarised. If macOS refuses to
open one because it came from the internet, `xattr -dr com.apple.quarantine` on
the unpacked folder clears the mark. They carry the bundle identifier and
microphone usage string from `packaging/darwin/Info.plist`, but no stable
signature: the arm64 binary has only the linker's ad-hoc signature, and the
amd64 one (checked with `codesign -dv`) none at all. Run from a terminal,
microphone access belongs to the terminal: macOS asks once, and the grant
covers later releases too. Run from a LaunchAgent or cron job, macOS judges the
binary itself, and with no stable signature each new release is asked about
again. "Signing the macOS build" in the README, and `make sign`, are the local
answer to that for your own builds.

## Verifying a download

`SHA256SUMS` lists every archive and then every bare binary, by its path inside
its archive. In the folder you downloaded into:

```bash
sha256sum -c SHA256SUMS --ignore-missing
```

On macOS use `shasum -a 256 -c SHA256SUMS --ignore-missing`. In Windows
PowerShell there is no equivalent: run `Get-FileHash -Algorithm SHA256` on the
`.zip` and compare it by eye with its line in the file. Unpack an archive first
and the same command also checks the binary inside it.

**`SHA256SUMS` is not signed.** It shows that a download is the file the release
page lists, not who made it; a checksum fetched from the same place as the file
cannot do more than that. Signing it, or attaching a build-provenance
attestation, is not done yet and is a decision to take before the first stable
release.

**Rebuilding and comparing.** The archives are assembled deterministically
(sorted entries, the commit's time on every file, owner root, no name or time in
the gzip header), but you cannot reproduce one by running a compiler, which is
why each bare binary has a line of its own. To check a binary, build the tag
from a clean git checkout and compare:

```bash
TAG=v0.1.0-alpha.1 ; git clone --quiet --branch "$TAG" . "../sterna-$TAG" && make -C "../sterna-$TAG" dist VERSION="$TAG" && shasum -a 256 "../sterna-$TAG/dist/sterna-linux-amd64"
```

Run it from the top of a checkout, and compare the result with the
`sterna-$TAG-linux-amd64/sterna` line of `SHA256SUMS`.

Three things decide whether the bytes match. The Go: `go version -m sterna` on
a released binary prints which one built it, and the workflow uses the newest
at the time. The checkout: the toolchain stamps the commit and whether the tree
is clean into the binary, so a source archive or a modified tree gives a
different file. And that it is a clone, not `git worktree add`: Go takes the
commit stamp only from a `.git` directory, and a worktree has a `.git` file, so
its build carries no stamp, or the stamp of a checkout it sits inside, and
never matches. Given those, the Linux and Windows binaries come out identical
at any path. The macOS ones also depend on the path they were built at, which
the runner's is not yours, so expect those two lines not to match.

## Going public

Everything above works while the repository is private. These are the things
that have to be done before, or as, it stops being. Two are settled and say
so: the name and the automatic triggers. Of the rest several are decisions,
and none is done by a session.

- **The name is decided: sterna, kept.** It is in the repository, the module
  path in `go.mod` (which every import of `wire` and `phy` carries), the
  binary, and the macOS bundle identifier in `packaging/darwin/Info.plist`,
  and none of them needs changing.
- **Run the similarity scan** that [`AI_POLICY.md`](../AI_POLICY.md) requires
  before a public release. It has not been run yet, and nothing should say it
  has until it has.
- **Enable private vulnerability reporting**: Settings, Code security, Private
  vulnerability reporting. `SECURITY.md` names it as the way to report ("Report a
  vulnerability" on the Security tab), and the button does not exist until this
  is on.
- **The automatic triggers are back**, in a commit of their own. The commit
  "ci: manual-only workflows while the project is private" had made the four
  check workflows manual-only to save Actions minutes. `ci.yml`, `lint.yml`,
  `licenses.yml` and `vuln.yml` run again on a pull request, on a push to
  `main` and by hand, and `vuln.yml` weekly as well (Mondays 05:17 UTC, from
  the default branch), because a new advisory arrives between commits. A
  public repository's standard runners are free. A private one's are not, and
  there the `CI` matrix bills its macOS legs at ten times and its Windows legs
  at twice the Linux rate: if these triggers reach `main` while the repository
  is still private, every pull request and every merge spends those minutes
  until it is public, or until that one commit is reverted.
- **The DCO check** is the `dco` job in `ci.yml`: it fails a pull request with a
  commit that has no `Signed-off-by` from a person. It checks every non-merge
  commit the pull request's head has that its base branch does not, and passes without a
  sign-off only a commit whose author and committer e-mail are both Sterna
  Bot's (`f+sterna-bot@mekk.com`), and only when the pull request's head is a
  branch of this repository. In a pull request from a fork that identity
  earns nothing, and every commit needs a person's sign-off
  ([`CONTRIBUTING.md`](../CONTRIBUTING.md)). A sign-off by a bot does not
  count, because only a person can make
  the DCO's certification (`AI_POLICY.md`): the job ignores any `Signed-off-by`
  with `[bot]` in its name or address, and Sterna Bot's, and it fails a commit
  that still carries one next to a person's, because no published commit
  carries a tool's sign-off. That includes Dependabot's own
  (`Signed-off-by: dependabot[bot] <support@github.com>`, which it puts on
  every commit), so a Dependabot pull request fails the job until the maintainer
  has re-signed its commits **with the bot's line taken off**. A plain
  `git commit --amend --no-edit -s` would leave Dependabot's line beside the
  maintainer's. On the pull request's branch:

  ```sh
  BASE=$(git merge-base origin/main HEAD)
  git rebase "$BASE" --exec 'git log -1 --format=%B | grep -viE "^signed-off-by:.*(\[bot\]|sterna-bot@|sterna bot)" | git commit --amend -s -F -'
  git push --force-with-lease
  ```

  The author stays `dependabot[bot]`; the committer, and the only sign-off, is
  the maintainer's. Dependabot stops rebasing a branch someone else has pushed
  to, so merge it promptly. The commits are re-signed where they are, from
  the branch's merge base with `origin/main`; they need not be rebased onto
  `origin/main` for it. The pre-push
  hook makes the same check on the commits a
  push newly puts on the remote, from a clone that has it installed, merge commits included, and the
  `dco` job on a pull request. The DCO GitHub App is the
  alternative if the sign-off should also be matched to the commit author,
  though it too would have to be told not to accept a bot, and to pass Sterna
  Bot's unsigned commits. Then, in the branch protection rules for `main`,
  require a pull request and mark the `CI`, `Lint` and DCO checks as required.
  Until that is set, "nobody pushes `main`" is a rule and not a lock: neither
  the hook nor any workflow refuses a direct push to it.
- **A pull request that touches `.github/` or `.githooks/` is read there
  first.** Its checks are the workflows as the pull request has them, so a
  change to `ci.yml`, to `.github/scripts/go-test.sh` or to the `dco` step
  can make every required check pass on the contributor's terms. Read that
  part of the diff before believing a green check, on every such pull
  request, the bot's included. `.github/CODEOWNERS` names the maintainer for
  both directories; in the branch protection rules for `main`, switch on
  "Require review from Code Owners", or the file only asks.
- **Check the pinned actions against GitHub before the first run.** Four
  actions are pinned by commit. `softprops/action-gh-release` was checked
  when it was pinned. `actions/upload-artifact` (v7.0.1),
  `actions/download-artifact` (v8.0.1) and `golang/govulncheck-action`
  (v1.0.4) were pinned on 2026-12-28 from commits read in other projects'
  workflow files on the maintainer's machine, with no network. Confirm each:

  ```bash
  git ls-remote https://github.com/actions/upload-artifact 'refs/tags/v7.0.1*'
  git ls-remote https://github.com/actions/download-artifact 'refs/tags/v8.0.1*'
  git ls-remote https://github.com/golang/govulncheck-action 'refs/tags/v1.0.4*'
  ```

  Where a tag gives two lines, the commit is the one ending in `^{}`; the
  other is the tag object, and comparing the pin with that makes a right pin
  look wrong.
  `actions/checkout@v5`, `actions/setup-go@v7` and
  `golangci/golangci-lint-action@v9` are still pinned by tag, because no
  commit for those versions could be read locally; pin them the same way.
  Nothing verifies the release tag's signature, though the tag is made with
  `git tag -s`: a `git verify-tag` step needs the maintainer's public key in
  the repository, which is the maintainer's to add.
- **The workflows have never run on GitHub.** They were written and changed
  while the repository was private and its workflows manual-only, and what
  is known of them is from reading and from parsing the YAML. The first run
  of each is a test of the workflow, not of the code.
- **Run the slow contracts** (`LINK_SOAK`, above) on the commit being released.
- **Dry-run `release.yml`** on a throwaway tag first, while it can still be
  deleted.
