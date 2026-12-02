package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/peerns"
	"github.com/ar4mirez/lucy/internal/tower"
)

// fakeProver answers proof.request.
type fakeProver struct {
	cleared bool
	asked   []string
}

func (p *fakeProver) RequestProof(_ context.Context, _, _ string, _ int64, commit string) (PushDecision, error) {
	p.asked = append(p.asked, commit)
	if !p.cleared {
		return PushDecision{Reason: "proof gates did not pass", Failed: []string{"checks-passed: no pass"}}, nil
	}
	return PushDecision{Cleared: true, Commit: commit}, nil
}

// A validation run (D15) runs no program: in its slot, at the pull request's head, lucy check and the
// review run with no fix round, then the daemon is asked to prove the head; nothing is pushed.
func TestValidationRunProvesItsHead(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	run := func(t *testing.T, checks *fakeChecks, rv *fakeReviewer, prover *fakeProver, at func(head string) string, c *ContainerPlacement) (Result, []string, string) {
		t.Helper()
		pf := newProc(t)
		pf.ex.Command = nil // a validation run needs no program
		pf.ex.Container = c
		wt, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		gitIn(t, wt, "init", "--quiet")
		if err := os.WriteFile(filepath.Join(wt, "go.sum"), []byte("bumped\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		gitIn(t, wt, "add", "-A")
		gitIn(t, wt, "commit", "--quiet", "-m", "bump a dependency")
		head := gitIn(t, wt, "rev-parse", "HEAD")
		pusher := &fakePusher{cleared: true, branch: "lucy/f1-2"}
		pf.ex.Checks, pf.ex.Reviewer, pf.ex.Prover, pf.ex.Pusher = checks, rv, prover, pusher
		l := procLease("validate")
		l.Delivery, l.Head, l.PullRequest, l.Worktree = tower.DeliveryValidate, at(head), 7, wt
		x, err := pf.ex.Start(context.Background(), l)
		if err != nil {
			t.Fatal(err)
		}
		lines, res := drain(t, x)
		if len(pusher.asked) != 0 {
			t.Fatalf("a validation run asked the push gate: %v", pusher.asked)
		}
		if left := scratchLeft(t, pf.root); len(left) != 0 {
			t.Fatalf("scratch left: %v", left)
		}
		return res, lines, head
	}
	same := func(head string) string { return head }
	counter := func(t *testing.T) string { return filepath.Join(t.TempDir(), "runs") }

	t.Run("proven", func(t *testing.T) {
		prover := &fakeProver{cleared: true}
		res, lines, head := run(t, &fakeChecks{counter: counter(t), passAfter: 1}, &fakeReviewer{answers: []Review{clean}}, prover, same, nil)
		if res != (Result{Outcome: OutcomeDone, Commit: head}) || len(prover.asked) != 1 || prover.asked[0] != head {
			t.Fatalf("result %+v, proofs asked %v; events %q", res, prover.asked, lines)
		}
	})
	t.Run("checks fail, with no fix round", func(t *testing.T) {
		prover := &fakeProver{cleared: true}
		c := counter(t)
		res, _, _ := run(t, &fakeChecks{counter: c}, &fakeReviewer{answers: []Review{clean}}, prover, same, nil)
		if n, _ := os.ReadFile(c); res.Outcome != OutcomeFailed || !strings.Contains(res.Reason, "lucy check did not pass") ||
			strings.TrimSpace(string(n)) != "1" || len(prover.asked) != 0 {
			t.Fatalf("result %+v, check runs %q, proofs asked %v", res, n, prover.asked)
		}
	})
	t.Run("a blocking finding", func(t *testing.T) {
		prover := &fakeProver{cleared: true}
		rv := &fakeReviewer{answers: []Review{blocked}}
		res, _, _ := run(t, &fakeChecks{counter: counter(t), passAfter: 1}, rv, prover, same, nil)
		if res.Outcome != OutcomeFailed || !strings.Contains(res.Reason, "review did not pass") || rv.asked != 1 || len(prover.asked) != 0 {
			t.Fatalf("result %+v, reviews %d, proofs asked %v", res, rv.asked, prover.asked)
		}
	})
	t.Run("the proof is refused", func(t *testing.T) {
		res, _, _ := run(t, &fakeChecks{counter: counter(t), passAfter: 1}, &fakeReviewer{answers: []Review{clean}}, &fakeProver{}, same, nil)
		if res.Outcome != OutcomeFailed || !strings.Contains(res.Reason, "the proof was not cleared") {
			t.Fatalf("result %+v", res)
		}
	})
	t.Run("the slot is at another commit", func(t *testing.T) {
		prover := &fakeProver{cleared: true}
		res, _, _ := run(t, &fakeChecks{counter: counter(t), passAfter: 1}, &fakeReviewer{answers: []Review{clean}}, prover,
			func(string) string { return strings.Repeat("a", 40) }, nil)
		if res.Outcome != OutcomeFailed || !strings.Contains(res.Reason, "not at the head") || len(prover.asked) != 0 {
			t.Fatalf("result %+v", res)
		}
	})
}

// The broker carries a validation run's head and pull request, records its proof only for its own
// head under its lease, and takes it done only with that proven head and no push; the Tower sees it
// done with the head, or failed without a proof (D15).
func TestValidationRunsAreDoneOnlyProven(t *testing.T) {
	ctx := context.Background()
	f := open(t)
	head := strings.Repeat("b", 40)
	for _, bad := range []Task{
		{Run: "v#1", Org: "acme", Project: "web", Flight: "v", Generation: 1, Goal: "g", Delivery: tower.DeliveryValidate},
		{Run: "v#1", Org: "acme", Project: "web", Flight: "v", Generation: 1, Goal: "g", Delivery: tower.DeliveryValidate, Head: "abc", PullRequest: 7},
		{Run: "v#1", Org: "acme", Project: "web", Flight: "v", Generation: 1, Goal: "g", Head: head, PullRequest: 7},
	} {
		if err := f.b.Submit(ctx, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v, want ErrInvalid", bad, err)
		}
	}
	for _, task := range []Task{
		{Run: "v#1", Org: "acme", Project: "web", Flight: "v", Generation: 1, Goal: "g", Delivery: tower.DeliveryValidate, Head: head, PullRequest: 7},
		{Run: "w#1", Org: "acme", Project: "web", Flight: "w", Generation: 1, Goal: "g", Delivery: tower.DeliveryValidate, Head: head, PullRequest: 8},
	} {
		if err := f.b.Submit(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	v, w := f.lease("r1", 0), f.lease("r2", 0)
	if !v.Validation() || v.Head != head || v.PullRequest != 7 {
		t.Fatalf("the lease: %+v", v.Task)
	}
	if err := f.b.Finish(ctx, v.Runner, v.Run, v.Fence, Result{Outcome: OutcomeDone, Commit: head}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("done before its head was proven: %v", err)
	}
	if err := f.b.ClearProof(ctx, v.Runner, v.Run, v.Fence, strings.Repeat("c", 40), 9); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a proof of another commit: %v", err)
	}
	if err := f.b.ClearProof(ctx, v.Runner, v.Run, v.Fence, head, 9); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []Result{{Outcome: OutcomeDone, Commit: head, Branch: "lucy/v-1"}, {Outcome: OutcomeDone}} {
		if err := f.b.Finish(ctx, v.Runner, v.Run, v.Fence, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v, want ErrInvalid", bad, err)
		}
	}
	if err := f.b.Finish(ctx, v.Runner, v.Run, v.Fence, Result{Outcome: OutcomeDone, Commit: head}); err != nil {
		t.Fatal(err)
	}
	rt := Runtime{Broker: f.b}
	if rep, err := rt.Poll(ctx, v.Run); err != nil || rep.State != tower.PilotDone || rep.Commit != head || rep.Branch != "" {
		t.Fatalf("the proven run as the Tower sees it: %+v, %v", rep, err)
	}
	if ri := f.run("v#1"); ri.Pushed || ri.Proven != head {
		t.Fatalf("the run: %+v; want it proven, not pushed", ri)
	}
	if err := f.b.Finish(ctx, w.Runner, w.Run, w.Fence, Result{Outcome: OutcomeFailed, Reason: "lucy check failed"}); err != nil {
		t.Fatal(err)
	}
	if rep, err := rt.Poll(ctx, w.Run); err != nil || rep.State != tower.PilotFailed {
		t.Fatalf("the failed run: %+v, %v", rep, err)
	}
}

// A runner that places real work in containers runs a validation run's checks only there: one
// whose placement cannot start anything in a container is refused, and no stage runs on the host.
func TestAValidationRunWithAnIncompletePlacementIsRefused(t *testing.T) {
	pf := newProc(t)
	pf.ex.Command = nil
	pf.ex.Container = &ContainerPlacement{}
	counter := filepath.Join(t.TempDir(), "runs")
	pf.ex.Checks, pf.ex.Prover = &fakeChecks{counter: counter, passAfter: 1}, &fakeProver{cleared: true}
	l := procLease("validate")
	l.Delivery, l.Head, l.PullRequest, l.Worktree = tower.DeliveryValidate, strings.Repeat("a", 40), 7, t.TempDir()
	want := errNoContainerChecks
	if !peerns.Supported {
		want = ErrContainerUnsupported // where container placement is refused outright
	}
	if _, err := pf.ex.Start(context.Background(), l); !errors.Is(err, want) {
		t.Fatalf("a validation run with an incomplete placement: %v, want %v", err, want)
	}
	if runs(t, counter) != 0 {
		t.Fatal("a check stage ran on the host")
	}
	if left := scratchLeft(t, pf.root); len(left) != 0 {
		t.Fatalf("scratch left: %v", left)
	}
}
