package sim_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/audit"
	"github.com/ar4mirez/lucy/internal/policy"
	. "github.com/ar4mirez/lucy/internal/sim"
	"github.com/ar4mirez/lucy/internal/tower"
)

// The oracle is issue 290: the owner re-specifies an in-flight flight's goal and acceptance. It is
// recorded as task.respecified under the caller; a live run keeps what it started with, the next
// run, its review's acceptance and the pull request's text use the new spec, a restart replays it,
// and nothing but the goal and the acceptance changes.

const (
	respecBy   = "local/uid/1000"
	newGoal    = "fix the login page; shell model calls are metered, not refused"
	newAccept  = "the checks pass; network narrowing waits on berth"
	firstGoal  = "fix the login page"
	firstAccpt = "the checks pass"
)

func respecEvents(t *testing.T, w *World) []Line {
	t.Helper()
	log, err := w.Log(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []Line
	for _, l := range log {
		if l.Type == "task.respecified" && l.Stream == "task/acme/f1" {
			out = append(out, l)
		}
	}
	return out
}

// A flight holding for the owner is re-specified, and a refresh run, started after, flies on the new
// spec and its review reads the new acceptance, which a restart keeps. The first run kept its own.
func TestRespecAppliesFromTheNextRunAndSurvivesAReplay(t *testing.T) {
	ctx := context.Background()
	w, before := refreshWorld(t, 310)
	if first := w.Runtime.Started[0]; first.Goal != firstGoal || state(t, w).Acceptance != firstAccpt {
		t.Fatalf("the first run %+v, acceptance %q", first, state(t, w).Acceptance)
	}
	st, changed, err := w.Tower.Respecify(ctx, "f1", "acme", newGoal, newAccept, respecBy)
	if err != nil || !changed {
		t.Fatalf("respecify: %+v, changed %v, %v", st, changed, err)
	}
	if st.Goal != newGoal || st.Acceptance != newAccept || st.RespecifiedBy != respecBy || st.RespecifiedAt.IsZero() ||
		st.State != tower.StateHolding || st.Posture != policy.PostureOwner {
		t.Fatalf("status after: %+v", st)
	}
	// Nothing runs for it: the hold stands, and the run that finished keeps its goal.
	run(t, w, RunOptions{})
	wantState(t, w, tower.StateHolding)
	if n := len(w.Runtime.Started); n != 1 || w.Runtime.Started[0].Goal != firstGoal {
		t.Fatalf("runs after a respec: %d, first %+v", n, w.Runtime.Started[0])
	}
	// It is recorded once, under the caller.
	evs := respecEvents(t, w)
	if len(evs) != 1 || evs[0].Actor != respecBy || !strings.Contains(evs[0].Payload, newAccept) || !strings.Contains(evs[0].Payload, respecBy) {
		t.Fatalf("task.respecified events %+v", evs)
	}
	// The base moves: the refresh run is the next run, and flies on the new goal.
	if _, err := w.Forge.MoveBase("acme/web", "main"); err != nil {
		t.Fatal(err)
	}
	if err := w.Restart(ctx); err != nil { // the Tower is rebuilt from the log: replay keeps the respec
		t.Fatal(err)
	}
	if st := state(t, w); st.Goal != newGoal || st.Acceptance != newAccept || st.RespecifiedBy != respecBy {
		t.Fatalf("after a replay: %+v", st)
	}
	run(t, w, RunOptions{})
	wantState(t, w, tower.StateHolding)
	if n := len(w.Runtime.Started); n != 2 {
		t.Fatalf("%d runs, want the refresh run as the second", n)
	}
	if req := w.Runtime.Started[1]; req.Goal != newGoal || req.Refresh != "lucy/f1-1" || req.Head != before {
		t.Fatalf("the refresh run %+v, want goal %q", req, newGoal)
	}
	if st := state(t, w); st.Acceptance != newAccept || st.Posture != policy.PostureOwner {
		t.Fatalf("what its review reads (Status.Acceptance): %+v", st)
	}
	if err := w.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	if st := state(t, w); st.Goal != newGoal || st.Acceptance != newAccept {
		t.Fatalf("after a second replay: %+v", st)
	}
	if _, err := audit.VerifyStore(ctx, w.Store); err != nil {
		t.Fatalf("audit chain: %v", err)
	}
	approveAndMerge(t, w) // the merge gates are as before: the owner's word still merges it
}

// A Pilot at work keeps the goal it started with; the pull request lucy opens for its push is
// worded from the new spec, as the review of it is.
func TestRespecKeepsALiveRunAndWordsItsPullRequestFromTheNewSpec(t *testing.T) {
	ctx := context.Background()
	w, err := Open(ctx, t.TempDir(), 311, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() }) //nolint:errcheck // best effort in cleanup
	if err := w.Dispatch(ctx, tower.Spec{ID: "f1", Org: "acme", Project: "web", Goal: firstGoal, Posture: policy.PostureOwner,
		Delivery: tower.DeliveryPullRequest, Acceptance: firstAccpt}, Work(time.Hour), Pushed()); err != nil {
		t.Fatal(err)
	}
	w.Clock.Advance(time.Minute)
	if err := w.Tower.Step(ctx); err != nil {
		t.Fatal(err)
	}
	wantState(t, w, tower.StateFlying)
	if _, changed, err := w.Tower.Respecify(ctx, "f1", "acme", newGoal, newAccept, respecBy); err != nil || !changed {
		t.Fatalf("respecify a flying flight: changed %v, %v", changed, err)
	}
	if n := len(w.Runtime.Started); n != 1 || w.Runtime.Started[0].Goal != firstGoal || len(w.Runtime.Stopped) != 0 {
		t.Fatalf("the live run was touched: starts %+v, stopped %v", w.Runtime.Started, w.Runtime.Stopped)
	}
	run(t, w, RunOptions{})
	wantState(t, w, tower.StateHolding)
	body, _, err := w.Forge.Texts(ctx, "acme/web", 1)
	if err != nil || !strings.Contains(body, "Goal: "+newGoal) || !strings.Contains(body, "Acceptance: "+newAccept) {
		t.Fatalf("the pull request's text %q, %v", body, err)
	}
}

