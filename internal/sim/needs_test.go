package sim

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/tower"
)

// A Pilot whose harness has no login is held for the owner, not wedged (LUCY-RUN-008): the Tower
// asks, in its own words, what to do and where, never for a secret; no timeout grounds the flight
// while it waits; and the owner's answer starts the next generation, which flies on.
func TestAFlightNeedingALoginIsHeldForTheOwner(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 71)
	w.Runtime.Script("f1", NeedsLogin())
	w.Runtime.Script("f1", DefaultScript()...)
	dispatch(t, w, spec("f1", policy.PostureGreen))
	run(t, w, RunOptions{})
	st := state(t, w, "f1")
	if st.State != tower.StateAsking || st.Generation != 1 {
		t.Fatalf("flight %+v, want asking after generation 1", st)
	}
	for _, want := range []string{"no login for its harness", "runner sim-runner", "HOME", "answer here", "Do not paste a password, token or key"} {
		if !strings.Contains(st.Question, want) {
			t.Errorf("the question lacks %q: %s", want, st.Question)
		}
	}
	// Waiting on the owner is never timed out.
	stepAfter(t, w, 30*24*time.Hour)
	wantState(t, w, "f1", tower.StateAsking, "")
	if err := w.Tower.Answer(ctx, "f1", "done"); err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateTakeoff, "")
	if st := state(t, w, "f1"); st.Generation != 2 || len(w.Runtime.Started) != 2 {
		t.Fatalf("flight %+v, starts %d; want the answer to start generation 2", st, len(w.Runtime.Started))
	}
	if got := types(t, w, "f1"); !slices.Contains(got, "pilot_asked") || !slices.Contains(got, "pilot_answered") || slices.Contains(got, "grounded") {
		t.Fatalf("events %v", got)
	}
	checkInvariants(t, w)
}

// A Pilot whose work still fails lucy check after its fix rounds is held for the owner
// (LUCY-VAL-002): the Tower asks in its own words, nothing is pushed or merged meanwhile, and the
// owner's answer starts a new Pilot, which gets its own fix rounds.
func TestChecksThatStillFailAreTheOwnersToDecide(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 72)
	w.Runtime.Script("f1", Work(10*time.Minute), ChecksFail())
	w.Runtime.Script("f1", DefaultScript()...)
	dispatch(t, w, spec("f1", policy.PostureGreen))
	run(t, w, RunOptions{})
	st := state(t, w, "f1")
	if st.State != tower.StateAsking || st.Generation != 1 || st.PR != 0 {
		t.Fatalf("flight %+v, want asking after generation 1, with no pull request", st)
	}
	if st.Session == "" {
		t.Fatalf("flight %+v has no session", st)
	}
	for _, want := range []string{"still fails lucy check after two fix rounds", "nothing was pushed", "in the run's events: lucy events --run " + st.Org + "/" + st.Session + ".", "Answer here"} {
		if !strings.Contains(st.Question, want) {
			t.Errorf("the question lacks %q: %s", want, st.Question)
		}
	}
	if len(w.Forge.Merges()) != 0 {
		t.Fatal("a merge while the checks failed")
	}
	if err := w.Tower.Answer(ctx, "f1", "retry: the login test needs the fixture"); err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateTakeoff, "")
	if st := state(t, w, "f1"); st.Generation != 2 {
		t.Fatalf("flight %+v; want the answer to start generation 2", st)
	}
	checkInvariants(t, w)
}

// A Pilot whose checks could not run at all is held for the owner with a question of its own: it
// says lucy check could not run, and claims no fix rounds and no failing work (LUCY-VAL-002).
func TestChecksThatCouldNotRunAreTheOwnersToDecide(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 73)
	w.Runtime.Script("f1", Work(10*time.Minute), ChecksUnavailable())
	w.Runtime.Script("f1", DefaultScript()...)
	dispatch(t, w, spec("f1", policy.PostureGreen))
	run(t, w, RunOptions{})
	st := state(t, w, "f1")
	if st.State != tower.StateAsking || st.Generation != 1 || st.PR != 0 {
		t.Fatalf("flight %+v, want asking after generation 1, with no pull request", st)
	}
	if st.Session == "" {
		t.Fatalf("flight %+v has no session", st)
	}
	for _, want := range []string{"lucy check could not run", "nothing was pushed", "Why is in the run's events: lucy events --run " + st.Org + "/" + st.Session + ".", "lucy starts a new Pilot"} {
		if !strings.Contains(st.Question, want) {
			t.Errorf("the question lacks %q: %s", want, st.Question)
		}
	}
	for _, not := range []string{"fix round", "still fails", "reason"} {
		if strings.Contains(st.Question, not) {
			t.Errorf("the question claims %q: %s", not, st.Question)
		}
	}
	if len(w.Forge.Merges()) != 0 {
		t.Fatal("a merge while the checks could not run")
	}
	if err := w.Tower.Answer(ctx, "f1", "retry"); err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateTakeoff, "")
	if st := state(t, w, "f1"); st.Generation != 2 {
		t.Fatalf("flight %+v; want the answer to start generation 2", st)
	}
	checkInvariants(t, w)
}

// A run lucy pushed after its push gate cleared it reports the branch, not a pull request: the
// Tower opens the pull request from that branch, exactly once, and the flight flies on to takeoff
// under its posture (LUCY-VAL-005).
func TestTheTowerOpensThePullRequestLucyPushed(t *testing.T) {
	w := newWorld(t, 73)
	w.Runtime.Script("f1", Work(10*time.Minute), Pushed())
	dispatch(t, w, spec("f1", policy.PostureGreen))
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateTakeoff, "")
	if st := state(t, w, "f1"); st.PR <= 0 || len(w.Forge.Merges()) != 1 || w.Forge.Merges()[0].PR != st.PR {
		t.Fatalf("flight %+v, merges %+v", st, w.Forge.Merges())
	}
	checkInvariants(t, w)
}

