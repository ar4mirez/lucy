package takeover_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/sim"
	"github.com/ar4mirez/lucy/internal/takeover"
	"github.com/ar4mirez/lucy/internal/tower"
)

// The oracle is D17's merge column, the merge.takeover fact: a pull request that already carries
// lucy's proof, with green checks, merges only while lucy holds its class; after a handback it
// never merges, and while its class is suspended it waits, in flight, until the class is taken over
// again. The simulated Runway web stands for a real repository at simRemote, and the Tower asks
// the gate over the World's own log, to which a test writes the record's events directly.

const simRemote = "https://github.com/acme/web.git"

// simGate is the Tower's takeover gate over the World's log.
type simGate struct{ gate *takeover.Gate }

func (g *simGate) MergeRefusal(ctx context.Context, org, project, class string, posture policy.Posture) (string, error) {
	return g.gate.Check(ctx, takeover.Ask{Org: org, Runway: project, Class: class, Remote: simRemote, Stage: takeover.StageMerge, Posture: posture})
}

func simWorld(t *testing.T, seed uint64) *sim.World {
	t.Helper()
	g := &simGate{}
	w, err := sim.Open(ctx, newDir(t), seed, sim.Options{Tower: tower.Config{Takeover: g},
		Payloads: takeover.Payloads(), Projectors: []eventstore.Projector{takeover.Projector{}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	g.gate = &takeover.Gate{Store: w.Store, Actor: tower.ActorDaemon}
	return w
}

func record(t *testing.T, w *sim.World, c string, p eventstore.Payload) {
	t.Helper()
	if _, err := w.Store.Append(ctx, takeover.Stream("acme", c), eventstore.AnyVersion, "local/uid/1000", p); err != nil {
		t.Fatal(err)
	}
}

func takenOn(c string) takeover.Taken {
	return takeover.Taken{Org: "acme", Class: c, Shape: takeover.ShapeShip, Posture: string(policy.PostureGreen),
		Runways: []takeover.Runway{{Name: "web", Repository: "acme/web", Remote: simRemote, Branch: "main"}}}
}

func flight(id, c string) tower.Spec {
	return tower.Spec{ID: id, Org: "acme", Project: "web", Goal: "fix the login page", Posture: policy.PostureGreen,
		Delivery: tower.DeliveryPullRequest, Acceptance: "the checks pass", Class: c}
}

func run(t *testing.T, w *sim.World, d time.Duration) {
	t.Helper()
	if err := w.Run(ctx, sim.RunOptions{For: d}); err != nil && !errors.Is(err, sim.ErrTimeout) {
		t.Fatal(err)
	}
}

func lastMerge(t *testing.T, w *sim.World) policy.DecisionRecord {
	t.Helper()
	ds, err := w.Decisions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := len(ds) - 1; i >= 0; i-- {
		if ds[i].Record.Kind == policy.KindMerge {
			return ds[i].Record
		}
	}
	t.Fatal("no merge decision")
	return policy.DecisionRecord{}
}

func TestAHeldClassMerges(t *testing.T) {
	w := simWorld(t, 41)
	record(t, w, "ship-web", takenOn("ship-web"))
	if err := w.Dispatch(ctx, flight("f1", "ship-web")); err != nil {
		t.Fatal(err)
	}
	run(t, w, 0)
	if st, _ := w.Tower.Flight("f1"); st.State != tower.StateTakeoff || len(w.Forge.Merges()) != 1 {
		t.Fatalf("a held class: %s, merges %v", st.State, w.Forge.Merges())
	}
	if d := lastMerge(t, w); d.Facts.Takeover == nil || !d.Facts.Takeover.Passed {
		t.Fatalf("the merge's takeover fact %+v", d.Facts.Takeover)
	}
}

// A proof-carrying pull request cannot merge after a handback, written to the log directly: the
// merge is denied by merge.takeover, whatever the proof and checks.
func TestAProvenPullRequestNeverMergesAfterAHandback(t *testing.T) {
	w := simWorld(t, 42)
	record(t, w, "ship-web", takenOn("ship-web"))
	if err := w.Dispatch(ctx, flight("f1", "ship-web")); err != nil {
		t.Fatal(err)
	}
	record(t, w, "ship-web", takeover.HandedBackEvent{Reason: "the owner takes it back"})
	run(t, w, 6*time.Hour)
	if len(w.Forge.Merges()) != 0 {
		t.Fatalf("merged after a handback: %v", w.Forge.Merges())
	}
	d := lastMerge(t, w)
	if d.Outcome != policy.Denied || d.Rule != "merge.takeover" || !strings.Contains(d.Reason, "was handed back") {
		t.Fatalf("the merge decision %+v", d)
	}
	if !w.Proofs.Proven(d.Facts.HeadSHA) {
		t.Fatalf("the head %s carries no proof, so this tests nothing", d.Facts.HeadSHA)
	}
	if st, _ := w.Tower.Flight("f1"); st.PR == 0 {
		t.Fatalf("no pull request was opened: %+v", st)
	}
}

// A suspended class's flight goes on, in flight, but does not merge; taken over again, it merges.
func TestASuspendedClassWaitsInFlightUntilTakenAgain(t *testing.T) {
	w := simWorld(t, 43)
	record(t, w, "ship-web", takenOn("ship-web"))
	if err := w.Dispatch(ctx, flight("f1", "ship-web")); err != nil {
		t.Fatal(err)
	}
	record(t, w, "ship-web", takeover.SuspendedEvent{Why: "the bench gate is shut"})
	run(t, w, 2*time.Hour)
	st, _ := w.Tower.Flight("f1")
	if st.State.Final() || st.PR == 0 || len(w.Forge.Merges()) != 0 {
		t.Fatalf("a suspended class: %s, pull request %d, merges %v", st.State, st.PR, w.Forge.Merges())
	}
	if d := lastMerge(t, w); d.Rule != "merge.takeover" || !strings.Contains(d.Reason, "is suspended") {
		t.Fatalf("the merge decision %+v", d)
	}
	record(t, w, "ship-web", takenOn("ship-web"))
	run(t, w, 0)
	if st, _ := w.Tower.Flight("f1"); st.State != tower.StateTakeoff || len(w.Forge.Merges()) != 1 {
		t.Fatalf("taken again: %s, merges %v", st.State, w.Forge.Merges())
	}
}

// A flight of a class lucy never took, or of none, never merges on a real repository.
func TestAFlightOfNoHeldClassNeverMerges(t *testing.T) {
	w := simWorld(t, 44)
	for _, s := range []tower.Spec{flight("f1", ""), flight("f2", "ship-other")} {
		if err := w.Dispatch(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	run(t, w, 2*time.Hour)
	if len(w.Forge.Merges()) != 0 {
		t.Fatalf("merges %v", w.Forge.Merges())
	}
}