// The refusals: what the Tower does not have, a flight that ended, a goal or acceptance left empty;
// a respec to what the flight already has records nothing.
func TestRespecRefusals(t *testing.T) {
	ctx := context.Background()
	w, _ := refreshWorld(t, 312)
	for name, c := range map[string]struct {
		id, org, goal, accept string
		want                  error
	}{
		"an unknown flight": {"nope", "acme", newGoal, newAccept, tower.ErrNoFlight},
		"another org":       {"f1", "other", newGoal, newAccept, tower.ErrNoFlight},
		"no goal":           {"f1", "acme", " ", newAccept, tower.ErrBadRespec},
		"no acceptance":     {"f1", "acme", newGoal, "", tower.ErrBadRespec},
	} {
		if _, changed, err := w.Tower.Respecify(ctx, c.id, c.org, c.goal, c.accept, respecBy); !errors.Is(err, c.want) || changed {
			t.Errorf("%s: changed %v, %v, want %v", name, changed, err, c.want)
		}
	}
	if st, changed, err := w.Tower.Respecify(ctx, "f1", "acme", firstGoal, firstAccpt, respecBy); err != nil || changed || st.RespecifiedBy != "" {
		t.Fatalf("the same spec: %+v, changed %v, %v", st, changed, err)
	}
	if evs := respecEvents(t, w); len(evs) != 0 {
		t.Fatalf("a refused or unchanged respec recorded %+v", evs)
	}
	// A flight that ended is not re-specified.
	approveAndMerge(t, w)
	if _, _, err := w.Tower.Respecify(ctx, "f1", "acme", newGoal, newAccept, respecBy); !errors.Is(err, tower.ErrNotRespecifiable) {
		t.Fatalf("a flight that took off: %v", err)
	}
	if evs := respecEvents(t, w); len(evs) != 0 {
		t.Fatalf("a refused respec recorded %+v", evs)
	}
}

// A respec never changes posture, closes, class or delivery, and a later one replaces an earlier.
func TestRespecChangesOnlyGoalAndAcceptance(t *testing.T) {
	ctx := context.Background()
	w, err := Open(ctx, t.TempDir(), 313, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() }) //nolint:errcheck // best effort in cleanup
	s := tower.Spec{ID: "f1", Org: "acme", Project: "web", Goal: firstGoal, Posture: policy.PostureGreen, Delivery: tower.DeliveryPullRequest,
		Acceptance: firstAccpt, Closes: []int{7}, Class: "docs", Pipeline: &tower.Pipeline{Name: "lucy/ship", MaxRestarts: 2, ApprovalRequired: true}}
	if err := w.Dispatch(ctx, s, Work(time.Hour), Pushed()); err != nil {
		t.Fatal(err)
	}
	before, _ := w.Tower.Spec("f1")
	for _, g := range []string{"one", "two"} {
		if _, changed, err := w.Tower.Respecify(ctx, "f1", "acme", g, g+" holds", respecBy); err != nil || !changed {
			t.Fatalf("respecify %s: %v, %v", g, changed, err)
		}
	}
	after, _ := w.Tower.Spec("f1")
	if after.Goal != "two" || after.Acceptance != "two holds" {
		t.Fatalf("the spec after two respecs: %+v", after)
	}
	after.Goal, after.Acceptance = before.Goal, before.Acceptance
	if after.Posture != before.Posture || after.Delivery != before.Delivery || after.Class != before.Class || after.Project != before.Project ||
		!slices.Equal(after.Closes, before.Closes) || after.Pipeline == nil || *after.Pipeline != *before.Pipeline {
		t.Fatalf("a respec changed more than the goal and acceptance: %+v, was %+v", after, before)
	}
	if err := w.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := w.Tower.Flight("f1"); st.Goal != "two" || st.Acceptance != "two holds" || st.Posture != policy.PostureGreen {
		t.Fatalf("after a replay: %+v", st)
	}
}