// A run whose push gate did not clear it is held for the owner: nothing was pushed, no pull request
// is opened, and the Tower asks in its own words, pointing at the run's events.
func TestAPushHeldIsTheOwnersToDecide(t *testing.T) {
	w := newWorld(t, 74)
	w.Runtime.Script("f1", Work(10*time.Minute), PushHeld())
	dispatch(t, w, spec("f1", policy.PostureGreen))
	run(t, w, RunOptions{})
	st := state(t, w, "f1")
	if st.State != tower.StateAsking || st.PR != 0 || len(w.Forge.Merges()) != 0 {
		t.Fatalf("flight %+v", st)
	}
	for _, want := range []string{"push gate did not clear", "nothing was pushed", "lucy events --run acme/", "lucy-check binding"} {
		if !strings.Contains(st.Question, want) {
			t.Errorf("the question lacks %q: %s", want, st.Question)
		}
	}
}

// A run whose review still finds blockers is held for the owner: nothing was pushed, and the Tower
// asks in its own words, pointing at the run's events (LUCY-VAL-003).
func TestAFailedReviewIsTheOwnersToDecide(t *testing.T) {
	w := newWorld(t, 75)
	w.Runtime.Script("f1", Work(10*time.Minute), ReviewFailed())
	dispatch(t, w, spec("f1", policy.PostureGreen))
	run(t, w, RunOptions{})
	st := state(t, w, "f1")
	if st.State != tower.StateAsking || st.PR != 0 || len(w.Forge.Merges()) != 0 {
		t.Fatalf("flight %+v", st)
	}
	for _, want := range []string{"review", "blockers", "nothing was pushed", "lucy events --run acme/", "your answer"} {
		if !strings.Contains(st.Question, want) {
			t.Errorf("the question lacks %q: %s", want, st.Question)
		}
	}
}

// A retry after a need, or a replacement of a lost session, is told how the earlier run ended and
// what the owner said (issue 235): the owner's answer to the Tower's question reaches the next
// Pilot, the earlier answers stay with it for the Pilots after, and an answer to the harness's login
// is never kept.
func TestARetryIsToldWhatTheOwnerSaid(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 76)
	w.Runtime.Script("f1", NeedsLogin())
	w.Runtime.Script("f1", Work(10*time.Minute), ChecksFail())
	w.Runtime.Script("f1", Work(10*time.Minute), ReviewUnavailable())
	w.Runtime.Script("f1", DefaultScript()...)
	dispatch(t, w, spec("f1", policy.PostureGreen))
	run(t, w, RunOptions{})
	if err := w.Tower.Answer(ctx, "f1", "done, my login is hunter2"); err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateAsking, "")
	if err := w.Tower.Answer(ctx, "f1", "retry; the flaky test is TestTimingFlake, do not touch it"); err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateAsking, "")
	if err := w.Tower.Answer(ctx, "f1", "retry once the budget is back"); err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateTakeoff, "")

	got := w.Runtime.Started
	if len(got) != 4 {
		t.Fatalf("%d starts: %+v", len(got), got)
	}
	want := []struct{ continues, in, notIn string }{
		{"", "", "The owner answered"},
		{"harness_login", "", "hunter2"},
		{"checks_failed", "TestTimingFlake", "hunter2"},
		{"review_unavailable", "once the budget is back", "hunter2"},
	}
	for i, c := range want {
		if got[i].Continues != c.continues || !strings.Contains(got[i].Guidance, c.in) || strings.Contains(got[i].Guidance, c.notIn) {
			t.Errorf("start %d: continues %q guidance %q, want continues %q with %q and without %q", i+1, got[i].Continues, got[i].Guidance, c.continues, c.in, c.notIn)
		}
	}
	if g := got[3].Guidance; !strings.Contains(g, "TestTimingFlake") || strings.Index(g, "TestTimingFlake") > strings.Index(g, "once the budget") {
		t.Errorf("the last Pilot is told the earlier answer first: %q", g)
	}
	checkInvariants(t, w)
}

// A lost session's replacement is told it was lost, and the owner's earlier answers go on to it.
func TestAReplacementOfALostPilotIsToldSo(t *testing.T) {
	w := newWorld(t, 77)
	w.Runtime.Script("f1", Crash())
	w.Runtime.Script("f1", DefaultScript()...)
	dispatch(t, w, spec("f1", policy.PostureGreen))
	run(t, w, RunOptions{})
	got := w.Runtime.Started
	if len(got) != 2 || got[0].Continues != "" || got[1].Continues != tower.ContinuesLost {
		t.Fatalf("starts %+v", got)
	}
}

// A run that asks a question the owner answers goes on, and a later Pilot of the flight is told
// both the question and the answer.
func TestAnAnsweredQuestionIsKeptForTheNextPilot(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 78)
	w.Runtime.Script("f1", Ask("which database?"), Work(10*time.Minute), ChecksFail())
	w.Runtime.Script("f1", DefaultScript()...)
	dispatch(t, w, spec("f1", policy.PostureGreen))
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateAsking, "")
	if err := w.Tower.Answer(ctx, "f1", "postgres"); err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{})
	if err := w.Tower.Answer(ctx, "f1", "retry"); err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{})
	got := w.Runtime.Started
	if len(got) != 2 || !strings.Contains(got[1].Guidance, "A Pilot asked: which database?") || !strings.Contains(got[1].Guidance, "The owner answered: postgres") ||
		!strings.Contains(got[1].Guidance, "The owner answered: retry") {
		t.Fatalf("starts %+v", got)
	}
}
