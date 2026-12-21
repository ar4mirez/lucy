package sim_test

import (
	"context"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/decision"
	"github.com/ar4mirez/lucy/internal/policy"
	. "github.com/ar4mirez/lucy/internal/sim"
	"github.com/ar4mirez/lucy/internal/tower"
)

// moveHead is a refresh run pushing a new, proven head onto the flight's pull request.
func moveHead(t *testing.T, w *World) string {
	t.Helper()
	h, err := w.Forge.Push("acme/web", 1)
	if err != nil {
		t.Fatal(err)
	}
	w.Proofs.Prove(h)
	return h
}

// A stale approval is not the owner's refusal (issue 287): approve, a refresh moves the head, the
// checks go green, and the merge holds with exactly one open decision that names the older head,
// which one approval clears.
func TestAStaleApprovalHoldsForOneNewDecisionOneApprovalClears(t *testing.T) {
	ctx := context.Background()
	w, first := refreshWorld(t, 401)
	if err := w.Tower.Approve(ctx, "f1", policy.ByOwner); err != nil {
		t.Fatal(err)
	}
	next := moveHead(t, w)
	if next == first {
		t.Fatal("the head did not move")
	}
	run(t, w, RunOptions{})
	wantState(t, w, tower.StateHolding)
	open := openDecisions(t, w)
	if len(open) != 1 || open[0].Kind != decision.KindMerge || !strings.Contains(open[0].Summary, "older head or base") {
		t.Fatalf("open decisions %+v", open)
	}
	if len(w.Forge.Merges()) != 0 {
		t.Fatal("a stale approval merged a head the owner never saw")
	}
	run(t, w, RunOptions{}) // more steps and observations of the same head open no second decision
	if again := openDecisions(t, w); len(again) != 1 || again[0].Seq != open[0].Seq {
		t.Fatalf("decisions piled up: %+v", again)
	}
	approveAndMerge(t, w)
	if m := w.Forge.Merges(); len(m) != 1 || m[0].HeadSHA != next {
		t.Fatalf("merges %+v, want one of %s", m, next)
	}
	if left := openDecisions(t, w); len(left) != 0 {
		t.Fatalf("open after the approval: %+v", left)
	}
}

// A flight an earlier lucy left in review with a stale-only denial on its current head decides the
// merge again on its own, after a restart, and ends with one open decision.
func TestAFlightStuckOnAStaleDenialDecidesAgain(t *testing.T) {
	ctx := context.Background()
	w, _ := refreshWorld(t, 402)
	if err := w.Tower.Approve(ctx, "f1", policy.ByOwner); err != nil {
		t.Fatal(err)
	}
	moveHead(t, w)
	run(t, w, RunOptions{})
	wantState(t, w, tower.StateHolding)
	st := state(t, w)
	// What lucy 0.27.2 recorded for it: a denial of the current head, and the flight in review.
	legacy := tower.Cleared{DecisionSeq: 1, Outcome: policy.Denied, Rule: "merge.posture", HeadSHA: st.Observed.HeadSHA,
		Reason: "the approval was for different facts: the pull request's head or base changed"}
	if _, err := w.Store.Append(ctx, "task/acme/f1", -1, tower.ActorDaemon, legacy); err != nil {
		t.Fatal(err)
	}
	if err := w.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{})
	wantState(t, w, tower.StateHolding)
	if open := openDecisions(t, w); len(open) != 1 || !strings.Contains(open[0].Summary, "older head or base") {
		t.Fatalf("open decisions %+v", open)
	}
	approveAndMerge(t, w)
}
