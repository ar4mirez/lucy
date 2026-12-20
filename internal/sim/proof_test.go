package sim

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/tower"
)

// The oracle is LUCY-VAL-007: a pull request whose head has no verified lucy proof never merges
// through lucy, under the green posture and with the owner's approval alike; it holds, with the
// reason in lucy's words.
func TestAnUnprovenHeadNeverMerges(t *testing.T) {
	w := newWorld(t, 78)
	w.Proofs.FailAll(policy.GateProofVerified, "no lucy proof of the head commit")
	dispatch(t, w, spec("f1", policy.PostureGreen))
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateHolding, "")
	// No approval clears the hold, so none is taken (issue 284).
	if err := w.Tower.Approve(context.Background(), "f1", policy.ByOwner); !errors.Is(err, tower.ErrProofOnly) {
		t.Fatalf("approve: %v, want the proof-only refusal", err)
	}
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateHolding, "")
	if len(w.Forge.Merges()) != 0 {
		t.Fatal("an unproven head merged")
	}
	ds, err := w.Decisions(context.Background())
	if err != nil || len(ds) == 0 {
		t.Fatalf("decisions %v %v", ds, err)
	}
	last := ds[len(ds)-1].Record
	if last.Outcome != policy.Holding || last.Rule != "merge.proof" || !strings.Contains(last.Reason, "no lucy proof of the head commit") {
		t.Fatalf("the last decision %+v", last)
	}
}

// flakyProofs is a Proofs whose merge gates cannot be evaluated for its first errs calls.
type flakyProofs struct {
	*Proofs // the World's, so the heads lucy pushed are proven
	mu      sync.Mutex
	errs    int
	calls   int
	err     string // the error's text; "the proof store is busy" when empty
}

func (p *flakyProofs) MergeGates(ctx context.Context, org, project, head string) ([]policy.Gate, error) {
	p.mu.Lock()
	p.calls++
	failing := p.errs > 0
	if failing {
		p.errs--
	}
	p.mu.Unlock()
	if failing {
		if p.err != "" {
			return nil, errors.New(p.err)
		}
		return nil, errors.New("the proof store is busy")
	}
	return p.Proofs.MergeGates(ctx, org, project, head)
}

func (p *flakyProofs) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func flakyWorld(t *testing.T, p *flakyProofs) *World {
	t.Helper()
	w, err := Open(context.Background(), t.TempDir(), 79, Options{Tower: tower.Config{Proofs: p, PollInterval: time.Minute}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() }) //nolint:errcheck // best effort in cleanup
	p.Proofs = w.Proofs
	return w
}

// The oracle is LUCY-VAL-007 with the owner's decision on unavailable gates: merge gates that could
// not be evaluated hold the merge, saying so, and the Tower checks them again on its own, without
// the owner; once they pass, a green flight merges.
func TestUnavailableMergeGatesAreCheckedAgain(t *testing.T) {
	p := &flakyProofs{errs: 1}
	w := flakyWorld(t, p)
	dispatch(t, w, spec("f1", policy.PostureGreen))
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateHolding, tower.GatesUnavailable+": the proof store is busy")
	if len(w.Forge.Merges()) != 0 {
		t.Fatal("a merge without its gates")
	}
	w.Clock.Advance(time.Minute)
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateTakeoff, "")
	if len(w.Forge.Merges()) != 1 {
		t.Fatalf("merges %v", w.Forge.Merges())
	}
}

// An error of several lines, as git prints them, still holds as unavailable gates and is checked
// again: it is kept on one line, so the facts stay valid.
func TestAMultiLineGateErrorHoldsAndIsCheckedAgain(t *testing.T) {
	p := &flakyProofs{errs: 1, err: "error: inflate: data stream error\n\tfatal: bad object\u200b"}
	w := flakyWorld(t, p)
	dispatch(t, w, spec("f1", policy.PostureGreen))
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateHolding, tower.GatesUnavailable+": error: inflate: data stream error fatal: bad object")
	ds, err := w.Decisions(context.Background())
	if err != nil || len(ds) == 0 {
		t.Fatalf("decisions %v %v", ds, err)
	}
	if last := ds[len(ds)-1].Record; last.Outcome != policy.Holding || last.Rule != "merge.proof" {
		t.Fatalf("the decision %+v", last)
	}
	w.Clock.Advance(time.Minute)
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateTakeoff, "")
}

// Each re-check of unavailable gates waits twice as long as the last, from recorded event times, so
// a restarted Tower keeps the schedule.
func TestUnavailableMergeGatesBackOffAcrossARestart(t *testing.T) {
	p := &flakyProofs{errs: 2}
	w := flakyWorld(t, p)
	ctx := context.Background()
	dispatch(t, w, spec("f1", policy.PostureGreen))
	run(t, w, RunOptions{})
	w.Clock.Advance(time.Minute)
	run(t, w, RunOptions{})
	if p.count() != 2 {
		t.Fatalf("gates checked %d times, want 2", p.count())
	}
	if err := w.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	w.Clock.Advance(time.Minute)
	run(t, w, RunOptions{})
	if p.count() != 2 {
		t.Fatalf("gates checked %d times before the doubled wait, want 2", p.count())
	}
	wantState(t, w, "f1", tower.StateHolding, tower.GatesUnavailable+": the proof store is busy")
	w.Clock.Advance(time.Minute)
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateTakeoff, "")
}

// Gates that ran and failed are not checked again on their own: the merge waits for new facts or
// the owner.
func TestFailedMergeGatesAreNotCheckedAgain(t *testing.T) {
	p := &flakyProofs{}
	w := flakyWorld(t, p)
	p.FailAll(policy.GateBlockedPaths, "the diff changes blocked paths: .github/workflows/ci.yml")
	dispatch(t, w, spec("f1", policy.PostureGreen))
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateHolding, "")
	checked := p.count()
	for range 5 {
		w.Clock.Advance(time.Hour)
		run(t, w, RunOptions{})
	}
	if p.count() != checked {
		t.Fatalf("failed gates checked again on their own: %d calls, then %d", checked, p.count())
	}
	if len(w.Forge.Merges()) != 0 {
		t.Fatal("a merge with a failed gate")
	}
}

// Red checks deny before the merge gates are looked at: when the gates are unavailable at the same
// time, the flight's reason is not about the gates, and they are not checked again on their own.
func TestRedChecksWithUnavailableGatesAreNotAboutTheGates(t *testing.T) {
	p := &flakyProofs{errs: 1000}
	w := flakyWorld(t, p)
	dispatch(t, w, spec("f1", policy.PostureGreen), Work(time.Hour), OpenPR(Passing("lint", time.Minute), Failing("test", 10*time.Minute)))
	if err := w.Run(context.Background(), RunOptions{For: 3 * time.Hour}); !errors.Is(err, ErrTimeout) {
		t.Fatalf("run: %v", err)
	}
	wantState(t, w, "f1", tower.StateReview, "")
	wantOutcomes(t, w, "denied:merge.checks-green")
	if p.count() != 1 {
		t.Fatalf("gates checked %d times, want once", p.count())
	}
}
