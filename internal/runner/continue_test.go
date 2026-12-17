package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/converge"
	"github.com/ar4mirez/lucy/internal/harness/claudecode"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// The oracle is issue 235: a retry or a replacement run of a flight continues the last run's work,
// and a run that follows a review that could not run starts no Pilot, only lucy check, the review
// and the push gate on the work that passed.

const resumeBranch = "lucy/f1-2-x"

// reviewOnlyRun runs a review-only run in a checkout that holds one commit, marked as the commit the
// earlier run's branch ended at; resume says whether the pool marked it.
func reviewOnlyRun(t *testing.T, checks *fakeChecks, rv *fakeReviewer, p *fakePusher, resume bool) (Result, []string, string, error) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	remote := filepath.Join(t.TempDir(), "remote.git")
	gitIn(t, filepath.Dir(remote), "init", "--quiet", "--bare", remote)
	pf := newProc(t)
	pf.ex.Command = nil // a review-only run starts no program
	pf.ex.Checks, pf.ex.Pusher, pf.ex.Reviewer = checks, p, rv
	servePushFixture(t, pf.ex, p, remote)
	pf.ex.CheckBackoff = converge.Options{MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond}
	var head string
	pf.ex.prepare = func(dir string) error {
		gitIn(t, dir, "init", "--quiet")
		if err := os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("ok\n"), 0o600); err != nil {
			return err
		}
		gitIn(t, dir, "add", "-A")
		gitIn(t, dir, "commit", "--quiet", "-m", "the work")
		gitIn(t, dir, "remote", "add", "origin", remote)
		head = gitIn(t, dir, "rev-parse", "HEAD")
		if resume {
			gitIn(t, dir, "update-ref", worktree.ResumeRef(resumeBranch), head)
		}
		return nil
	}
	l := procLease("fix the build")
	l.Worktree, l.Branch, l.Continues = t.TempDir(), resumeBranch, NeedReviewUnavailable
	x, err := pf.ex.Start(context.Background(), l)
	if err != nil {
		return Result{}, nil, head, err
	}
	lines, res := drain(t, x)
	if left := scratchLeft(t, pf.root); len(left) != 0 {
		t.Fatalf("scratch left: %v", left)
	}
	return res, lines, head, nil
}

