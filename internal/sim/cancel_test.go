package sim

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/tower"
)

// The oracle is issue 230: the owner cancels a flight. Its live run is stopped, the flight is
// grounded as cancelled, and the log says who and when.

const cancelBy = "local/uid/1000"

// A Pilot at work is stopped and its flight grounded as cancelled, under the caller's name: no
// replacement Pilot starts, and nothing is merged.
func TestCancelStopsALiveRunAndGroundsTheFlight(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 80)
	w.Runtime.Script("f1", Work(time.Hour), Pushed())
	dispatch(t, w, spec("f1", policy.PostureGreen))
	stepAfter(t, w, time.Minute)
	live := state(t, w, "f1")
	if live.State != tower.StateFlying || live.Session == "" {
		t.Fatalf("flight %+v, want a Pilot at work", live)
	}
	st, stopped, err := w.Tower.Cancel(ctx, "f1", "acme", 0, cancelBy)
	if err != nil || !stopped || st.State != tower.StateGrounded || st.Reason != tower.GroundCancelled {
		t.Fatalf("cancel: %+v, stopped %v, %v", st, stopped, err)
	}
	if !slices.Equal(w.Runtime.Stopped, []string{live.Session}) {
		t.Fatalf("stopped %v, want the live run %s", w.Runtime.Stopped, live.Session)
	}
	// Who and when: the grounding is recorded under the caller, and says so.
	log, err := w.Log(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var grounded bool
	for _, l := range log {
		if l.Type == "task.grounded" && l.Stream == "task/acme/f1" {
			grounded = true
			if l.Actor != cancelBy || !strings.Contains(l.Payload, tower.GroundCancelled) || !strings.Contains(l.Payload, "cancelled by "+cancelBy) {
				t.Errorf("grounded event %+v", l)
			}
		}
	}
	if !grounded {
		t.Fatalf("no task.grounded: %v", types(t, w, "f1"))
	}
	if got := types(t, w, "f1"); !slices.Contains(got, "pilot_exited") {
		t.Errorf("events %v: the stopped run's exit is not recorded", got)
	}
	// Nothing restarts it, and it is over.
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateGrounded, tower.GroundCancelled)
	if len(w.Runtime.Started) != 1 || len(w.Forge.Merges()) != 0 {
		t.Fatalf("starts %d, merges %d", len(w.Runtime.Started), len(w.Forge.Merges()))
	}
	if _, _, err := w.Tower.Cancel(ctx, "f1", "acme", 0, cancelBy); !errors.Is(err, tower.ErrNotCancellable) {
		t.Fatalf("cancelling it again: %v", err)
	}
	checkInvariants(t, w)
}

// A cancel names the flight's org, and its run when it names one; a mismatch cancels nothing.
func TestCancelRefusesWhatItDoesNotName(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 81)
	w.Runtime.Script("f1", Work(time.Hour), Pushed())
	dispatch(t, w, spec("f1", policy.PostureGreen))
	stepAfter(t, w, time.Minute)
	if _, _, err := w.Tower.Cancel(ctx, "nope", "acme", 0, cancelBy); !errors.Is(err, tower.ErrNoFlight) {
		t.Errorf("an unknown flight: %v", err)
	}
	if _, _, err := w.Tower.Cancel(ctx, "f1", "other", 0, cancelBy); !errors.Is(err, tower.ErrNoFlight) {
		t.Errorf("another org's: %v", err)
	}
	if _, _, err := w.Tower.Cancel(ctx, "f1", "acme", 7, cancelBy); !errors.Is(err, tower.ErrNoRun) {
		t.Errorf("a run the flight is not on: %v", err)
	}
	wantState(t, w, "f1", tower.StateFlying, "")
	if len(w.Runtime.Stopped) != 0 {
		t.Fatalf("stopped %v by a refused cancel", w.Runtime.Stopped)
	}
	if _, stopped, err := w.Tower.Cancel(ctx, "f1", "acme", 1, cancelBy); err != nil || !stopped {
		t.Fatalf("its own run: stopped %v, %v", stopped, err)
	}
}

