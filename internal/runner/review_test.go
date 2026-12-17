package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/converge"
	"github.com/ar4mirez/lucy/internal/harness/claudecode"
)

// The oracle is LUCY-VAL-003: once the checks pass, the daemon reviews the run's commit; blockers go
// back to the same warm session within the same fix rounds, and after them the run ends for the
// owner (review_failed); a review that could not run ends it for the owner as review_unavailable; a passing review goes on to the push
// gate. A Runway with no reviewer goes on to the push gate, which holds it.

type fakeReviewer struct {
	answers []Review // one per request, the last repeated
	err     error
	asked   int
	running bool // the first status poll says running
	lost    int  // status polls that answer none, as after a daemon restart lost the review
}

func (f *fakeReviewer) RequestReview(context.Context, string, string, int64, string) (Review, error) {
	f.asked++
	if f.err != nil {
		return Review{}, f.err
	}
	if f.running {
		return Review{State: "running"}, nil
	}
	return f.answer(), nil
}

func (f *fakeReviewer) ReviewStatus(context.Context, string, string, int64, string) (Review, error) {
	if f.lost > 0 {
		f.lost--
		return Review{State: "none"}, nil
	}
	return f.answer(), nil
}

func (f *fakeReviewer) answer() Review {
	return f.answers[min(f.asked, len(f.answers))-1]
}

var (
	blocked = Review{State: "done", Blockers: 1, Findings: []ReviewFinding{{Severity: "blocker", File: "a.go", Line: 3, Title: "nil deref", Detail: "check err"}}}
	clean   = Review{State: "done", Passed: true}
)

func runWithReview(t *testing.T, transcript string, rv Reviewer, p *fakePusher) (Result, []string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	remote := filepath.Join(t.TempDir(), "remote.git")
	gitIn(t, filepath.Dir(remote), "init", "--quiet", "--bare", remote)
	pf := newProc(t)
	pf.ex.Harness = claudecode.Adapter{}
	pf.ex.Checks = &fakeChecks{counter: filepath.Join(t.TempDir(), "runs"), passAfter: 1}
	pf.ex.Pusher, pf.ex.Reviewer = p, rv
	servePushFixture(t, pf.ex, p, remote)
	pf.ex.CheckBackoff = converge.Options{MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond}
	pf.ex.prepare = func(dir string) error {
		gitIn(t, dir, "init", "--quiet")
		if err := os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("ok\n"), 0o600); err != nil {
			return err
		}
		gitIn(t, dir, "add", "-A")
		gitIn(t, dir, "commit", "--quiet", "-m", "the work")
		gitIn(t, dir, "remote", "add", "origin", remote)
		return nil
	}
	harnessLogin(t, pf.root)
	tp, err := filepath.Abs(filepath.Join("testdata", transcript+".jsonl"))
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
	return res, lines
}

func TestReviewBlockersGoBackToTheSession(t *testing.T) {
	p := &fakePusher{cleared: true, branch: "lucy/f1-2-x"}
	rv := &fakeReviewer{answers: []Review{blocked, clean}, running: true}
	res, lines := runWithReview(t, "fix-once", rv, p)
	joined := strings.Join(lines, "|")
	if res.Outcome != OutcomeDone || res.Commit == "" || rv.asked != 2 || len(p.asked) != 1 {
		t.Fatalf("result %+v, reviews %d, pushes %d; events %q", res, rv.asked, len(p.asked), lines)
	}
	if !strings.Contains(joined, "review blocker: a.go:3: nil deref: check err") || !strings.Contains(joined, "the review found 1 blockers; fix round 1 of 2") {
		t.Fatalf("events %q", lines)
	}
}

func TestReviewBlockersAfterTheFixRoundsGoToTheOwner(t *testing.T) {
	p := &fakePusher{cleared: true, branch: "lucy/f1-2-x"}
	res, lines := runWithReview(t, "fix-twice", &fakeReviewer{answers: []Review{blocked}}, p)
	if res.Outcome != OutcomeNeedsOwner || res.Need != NeedReview || !strings.Contains(res.Reason, "still finds 1 blockers after 2 fix rounds") || len(p.asked) != 0 {
		t.Fatalf("result %+v; events %q", res, lines)
	}
}

func TestAReviewThatCouldNotRunGoesToTheOwner(t *testing.T) {
	p := &fakePusher{cleared: true, branch: "lucy/f1-2-x"}
	failed := Review{State: "done", Error: "the org's daily model token budget of 10 is spent"}
	res, lines := runWithReview(t, "fix-once", &fakeReviewer{answers: []Review{failed}}, p)
	if res.Outcome != OutcomeNeedsOwner || res.Need != NeedReviewUnavailable || !strings.Contains(res.Reason, "budget") || len(p.asked) != 0 {
		t.Fatalf("result %+v; events %q", res, lines)
	}
}

func TestNoReviewerGoesToThePushGate(t *testing.T) {
	p := &fakePusher{}
	rv := &fakeReviewer{err: ErrNoReviewer}
	res, lines := runWithReview(t, "fix-once", rv, p)
	if res.Outcome != OutcomeNeedsOwner || res.Need != NeedPush || len(p.asked) != 1 || !strings.Contains(strings.Join(lines, "|"), "no lucy-review binding") {
		t.Fatalf("result %+v; events %q", res, lines)
	}
	if rv.asked != 1 || strings.Contains(strings.Join(lines, "|"), "try 1 of") {
		t.Fatalf("a Runway without a reviewer was asked %d times; events %q", rv.asked, lines)
	}
}

func TestARefusedReviewIsNotAskedAgain(t *testing.T) {
	p := &fakePusher{cleared: true, branch: "lucy/f1-2-x"}
	rv := &fakeReviewer{err: errors.Join(ErrReviewRefused, errors.New("the commit is not the run's worktree HEAD"))}
	res, lines := runWithReview(t, "fix-once", rv, p)
	if res.Outcome != OutcomeNeedsOwner || res.Need != NeedReviewUnavailable || rv.asked != 1 || len(p.asked) != 0 {
		t.Fatalf("result %+v, asked %d; events %q", res, rv.asked, lines)
	}
}

func TestAReviewTheDaemonLostIsAskedForAgain(t *testing.T) {
	p := &fakePusher{cleared: true, branch: "lucy/f1-2-x"}
	rv := &fakeReviewer{answers: []Review{clean}, running: true, lost: 1}
	res, lines := runWithReview(t, "fix-once", rv, p)
	if res.Outcome != OutcomeDone || rv.asked != 2 || len(p.asked) != 1 {
		t.Fatalf("result %+v, asked %d, pushes %d; events %q", res, rv.asked, len(p.asked), lines)
	}
}
