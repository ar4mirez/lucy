package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/harness/claudecode"
)

// The oracle is LUCY-VAL-005: when a Pilot's turn ends well and its checks pass, the runner asks the
// push gate to clear the work tree's HEAD and pushes only what it cleared, to the run's own branch,
// never with force; otherwise nothing is pushed and the run ends for the owner (push_held).

type fakePusher struct {
	push    *api.PushTransport
	cleared bool
	branch  string
	reason  string     // when set and not cleared: no gate failed, and this is why
	first   [][]string // the failed gates of the first requests, one per request, before the rest
	asked   []string
}

func (p *fakePusher) RequestPush(_ context.Context, _, _ string, _ int64, commit string) (PushDecision, error) {
	p.asked = append(p.asked, commit)
	if len(p.first) > 0 {
		failed := p.first[0]
		p.first = p.first[1:]
		return PushDecision{Failed: failed}, nil
	}
	if !p.cleared && p.reason != "" {
		return PushDecision{Reason: p.reason}, nil
	}
	if !p.cleared {
		return PushDecision{Failed: []string{"checks-passed: no pass a runner recorded on this tree for: test"}}, nil
	}
	return PushDecision{Cleared: true, Branch: p.branch, Commit: commit, Push: p.push}, nil
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@localhost", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@localhost"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func runWithPush(t *testing.T, p *fakePusher, remoteHas string) (Result, []string, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	remote := filepath.Join(t.TempDir(), "remote.git")
	gitIn(t, filepath.Dir(remote), "init", "--quiet", "--bare", remote)
	pf := newProc(t)
	pf.ex.Harness = claudecode.Adapter{}
	pf.ex.Checks = &fakeChecks{counter: filepath.Join(t.TempDir(), "runs"), passAfter: 1}
	pf.ex.Pusher = p
	servePushFixture(t, pf.ex, p, remote)
	var head string
	pf.ex.prepare = func(dir string) error {
		gitIn(t, dir, "init", "--quiet")
		if err := os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("ok\n"), 0o600); err != nil {
			return err
		}
		gitIn(t, dir, "add", "-A")
		gitIn(t, dir, "commit", "--quiet", "-m", "the work")
		head = gitIn(t, dir, "rev-parse", "HEAD")
		gitIn(t, dir, "remote", "add", "origin", remote)
		if remoteHas != "" { // the branch already moved on, elsewhere: a push would not be a fast-forward
			gitIn(t, dir, "commit", "--quiet", "--allow-empty", "-m", "elsewhere")
			gitIn(t, dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+remoteHas)
			p.push.OldSHA = gitIn(t, dir, "rev-parse", "HEAD")
			gitIn(t, dir, "reset", "--quiet", "--hard", head)
			gitIn(t, dir, "commit", "--quiet", "--allow-empty", "-m", "diverged")
			head = gitIn(t, dir, "rev-parse", "HEAD")
		}
		return nil
	}
	harnessLogin(t, pf.root)
	tp, err := filepath.Abs(filepath.Join("testdata", "fix-once.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	l := procLease("harness - " + tp)
	l.Worktree = t.TempDir() // the run's leased checkout
	x, err := pf.ex.Start(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	lines, res := drain(t, x)
	return res, lines, head + " " + remote
}

func TestAClearedCommitIsPushedToTheRunsBranch(t *testing.T) {
	p := &fakePusher{cleared: true, branch: "lucy/f1-2-x"}
	res, lines, info := runWithPush(t, p, "")
	head, remote, _ := strings.Cut(info, " ")
	if res.Outcome != OutcomeDone || res.Commit != head || res.Branch != "lucy/f1-2-x" || res.PR != 0 || len(p.asked) != 1 || p.asked[0] != head {
		t.Fatalf("result %+v, asked %v; events %q", res, p.asked, lines)
	}
	if got := gitIn(t, remote, "rev-parse", "refs/heads/lucy/f1-2-x"); got != head {
		t.Fatalf("the remote's branch is at %q, want %q", got, head)
	}
}

func TestAPushTheGateDidNotClearIsHeld(t *testing.T) {
	p := &fakePusher{}
	res, lines, info := runWithPush(t, p, "")
	_, remote, _ := strings.Cut(info, " ")
	if res.Outcome != OutcomeNeedsOwner || res.Need != NeedPush || !strings.Contains(res.Reason, "checks-passed") || res.Commit != "" {
		t.Fatalf("result %+v; events %q", res, lines)
	}
	if !strings.Contains(strings.Join(lines, "|"), "push gate checks-passed: no pass a runner recorded") {
		t.Fatalf("events %q", lines)
	}
	if out, _ := exec.Command("git", "-C", remote, "for-each-ref").Output(); len(out) != 0 {
		t.Fatalf("the remote got %s", out)
	}
}

func TestAPushHeldWithNoFailedGateKeepsTheGatesReason(t *testing.T) {
	why := "the proof could not be signed, so nothing is cleared: the org's proof key k1 is revoked"
	p := &fakePusher{reason: why}
	res, lines, info := runWithPush(t, p, "")
	_, remote, _ := strings.Cut(info, " ")
	if res.Outcome != OutcomeNeedsOwner || res.Need != NeedPush || !strings.Contains(res.Reason, why) || res.Commit != "" {
		t.Fatalf("result %+v; events %q", res, lines)
	}
	if out, _ := exec.Command("git", "-C", remote, "for-each-ref").Output(); len(out) != 0 {
		t.Fatalf("the remote got %s", out)
	}
}

func TestANonFastForwardPushIsRefusedAndHeld(t *testing.T) {
	p := &fakePusher{cleared: true, branch: "lucy/f1-2-x"}
	res, lines, _ := runWithPush(t, p, "lucy/f1-2-x")
	if res.Outcome != OutcomeNeedsOwner || res.Need != NeedPush || !strings.Contains(res.Reason, "the push was refused") {
		t.Fatalf("result %+v; events %q", res, lines)
	}
}

// The public-text lint's findings on the run's own commit messages go back to the same session
// within the fix rounds, as check failures do; a finding in the pull request's own text, which the
// Pilot cannot change, holds the run for the owner (LUCY-VAL-011).
func TestPublicTextFindingsOnCommitsAreAFixRound(t *testing.T) {
	p := &fakePusher{cleared: true, branch: "lucy/f1-2-x", first: [][]string{{"public-text: commit 1a2b3c4 line 1: a local path (local-path)"}}}
	res, lines := runWithReview(t, "fix-once", nil, p)
	joined := strings.Join(lines, "|")
	if res.Outcome != OutcomeDone || len(p.asked) != 2 || !strings.Contains(joined, "fail the public-text lint; fix round 1 of 2") {
		t.Fatalf("result %+v, pushes %d; events %q", res, len(p.asked), lines)
	}
}

func TestPublicTextFindingsOnThePullRequestHold(t *testing.T) {
	p := &fakePusher{cleared: true, branch: "lucy/f1-2-x", first: [][]string{{"public-text: pull request title line 1: another org's name (other-org)"}}}
	res, lines := runWithReview(t, "fix-once", nil, p)
	if res.Outcome != OutcomeNeedsOwner || res.Need != NeedPush || len(p.asked) != 1 {
		t.Fatalf("result %+v, pushes %d; events %q", res, len(p.asked), lines)
	}
}

func TestPublicTextFindingsAfterTheFixRoundsHold(t *testing.T) {
	finding := []string{"public-text: commit 1a2b3c4 line 1: an internal note (internal-note)"}
	p := &fakePusher{cleared: true, branch: "lucy/f1-2-x", first: [][]string{finding, finding, finding}}
	res, lines := runWithReview(t, "fix-twice", nil, p)
	if res.Outcome != OutcomeNeedsOwner || res.Need != NeedPush || !strings.Contains(res.Reason, "still fail the public-text lint after 2 fix rounds") || len(p.asked) != 3 {
		t.Fatalf("result %+v, pushes %d; events %q", res, len(p.asked), lines)
	}
}

// A capped reason whose tail counts the rest in commit messages is still a fix round; a tail
// that may hide pull request findings is not.
func TestCappedPublicTextFindings(t *testing.T) {
	p := &fakePusher{cleared: true, branch: "lucy/f1-2-x", first: [][]string{{"public-text: commit 1a2b3c4 line 2: a local path (local-path); and 56 more in commit messages"}}}
	res, lines := runWithReview(t, "fix-once", nil, p)
	if res.Outcome != OutcomeDone || len(p.asked) != 2 {
		t.Fatalf("result %+v, pushes %d; events %q", res, len(p.asked), lines)
	}
	p = &fakePusher{cleared: true, branch: "lucy/f1-2-x", first: [][]string{{"public-text: pull request body line 2: a local path (local-path); and 3 more"}}}
	res, lines = runWithReview(t, "fix-once", nil, p)
	if res.Outcome != OutcomeNeedsOwner || len(p.asked) != 1 {
		t.Fatalf("result %+v, pushes %d; events %q", res, len(p.asked), lines)
	}
}
