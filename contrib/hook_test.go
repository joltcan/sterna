package contrib

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The identities the hook tells apart. The bot's address is the one the hook
// exempts; the other two are people as far as it can tell, and "GitHub" stands
// for the committer of a merge made with the button on a pull request.
const (
	hookBot    = "Sterna Bot <f+sterna-bot@mekk.com>"
	hookPerson = "Pat Person <pat@example.org>"
	hookGitHub = "GitHub <noreply@github.com>"
)

// hookRepos is a bare repository standing in for the remote and two clones of
// it: work, which pushes through the repository's own .githooks/pre-push, and
// web, which has no hook and makes the commits that appear on the remote the
// way a merge on GitHub does.
type hookRepos struct {
	t                 *testing.T
	env               []string
	remote, work, web string
}

// newHookRepos builds the three repositories with one signed commit on main.
// Nothing here reaches a network: the remote is a directory.
func newHookRepos(t *testing.T) *hookRepos {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the pre-push hook is a POSIX shell script")
	}
	for _, tool := range []string{"git", "sh"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s here", tool)
		}
	}
	hooks, err := filepath.Abs(filepath.Join("..", ".githooks"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()

	// The hook runs gofmt, go vet and go test before it reads a sign-off.
	// Stubbed, as harness_test.go stubs pgrep: the real ones would run this
	// test suite from inside itself, in a repository with no Go in it.
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"go", "gofmt"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Every GIT_ variable is dropped. A test run from a hook or a rebase
	// inherits GIT_DIR, which would point these commands at the real
	// repository, and a session exports GIT_AUTHOR_* as the bot, which would
	// quietly make every "person" here the bot. No user or system config
	// either: a signing key or a hooksPath of the developer's is not part of
	// the scenario.
	r := &hookRepos{t: t, remote: filepath.Join(dir, "remote.git"), work: filepath.Join(dir, "work"), web: filepath.Join(dir, "web")}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") && !strings.HasPrefix(kv, "PATH=") && !strings.HasPrefix(kv, "HOME=") {
			r.env = append(r.env, kv)
		}
	}
	r.env = append(r.env,
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"HOME="+dir,
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
	)

	r.must(dir, hookPerson, "init", "-q", "--bare", "-b", "main", r.remote)
	r.must(dir, hookPerson, "init", "-q", "-b", "main", r.work)
	r.must(r.work, hookPerson, "config", "core.hooksPath", hooks)
	r.must(r.work, hookPerson, "remote", "add", "origin", r.remote)
	r.commit(r.work, hookPerson, "the first commit", "Signed-off-by: "+hookPerson)
	if out, err := r.git(r.work, hookPerson, "push", "-u", "origin", "main"); err != nil {
		t.Fatalf("pushing the first, signed commit was refused: %v\n%s", err, out)
	}
	r.must(dir, hookPerson, "clone", "-q", r.remote, r.web)
	return r
}

