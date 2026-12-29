package runner_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/sim"
	"github.com/ar4mirez/lucy/internal/supervise"
	"github.com/ar4mirez/lucy/internal/tower"
)

var handedOff = runner.Result{Outcome: runner.OutcomeHandoff, Reason: "turns", Handoff: "Checkpoint committed. Continue with the parser."}

// endable is a Pilot whose program ends with the result a test gives it; stopping it after that
// changes nothing.
type endable struct{ result *runner.Result }

func (e *endable) Start(context.Context, runner.Lease) (runner.Execution, error) { return e, nil }
func (e *endable) Poll() runner.Update                                           { return runner.Update{Result: e.result} }
func (e *endable) Stop()                                                         {}

// racing runs beforeStop just before the Tower's stop is recorded.
type racing struct {
	runner.Runtime
	beforeStop func()
}

func (r racing) Stop(ctx context.Context, session string) error {
	r.beforeStop()
	return r.Runtime.Stop(ctx, session)
}

func boundedWorld(t *testing.T, limits resourcepolicy.Settings) *world {
	t.Helper()
	w := newWorldWith(t, 0, sim.Options{Payloads: supervise.Payloads(), Projectors: []eventstore.Projector{supervise.Projector{}}})
	w.broker.SetResourcePolicy(&resourcepolicy.Config{Defaults: limits})
	return w
}

// The owner's cancel, or the Pilot timeout, and a finished handoff race: whichever is recorded first
// decides how the run ends, its lease is released, its notes are kept and no session follows.
func TestAStopAndAHandoffRace(t *testing.T) {
	for _, cause := range []string{"cancel", "timeout"} {
		for _, first := range []string{"stop", "handoff"} {
			t.Run(cause+", "+first+" first", func(t *testing.T) {
				ctx := context.Background()
				w := boundedWorld(t, resourcepolicy.Settings{Concurrency: 1, MaxTurns: 10})
				pilot := &endable{}
				r, err := runner.New(runner.Config{ID: "alpha", Org: "acme", Protocol: socket{w}, Executor: pilot,
					Now: w.sim.Clock.Now, TTL: 3 * time.Minute, Log: slog.New(slog.DiscardHandler)})
				if err != nil {
					t.Fatal(err)
				}
				step := func() {
					t.Helper()
					if err := r.Step(ctx); err != nil {
						t.Fatal(err)
					}
				}
				finish := func() {
					pilot.result = &handedOff
					step()
				}
				w.tower, err = tower.New(ctx, tower.Config{Store: w.store, Forge: w.sim.Forge, Clock: w.sim.Clock,
					Proofs: w.sim.Proofs, Takeover: w.sim.Takeovers, Runtime: racing{runner.Runtime{Broker: w.broker}, func() {
						if first == "handoff" {
							finish()
						}
					}}})
				if err != nil {
					t.Fatal(err)
				}
				w.dispatch("f1")
				if err := w.tower.Step(ctx); err != nil {
					t.Fatal(err)
				}
				step()
				if cause == "cancel" {
					if _, _, err := w.tower.Cancel(ctx, "f1", "acme", 0, "owner"); err != nil {
						t.Fatal(err)
					}
				}
				for minute := 0; w.flight("f1").State != tower.StateGrounded; minute++ {
					if minute > 24*60 {
						t.Fatal("the Pilot never timed out")
					}
					w.sim.Clock.Advance(time.Minute)
					step()
					if err := w.tower.Step(ctx); err != nil {
						t.Fatal(err)
					}
				}
				want := runner.StateHandoff
				if first == "stop" {
					want = runner.StateStopped
					finish()
				}
				if err := w.tower.Step(ctx); err != nil {
					t.Fatal(err)
				}
				rs := w.runs()
				if len(rs) != 1 || rs[0].State != want {
					t.Fatalf("runs %+v, want one that ended %s", rs, want)
				}
				if live, err := w.broker.LiveOnHost(ctx); err != nil || len(live) != 0 || len(r.Held()) != 0 {
					t.Fatalf("live %v, held %d, %v", live, len(r.Held()), err)
				}
				evs, err := w.store.ReadStream(ctx, runner.Stream("acme", rs[0].Run), 0, 1000)
				if err != nil {
					t.Fatal(err)
				}
				var end runner.Finished
				if err := json.Unmarshal(evs[len(evs)-1].Payload, &end); err != nil || end.Handoff != handedOff.Handoff {
					t.Fatalf("the last event %+v does not keep the notes: %v", evs[len(evs)-1], err)
				}
			})
		}
	}
}

// Handoffs in a row are bounded: at the bound the flight waits for the owner with its work kept, and
// the owner's answer, to that hold or to a Pilot's own question, starts the count again. A lost
// session's replacement is not counted.
func TestHandoffsInARowHoldTheFlight(t *testing.T) {
	ctx := context.Background()
	w := boundedWorld(t, resourcepolicy.Settings{MaxTurns: 10, MaxHandoffs: 2})
	step := func() {
		t.Helper()
		if err := w.tower.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	lease := func() (runner.Lease, bool) {
		t.Helper()
		step() // the Tower sees how the last run ended
		step() // and starts the next
		l, ok, err := w.broker.Lease(ctx, "alpha", runner.PlacementHost, "acme", 0)
		if err != nil {
			t.Fatal(err)
		}
		return l, ok
	}
	session := func(res runner.Result, ask bool) runner.Lease {
		t.Helper()
		l, ok := lease()
		if !ok {
			t.Fatalf("no session started: flight %+v", w.flight("f1"))
		}
		if ask {
			if _, err := w.broker.Heartbeat(ctx, l.Runner, l.Run, l.Fence, 0,
				[]runner.Event{{Seq: 1, Kind: runner.KindAsking, Text: "which parser?", Question: "q1"}}, ""); err != nil {
				t.Fatal(err)
			}
			step()
			if err := w.tower.Answer(ctx, "f1", "the new one"); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.broker.Finish(ctx, l.Runner, l.Run, l.Fence, res); err != nil {
			t.Fatal(err)
		}
		return l
	}
	held := func() {
		t.Helper()
		if l, ok := lease(); ok {
			t.Fatalf("%s started past the bound", l.Run)
		}
		step()
		rs := w.runs()
		if last := rs[len(rs)-1]; last.State != runner.StateNeedsOwner || last.Reason != runner.NeedHandoffLimit {
			t.Fatalf("held run %+v", last)
		}
		if s := w.flight("f1"); s.State != tower.StateAsking || !strings.Contains(s.Question, "maxHandoffs") {
			t.Fatalf("flight %+v", s)
		}
		if err := w.tower.Answer(ctx, "f1", "retry"); err != nil {
			t.Fatal(err)
		}
	}
	w.dispatch("f1")
	session(handedOff, false)
	session(runner.Result{Outcome: runner.OutcomeLost}, false)
	session(handedOff, false)
	session(handedOff, false)
	held()
	if l := session(handedOff, false); l.Handoff != handedOff.Handoff || l.Continues != runner.NeedHandoffLimit {
		t.Fatalf("the owner's retry was leased %+v", l)
	}
	session(handedOff, true)
	session(handedOff, false)
	session(handedOff, false)
	held()
}