func TestAReviewOnlyRunPushesTheWorkItReviews(t *testing.T) {
	p := &fakePusher{cleared: true, branch: resumeBranch}
	rv := &fakeReviewer{answers: []Review{clean}}
	counter := filepath.Join(t.TempDir(), "runs")
	res, lines, head, err := reviewOnlyRun(t, &fakeChecks{counter: counter, passAfter: 1}, rv, p, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeDone || res.Commit != head || res.Branch != resumeBranch || rv.asked != 1 || !slices.Equal(p.asked, []string{head}) {
		t.Fatalf("result %+v, reviews %d, pushes %v, head %s; events %q", res, rv.asked, p.asked, head, lines)
	}
	if joined := strings.Join(lines, "|"); !strings.Contains(joined, "no Pilot starts") || strings.Contains(joined, "session started") {
		t.Fatalf("events %q", lines)
	}
}

func TestAReviewOnlyRunWhoseReviewCannotRunAgainKeepsTheWork(t *testing.T) {
	p := &fakePusher{cleared: true, branch: resumeBranch}
	rv := &fakeReviewer{answers: []Review{{State: "done", Error: "the org's daily model token budget of 10 is spent"}}}
	res, lines, _, err := reviewOnlyRun(t, &fakeChecks{counter: filepath.Join(t.TempDir(), "runs"), passAfter: 1}, rv, p, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeNeedsOwner || res.Need != NeedReviewUnavailable || !strings.Contains(res.Reason, "budget") || len(p.asked) != 0 {
		t.Fatalf("result %+v; events %q", res, lines)
	}
}

// With no session to fix anything in, blockers, a failing stage and a held push end the run at once.
func TestAReviewOnlyRunHasNoFixRound(t *testing.T) {
	t.Run("blockers", func(t *testing.T) {
		p := &fakePusher{cleared: true, branch: resumeBranch}
		rv := &fakeReviewer{answers: []Review{blocked}}
		res, lines, _, err := reviewOnlyRun(t, &fakeChecks{counter: filepath.Join(t.TempDir(), "runs"), passAfter: 1}, rv, p, true)
		if err != nil {
			t.Fatal(err)
		}
		if res.Outcome != OutcomeNeedsOwner || res.Need != NeedReview || rv.asked != 1 || len(p.asked) != 0 {
			t.Fatalf("result %+v, reviews %d; events %q", res, rv.asked, lines)
		}
	})
	t.Run("checks fail", func(t *testing.T) {
		p := &fakePusher{cleared: true, branch: resumeBranch}
		rv := &fakeReviewer{answers: []Review{clean}}
		counter := filepath.Join(t.TempDir(), "runs")
		res, lines, _, err := reviewOnlyRun(t, &fakeChecks{counter: counter}, rv, p, true)
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := os.ReadFile(counter); res.Outcome != OutcomeNeedsOwner || res.Need != NeedChecks || rv.asked != 0 || len(p.asked) != 0 || strings.TrimSpace(string(n)) != "1" {
			t.Fatalf("result %+v, reviews %d, check runs %q; events %q", res, rv.asked, n, lines)
		}
	})
	t.Run("the push gate holds it", func(t *testing.T) {
		p := &fakePusher{}
		rv := &fakeReviewer{answers: []Review{clean}}
		res, lines, _, err := reviewOnlyRun(t, &fakeChecks{counter: filepath.Join(t.TempDir(), "runs"), passAfter: 1}, rv, p, true)
		if err != nil {
			t.Fatal(err)
		}
		if res.Outcome != OutcomeNeedsOwner || res.Need != NeedPush || len(p.asked) != 1 {
			t.Fatalf("result %+v; events %q", res, lines)
		}
	})
}

// A checkout that does not hold the work that was reviewed is not reviewed as if it did.
func TestAReviewOnlyRunNeedsTheWorkItFollows(t *testing.T) {
	p := &fakePusher{cleared: true, branch: resumeBranch}
	rv := &fakeReviewer{answers: []Review{clean}}
	_, _, _, err := reviewOnlyRun(t, &fakeChecks{counter: filepath.Join(t.TempDir(), "runs"), passAfter: 1}, rv, p, false)
	if err == nil || !strings.Contains(err.Error(), "does not hold the work") || rv.asked != 0 || len(p.asked) != 0 {
		t.Fatalf("err %v, reviews %d, pushes %v", err, rv.asked, p.asked)
	}
}

// A Pilot that continues earlier work is told so, how the earlier run ended, and what the owner said;
// the owner's words are the owner's, and lucy's notes are lucy's.
func TestAPilotIsToldWhatItContinues(t *testing.T) {
	l := Lease{Task: Task{Run: "f1#2", Goal: "fix the login bug", Generation: 2}}
	if got := pilotGoal(l, ""); got != "fix the login bug" {
		t.Fatalf("a run with nothing to continue: %q", got)
	}
	l.Continues, l.Guidance = NeedChecks, "The owner answered: retry; leave TestTimingFlake alone"
	got := pilotGoal(l, strings.Repeat("a", 40))
	for _, want := range []string{"fix the login bug", "An earlier Pilot of this flight left its work", strings.Repeat("a", 40), "do not start the change again",
		"still failed lucy check", "The owner answered: retry; leave TestTimingFlake alone"} {
		if !strings.Contains(got, want) {
			t.Errorf("the goal lacks %q: %s", want, got)
		}
	}
	if got := pilotGoal(Lease{Task: Task{Goal: "g", Continues: ContinuesLost}}, ""); !strings.Contains(got, "was lost before it finished") || strings.Contains(got, "left its work") {
		t.Errorf("a replacement of a lost run with nothing left: %s", got)
	}
}

func TestEarlierRunsAreNewestFirst(t *testing.T) {
	if got := EarlierRuns("f1#4"); !slices.Equal(got, []string{"f1#3", "f1#2", "f1#1"}) {
		t.Errorf("EarlierRuns(f1#4) = %v", got)
	}
	for _, run := range []string{"f1#1", "f1", "f1#x", "#3", ""} {
		if got := EarlierRuns(run); len(got) != 0 {
			t.Errorf("EarlierRuns(%q) = %v", run, got)
		}
	}
	if got := EarlierRuns("f1#999"); len(got) != maxEarlierRuns || got[0] != "f1#998" {
		t.Errorf("a long flight keeps the newest %d runs: %d, first %q", maxEarlierRuns, len(got), got[0])
	}
}

// What a run continues is recorded with it and survives a daemon restart, and a run that follows a
// review that could not run is a review-only run, placed by a probe as a validation run is.
func TestARunRemembersWhatItContinues(t *testing.T) {
	ctx := context.Background()
	f := open(t)
	for _, bad := range []Task{
		{Run: "f1#1", Org: "acme", Project: "web", Flight: "f1", Generation: 1, Goal: "g", Continues: NeedChecks},
		{Run: "f1#2", Org: "acme", Project: "web", Flight: "f1", Generation: 2, Goal: "g", Continues: "nonsense"},
	} {
		if err := f.b.Submit(ctx, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v, want ErrInvalid", bad, err)
		}
	}
	if err := f.b.Submit(ctx, Task{Run: "f1#2", Org: "acme", Project: "web", Flight: "f1", Generation: 2, Goal: "g", Continues: NeedReviewUnavailable}); err != nil {
		t.Fatal(err)
	}
	f.reopen()
	ri := f.run("f1#2")
	if ri.Continues != NeedReviewUnavailable || !ri.ReviewOnly() || ri.Unplaced() {
		t.Fatalf("run %+v", ri)
	}
	if ri.Placement = PlacementContainer; !ri.Unplaced() {
		t.Fatalf("a review-only run in a container is not placed until its probe is: %+v", ri)
	}
	if ri.Probed = true; ri.Unplaced() {
		t.Fatalf("a probed review-only run is placed: %+v", ri)
	}
	if err := f.b.Submit(ctx, Task{Run: "g#2", Org: "acme", Project: "web", Flight: "g", Generation: 2, Goal: "g", Continues: NeedReview}); err != nil {
		t.Fatal(err)
	}
	if ri := f.run("g#2"); ri.Continues != NeedReview || ri.ReviewOnly() {
		t.Fatalf("a run after review blockers starts a Pilot: %+v", ri)
	}
}

// The owner's words reach the lease of the run they are for, and no other, and are never logged.
func TestAnOwnersWordsAreLeasedWithTheirRun(t *testing.T) {
	ctx := context.Background()
	f := open(t)
	f.b.Guide("f1#2", strings.Repeat("x", MaxGuidance+10))
	f.b.Guide("g#1", "")
	if err := f.b.Submit(ctx, Task{Run: "f1#2", Org: "acme", Project: "web", Flight: "f1", Generation: 2, Goal: "g"}); err != nil {
		t.Fatal(err)
	}
	if got := f.b.Guidance("f1#2"); got == "" || len(got) > MaxGuidance+16 {
		t.Fatalf("guidance of %d bytes", len(got))
	}
	if got := f.b.Guidance("g#1"); got != "" {
		t.Fatalf("guidance %q for a run with none", got)
	}
	f.reopen() // a daemon restart before the lease drops it, and nothing else
	if got := f.b.Guidance("f1#2"); got != "" {
		t.Fatalf("guidance survived a restart: %d bytes", len(got))
	}
}

// A Pilot run whose checkout holds an earlier run's work says so in its events, and a run that
// follows a lost one is no different from any other.
func TestAPilotRunSaysItContinuesEarlierWork(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	for _, resume := range []bool{true, false} {
		remote := filepath.Join(t.TempDir(), "remote.git")
		gitIn(t, filepath.Dir(remote), "init", "--quiet", "--bare", remote)
		p := &fakePusher{cleared: true, branch: resumeBranch}
		pf := newProc(t)
		pf.ex.Harness = claudecode.Adapter{}
		pf.ex.Checks = &fakeChecks{counter: filepath.Join(t.TempDir(), "runs"), passAfter: 1}
		pf.ex.Pusher, pf.ex.Reviewer = p, &fakeReviewer{answers: []Review{clean}}
		servePushFixture(t, pf.ex, p, remote)
		pf.ex.prepare = func(dir string) error {
			gitIn(t, dir, "init", "--quiet")
			if err := os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("ok\n"), 0o600); err != nil {
				return err
			}
			gitIn(t, dir, "add", "-A")
			gitIn(t, dir, "commit", "--quiet", "-m", "the work")
			gitIn(t, dir, "remote", "add", "origin", remote)
			if resume {
				gitIn(t, dir, "update-ref", worktree.ResumeRef(resumeBranch), "HEAD")
			}
			return nil
		}
		harnessLogin(t, pf.root)
		tp, err := filepath.Abs(filepath.Join("testdata", "fix-once.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		l := procLease("harness - " + tp)
		l.Worktree, l.Branch, l.Guidance = t.TempDir(), resumeBranch, "The owner answered: retry"
		x, err := pf.ex.Start(context.Background(), l)
		if err != nil {
			t.Fatal(err)
		}
		lines, _ := drain(t, x)
		if got := strings.Contains(strings.Join(lines, "|"), "continues an earlier run's work"); got != resume {
			t.Errorf("resume %v: events %q", resume, lines)
		}
	}
}