// git runs one git command in dir as who, author and committer both.
func (r *hookRepos) git(dir, who string, args ...string) (string, error) {
	r.t.Helper()
	name, email, ok := strings.Cut(strings.TrimSuffix(who, ">"), " <")
	if !ok {
		r.t.Fatalf("not an identity: %q", who)
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(append([]string{}, r.env...),
		"GIT_AUTHOR_NAME="+name, "GIT_AUTHOR_EMAIL="+email,
		"GIT_COMMITTER_NAME="+name, "GIT_COMMITTER_EMAIL="+email)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (r *hookRepos) must(dir, who string, args ...string) string {
	r.t.Helper()
	out, err := r.git(dir, who, args...)
	if err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(out)
}

// commit makes an empty commit; trailer, when given, is its last paragraph.
func (r *hookRepos) commit(dir, who, subject, trailer string) {
	r.t.Helper()
	args := []string{"commit", "-q", "--allow-empty", "-m", subject}
	if trailer != "" {
		args = append(args, "-m", trailer)
	}
	r.must(dir, who, args...)
}

// mergedOnTheWeb puts an unsigned merge commit by a third identity on the
// remote's main, which is what merging a pull request on GitHub leaves there,
// and fetches it into work as a contributor would before bringing a branch up
// to date.
func (r *hookRepos) mergedOnTheWeb(subject string) {
	r.t.Helper()
	r.must(r.web, hookGitHub, "fetch", "-q", "origin")
	r.must(r.web, hookGitHub, "checkout", "-q", "-B", "main", "origin/main")
	r.must(r.web, hookGitHub, "checkout", "-q", "-b", "pr-"+strings.ReplaceAll(subject, " ", "-"))
	r.commit(r.web, hookBot, "work behind "+subject, "")
	r.must(r.web, hookGitHub, "checkout", "-q", "main")
	r.must(r.web, hookGitHub, "merge", "-q", "--no-ff", "-m", subject, "-")
	r.must(r.web, hookGitHub, "push", "-q", "origin", "main")
	r.must(r.work, hookPerson, "fetch", "-q", "origin")
}

// pushed reports whether the remote's ref is at work's HEAD: a push the hook
// let through must also have arrived.
func (r *hookRepos) pushed(ref string) bool {
	r.t.Helper()
	return r.must(r.remote, hookPerson, "rev-parse", ref) == r.must(r.work, hookPerson, "rev-parse", "HEAD")
}

// A branch that is already on the remote is brought up to a main that has
// gained a merge commit nobody signed, and pushed again. The hook used to
// check everything between the remote's tip of the branch and the new one,
// main's commits included, and refused the push over a commit the remote
// already had on main. What the push newly publishes is still checked: a
// person's unsigned commit and a commit with the bot's sign-off are refused.
func TestHookChecksOnlyCommitsNewToTheRemote(t *testing.T) {
	for _, how := range []string{"merge", "rebase"} {
		t.Run(how, func(t *testing.T) {
			r := newHookRepos(t)
			r.must(r.work, hookBot, "checkout", "-q", "-b", "topic")
			r.commit(r.work, hookBot, "the branch's own work", "")
			if out, err := r.git(r.work, hookBot, "push", "-u", "origin", "topic"); err != nil {
				t.Fatalf("a new branch of the bot's commits was refused: %v\n%s", err, out)
			}

			r.mergedOnTheWeb("merged on the web")
			var out string
			var err error
			if how == "merge" {
				// The merge commit is the bot's own, so it needs no sign-off;
				// the one it brings in from main is the one in question.
				r.must(r.work, hookBot, "merge", "-q", "--no-ff", "-m", "bring topic up to main", "origin/main")
				out, err = r.git(r.work, hookBot, "push", "origin", "topic")
			} else {
				r.must(r.work, hookBot, "rebase", "-q", "origin/main")
				out, err = r.git(r.work, hookBot, "push", "--force-with-lease", "origin", "topic")
			}
			if err != nil {
				t.Fatalf("a pushed branch brought up to main by %s was refused over main's own commits: %v\n%s", how, err, out)
			}
			if !r.pushed("topic") {
				t.Fatalf("the push was let through but the remote's topic did not move\n%s", out)
			}

			r.commit(r.work, hookPerson, "a person forgot the sign-off", "")
			out, err = r.git(r.work, hookPerson, "push", "origin", "topic")
			if err == nil || r.pushed("topic") {
				t.Fatalf("a person's unsigned commit was pushed\n%s", out)
			}
			if !strings.Contains(out, "no person's Signed-off-by") || !strings.Contains(out, "a person forgot the sign-off") {
				t.Fatalf("the refusal does not name the unsigned commit:\n%s", out)
			}
			if strings.Contains(out, "merged on the web") {
				t.Fatalf("the refusal blames a commit the remote already has:\n%s", out)
			}
			r.must(r.work, hookPerson, "reset", "-q", "--hard", "HEAD~1")

			r.commit(r.work, hookBot, "the bot signed off", "Signed-off-by: "+hookBot)
			out, err = r.git(r.work, hookBot, "push", "origin", "topic")
			if err == nil || r.pushed("topic") {
				t.Fatalf("a commit carrying the bot's sign-off was pushed\n%s", out)
			}
			if !strings.Contains(out, "a bot's Signed-off-by") || !strings.Contains(out, "the bot signed off") {
				t.Fatalf("the refusal does not name the bot-signed commit:\n%s", out)
			}
			r.must(r.work, hookBot, "reset", "-q", "--hard", "HEAD~1")

			// With the sign-off, the same person's commit goes through, so
			// the refusals above were about the sign-off and nothing else.
			r.commit(r.work, hookPerson, "a person signed off", "Signed-off-by: "+hookPerson)
			if out, err = r.git(r.work, hookPerson, "push", "origin", "topic"); err != nil || !r.pushed("topic") {
				t.Fatalf("a person's signed commit was refused: %v\n%s", err, out)
			}
		})
	}
}

// A new branch is checked the same way: what main already has on the remote
// is not this push's, and what the branch adds is.
func TestHookChecksANewBranchForItsOwnCommits(t *testing.T) {
	r := newHookRepos(t)
	r.mergedOnTheWeb("merged before the branch")
	r.must(r.work, hookPerson, "checkout", "-q", "-b", "fresh", "origin/main")
	r.commit(r.work, hookPerson, "unsigned on a new branch", "")
	out, err := r.git(r.work, hookPerson, "push", "origin", "fresh")
	if err == nil {
		t.Fatalf("a person's unsigned commit on a new branch was pushed\n%s", out)
	}
	if !strings.Contains(out, "unsigned on a new branch") || strings.Contains(out, "merged before the branch") {
		t.Fatalf("the refusal names the wrong commits:\n%s", out)
	}
	r.must(r.work, hookPerson, "reset", "-q", "--hard", "HEAD~1")
	r.commit(r.work, hookBot, "the bot's on a new branch", "")
	if out, err = r.git(r.work, hookBot, "push", "origin", "fresh"); err != nil || !r.pushed("fresh") {
		t.Fatalf("a new branch cut from main with the bot's commit was refused: %v\n%s", err, out)
	}
}

// A contributor's clone has two remotes: the project's, which is fetched, and
// their own fork, whose main is as old as the day it was made. A branch cut
// from the project's main and pushed to the fork carries main's newer commits
// to a remote that does not have them yet. They are the project's, on a
// remote this clone knows, and not the contributor's to sign: a range of only
// the pushed-to remote's branches refused this push over the web merge, which
// is the refusal the test above is about, met from the other side.
func TestHookTakesEveryRemotesBranchesAsPublished(t *testing.T) {
	r := newHookRepos(t)
	fork := filepath.Join(filepath.Dir(r.remote), "fork.git")
	r.must(r.web, hookPerson, "clone", "-q", "--bare", r.remote, fork)
	r.must(r.work, hookPerson, "remote", "add", "fork", fork)
	r.must(r.work, hookPerson, "fetch", "-q", "fork")

	r.mergedOnTheWeb("merged after the fork was made")
	r.must(r.work, hookPerson, "checkout", "-q", "-b", "topic", "origin/main")
	r.commit(r.work, hookPerson, "the contributor's signed work", "Signed-off-by: "+hookPerson)
	out, err := r.git(r.work, hookPerson, "push", "fork", "topic")
	if err != nil {
		t.Fatalf("a branch cut from the project's main was refused on its way to a fork with an older main: %v\n%s", err, out)
	}
	if r.must(fork, hookPerson, "rev-parse", "topic") != r.must(r.work, hookPerson, "rev-parse", "HEAD") {
		t.Fatalf("the push was let through but the fork's topic is not at HEAD\n%s", out)
	}

	// The contributor's own unsigned commit is still theirs to sign.
	r.commit(r.work, hookPerson, "unsigned on the way to the fork", "")
	out, err = r.git(r.work, hookPerson, "push", "fork", "topic")
	if err == nil {
		t.Fatalf("a person's unsigned commit was pushed to the fork\n%s", out)
	}
	if !strings.Contains(out, "unsigned on the way to the fork") || strings.Contains(out, "merged after the fork was made") {
		t.Fatalf("the refusal names the wrong commits:\n%s", out)
	}
}

// Two things the hook's comment and CONTRIBUTING.md promise that the tests
// above pass with or without (shown by taking each out of the hook, 2026-12-28).
// One fixture for both, because every fixture is seconds added to make check.
//
// A merge commit a person makes is that person's commit and is checked, which
// the dco job does not do: a merge of main without a sign-off is refused by
// name, and one made with git merge --signoff goes through.
//
// A clone with no remote-tracking refs, pushing by URL, has nothing to tell
// it what the remote holds except the ref's own tip there, which git hands
// the hook. Without that the whole history is checked, and the web merge on
// main refuses a push that adds one signed commit.
func TestHookChecksAPersonsMergeAndAPushByURL(t *testing.T) {
	r := newHookRepos(t)
	r.must(r.work, hookPerson, "checkout", "-q", "-b", "topic")
	r.commit(r.work, hookPerson, "the branch's own work", "Signed-off-by: "+hookPerson)
	if out, err := r.git(r.work, hookPerson, "push", "-u", "origin", "topic"); err != nil {
		t.Fatalf("a new branch with a signed commit was refused: %v\n%s", err, out)
	}
	r.mergedOnTheWeb("merged on the web")

	r.must(r.work, hookPerson, "merge", "-q", "--no-ff", "-m", "an unsigned merge of main", "origin/main")
	out, err := r.git(r.work, hookPerson, "push", "origin", "topic")
	if err == nil || r.pushed("topic") {
		t.Fatalf("a person's unsigned merge commit was pushed\n%s", out)
	}
	if !strings.Contains(out, "an unsigned merge of main") || strings.Contains(out, "merged on the web") {
		t.Fatalf("the refusal names the wrong commits:\n%s", out)
	}
	r.must(r.work, hookPerson, "reset", "-q", "--hard", "HEAD~1")
	r.must(r.work, hookPerson, "merge", "-q", "--no-ff", "--signoff", "-m", "a signed merge of main", "origin/main")
	if out, err = r.git(r.work, hookPerson, "push", "origin", "topic"); err != nil || !r.pushed("topic") {
		t.Fatalf("a person's signed merge commit was refused: %v\n%s", err, out)
	}

	// The second clone: topic fetched by URL into FETCH_HEAD, so there is
	// not one ref under refs/remotes, and topic now has the web merge in
	// its history.
	byurl := filepath.Join(filepath.Dir(r.remote), "byurl")
	r.must(filepath.Dir(r.remote), hookPerson, "init", "-q", "-b", "scratch", byurl)
	r.must(byurl, hookPerson, "config", "core.hooksPath", r.must(r.work, hookPerson, "config", "core.hooksPath"))
	r.must(byurl, hookPerson, "fetch", "-q", r.remote, "topic")
	r.must(byurl, hookPerson, "checkout", "-q", "-b", "topic", "FETCH_HEAD")
	if refs := r.must(byurl, hookPerson, "for-each-ref", "refs/remotes"); refs != "" {
		t.Fatalf("the clone was meant to have no remote-tracking refs:\n%s", refs)
	}
	r.commit(byurl, hookPerson, "signed, pushed by URL", "Signed-off-by: "+hookPerson)
	if out, err = r.git(byurl, hookPerson, "push", r.remote, "topic"); err != nil {
		t.Fatalf("a signed commit pushed by URL was refused over history the remote's topic already has: %v\n%s", err, out)
	}
	if r.must(r.remote, hookPerson, "rev-parse", "topic") != r.must(byurl, hookPerson, "rev-parse", "HEAD") {
		t.Fatalf("the push was let through but the remote's topic is not at HEAD\n%s", out)
	}

	// What that push adds is still checked, and only that.
	r.commit(byurl, hookPerson, "unsigned, pushed by URL", "")
	out, err = r.git(byurl, hookPerson, "push", r.remote, "topic")
	if err == nil {
		t.Fatalf("a person's unsigned commit was pushed by URL\n%s", out)
	}
	if !strings.Contains(out, "unsigned, pushed by URL") || strings.Contains(out, "merged on the web") {
		t.Fatalf("the refusal names the wrong commits:\n%s", out)
	}
}