// A flight whose pull request is in review has no run to stop, and one that ended has nothing to
// cancel: both are refused, and the pull request stays the owner's to merge.
func TestCancelRefusesAFlightWithNoRun(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 82)
	w.Forge.AddRepo("acme/web", "ci")
	dispatch(t, w, spec("f1", policy.PostureOwner), OpenPR(Passing("ci", time.Minute)))
	run(t, w, RunOptions{})
	if st := state(t, w, "f1"); st.State != tower.StateHolding && st.State != tower.StateReview {
		t.Fatalf("flight %+v, want a pull request in review", st)
	}
	if _, _, err := w.Tower.Cancel(ctx, "f1", "acme", 0, cancelBy); !errors.Is(err, tower.ErrNotCancellable) {
		t.Fatalf("a flight in review: %v", err)
	}
}

// A flight that asks the owner something is cancelled too, and so is one that waits on the owner
// after its run ended: the question closes with the flight.
func TestCancelEndsAFlightThatAsks(t *testing.T) {
	ctx := context.Background()
	for name, step := range map[string]Step{"a Pilot's question": Ask("which account?"), "a need": ToolsRefused()} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, 83)
			dispatch(t, w, spec("f1", policy.PostureGreen), step)
			run(t, w, RunOptions{})
			if st := state(t, w, "f1"); st.State != tower.StateAsking {
				t.Fatalf("flight %+v, want asking", st)
			}
			st, stopped, err := w.Tower.Cancel(ctx, "f1", "acme", 0, cancelBy)
			if err != nil || st.State != tower.StateGrounded || st.Reason != tower.GroundCancelled {
				t.Fatalf("cancel: %+v, %v", st, err)
			}
			if wantStopped := name == "a Pilot's question"; stopped != wantStopped {
				t.Errorf("stopped %v, want %v: only a live session is told to stop", stopped, wantStopped)
			}
			checkInvariants(t, w)
		})
	}
}

// A run whose tool calls kept being refused ends for the owner with one question, in lucy's words,
// that names what to do; the owner's answer starts a Pilot that is told how the last one ended.
func TestRefusedToolsAreTheOwnersToDecide(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 84)
	w.Runtime.Script("f1", Work(5*time.Minute), ToolsRefused())
	w.Runtime.Script("f1", DefaultScript()...)
	dispatch(t, w, spec("f1", policy.PostureGreen))
	run(t, w, RunOptions{})
	st := state(t, w, "f1")
	if st.State != tower.StateAsking || st.Generation != 1 {
		t.Fatalf("flight %+v, want asking after generation 1", st)
	}
	for _, want := range []string{"kept being refused", "ended its session", "lucy events --run acme/" + st.Session, "Answer here", "lucy cancel"} {
		if !strings.Contains(st.Question, want) {
			t.Errorf("the question lacks %q: %s", want, st.Question)
		}
	}
	if n := countAsked(t, w, "f1"); n != 1 {
		t.Fatalf("%d questions were opened, want exactly one", n)
	}
	// Waiting on the owner is never timed out, and never asks again.
	stepAfter(t, w, 30*24*time.Hour)
	wantState(t, w, "f1", tower.StateAsking, "")
	if n := countAsked(t, w, "f1"); n != 1 {
		t.Fatalf("%d questions after waiting, want one", n)
	}
	if err := w.Tower.Answer(ctx, "f1", "retry: use the Read tool, not cat"); err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateTakeoff, "")
	if got := w.Runtime.Started; len(got) != 2 || got[1].Continues != "tools_refused" || !strings.Contains(got[1].Guidance, "use the Read tool") {
		t.Fatalf("starts %+v", got)
	}
	checkInvariants(t, w)
}

// countAsked is how many task.pilot_asked events the flight's stream holds.
func countAsked(t *testing.T, w *World, id string) int {
	t.Helper()
	n := 0
	for _, ty := range types(t, w, id) {
		if ty == "pilot_asked" {
			n++
		}
	}
	return n
}
