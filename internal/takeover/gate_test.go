package takeover_test

import (
	"context"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/takeover"
)

// The oracle is D17's gate: asked by org, Runway and class, a local fixture passes as before, and a
// real remote passes only for a class on record for that Runway whose current remote is the one
// recorded at take time. A held class passes every stage; a suspended one only the checkout, push
// and proof of a flight in flight; a class handed back, or never taken, none. A Flight with no
// class is not flown on a real repository, and its posture may be stricter than the record's,
// never looser.

const remote = "https://github.com/ar4mirez/lucy.git"

var stages = []takeover.Stage{takeover.StageDispatch, takeover.StageCheckout, takeover.StagePush, takeover.StageProof, takeover.StageMerge}

func heldRecord(state string) takeover.Record {
	return takeover.Record{State: state, Why: "the bench gate is shut", Taken: takeover.Taken{Org: org, Class: class, Shape: takeover.ShapeShip,
		Posture: "owner", Runways: []takeover.Runway{{Name: "lucy", Repository: "ar4mirez/lucy", Remote: remote, Branch: "main"}}}}
}

func ask(stage takeover.Stage) takeover.Ask {
	return takeover.Ask{Org: org, Runway: "lucy", Class: class, Remote: remote, Stage: stage}
}

// Each row and column of D17's table.
func TestTheGatesTable(t *testing.T) {
	want := map[string]map[takeover.Stage]bool{
		takeover.Held: {takeover.StageDispatch: true, takeover.StageCheckout: true, takeover.StagePush: true, takeover.StageProof: true,
			takeover.StageMerge: true},
		takeover.Suspended:  {takeover.StageCheckout: true, takeover.StagePush: true, takeover.StageProof: true},
		takeover.HandedBack: {},
		"no record":         {},
	}
	for state, passes := range want {
		for _, stage := range stages {
			rec, found := heldRecord(state), state != "no record"
			why := takeover.Refuses(ask(stage), rec, found)
			if (why == "") != passes[stage] {
				t.Errorf("%s at %s: refusal %q, want passing %v", state, stage, why, passes[stage])
			}
		}
	}
	for state, says := range map[string]string{takeover.Suspended: "is suspended (the bench gate is shut)", takeover.HandedBack: "was handed back",
		"no record": "does not hold class ship-lucy"} {
		if why := takeover.Refuses(ask(takeover.StageMerge), heldRecord(state), state != "no record"); !strings.Contains(why, says) {
			t.Errorf("%s: %q, want it to say %q", state, why, says)
		}
	}
}

// A config change does not carry a class to another repository: a remote other than the one
// recorded at take time is refused at every stage, and so is a Runway the takeover does not cover.
func TestTheRemoteIsPinned(t *testing.T) {
	for _, stage := range stages {
		a := ask(stage)
		a.Remote = "https://github.com/someone/else.git"
		if why := takeover.Refuses(a, heldRecord(takeover.Held), true); !strings.Contains(why, "not "+remote+" as recorded") {
			t.Errorf("%s: a changed remote: %q", stage, why)
		}
		a = ask(stage)
		a.Runway = "web"
		if why := takeover.Refuses(a, heldRecord(takeover.Held), true); !strings.Contains(why, "does not cover Runway web") {
			t.Errorf("%s: an uncovered Runway: %q", stage, why)
		}
	}
}

func TestAClassMissingOrNotHeldIsNotFlown(t *testing.T) {
	a := ask(takeover.StageDispatch)
	a.Class = ""
	if why := takeover.Refuses(a, heldRecord(takeover.Held), true); !strings.Contains(why, "has no class") {
		t.Errorf("no class: %q", why)
	}
	a = ask(takeover.StageDispatch)
	a.Class = "ship-web"
	if why := takeover.Refuses(a, takeover.Record{}, false); !strings.Contains(why, "does not hold class ship-web") {
		t.Errorf("a class not held: %q", why)
	}
}

func TestAPostureLooserThanTheRecordIsRefused(t *testing.T) {
	for posture, ok := range map[policy.Posture]bool{policy.PostureGreen: false, policy.PostureOwner: true, policy.PostureClient: true} {
		for _, stage := range []takeover.Stage{takeover.StageDispatch, takeover.StageMerge} {
			a := ask(stage)
			a.Posture = posture
			why := takeover.Refuses(a, heldRecord(takeover.Held), true)
			if (why == "") != ok || !ok && !strings.Contains(why, "looser than the takeover's owner") {
				t.Errorf("%s at %s: %q", posture, stage, why)
			}
		}
	}
	a := ask(takeover.StageDispatch)
	a.Shape = takeover.ShapeResearch
	if why := takeover.Refuses(a, heldRecord(takeover.Held), true); !strings.Contains(why, "a research Flight is not flown under the ship takeover") {
		t.Errorf("a research Flight: %q", why)
	}
}

func appendTo(t *testing.T, s *eventstore.Store, p eventstore.Payload) {
	t.Helper()
	if _, err := s.Append(ctx, takeover.Stream(org, class), eventstore.AnyVersion, "local/uid/1000", p); err != nil {
		t.Fatal(err)
	}
}

func taken() takeover.Taken { return heldRecord(takeover.Held).Taken }

// The gate over the store: a local fixture passes with no record; a real remote follows the record,
// and the forge reaches a Runway for any class held or suspended on it there.
func TestTheGateReadsTheRecord(t *testing.T) {
	w := newWorld(t)
	g := &takeover.Gate{Store: w.store, Actor: "daemon", Fixture: func(r string) bool { return strings.HasPrefix(r, "/") },
		Recheck: func(context.Context, string, string) (string, takeover.Evidence, error) {
			return "", takeover.Evidence{}, nil
		}}
	check := func(a takeover.Ask) string {
		t.Helper()
		why, err := g.Check(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		return why
	}
	fixture := ask(takeover.StageDispatch)
	fixture.Class, fixture.Remote = "", "/tmp/lucy/web.git"
	if why := check(fixture); why != "" {
		t.Fatalf("a local fixture: %q", why)
	}
	forge := takeover.Ask{Org: org, Runway: "lucy", Remote: remote, Stage: takeover.StageForge}
	for _, a := range []takeover.Ask{ask(takeover.StageDispatch), forge} {
		if why := check(a); why == "" {
			t.Fatalf("%s with no record passed", a.Stage)
		}
	}
	appendTo(t, w.store, taken())
	for _, a := range []takeover.Ask{ask(takeover.StageDispatch), ask(takeover.StageMerge), forge} {
		if why := check(a); why != "" {
			t.Fatalf("%s of a held class: %q", a.Stage, why)
		}
	}
	other := forge
	other.Remote = "https://github.com/someone/else.git"
	if why := check(other); !strings.Contains(why, "holds no class") {
		t.Fatalf("the forge at another remote: %q", why)
	}
	appendTo(t, w.store, takeover.SuspendedEvent{Why: "the shadow class is blocked"})
	if why := check(forge); why != "" {
		t.Fatalf("the forge of a suspended class: %q", why)
	}
	appendTo(t, w.store, takeover.HandedBackEvent{Reason: "the owner takes it back"})
	for _, a := range append([]takeover.Ask{forge}, ask(takeover.StageCheckout), ask(takeover.StageMerge)) {
		if why := check(a); why == "" {
			t.Fatalf("%s of a class handed back passed", a.Stage)
		}
	}
}

// Evidence is checked again at every dispatch of a held class. When it regresses, the class is
// suspended, with the evidence that failed: no new dispatch and no merge, while the checkout, push
// and proof of a flight in flight go on. It is never handed back.
func TestARegressionAtDispatchSuspends(t *testing.T) {
	w := newWorld(t)
	appendTo(t, w.store, taken())
	regressed := ""
	asked := 0
	g := &takeover.Gate{Store: w.store, Actor: "daemon", Recheck: func(_ context.Context, o, c string) (string, takeover.Evidence, error) {
		asked++
		if o != org || c != class {
			t.Errorf("rechecked %s/%s", o, c)
		}
		return regressed, takeover.Evidence{Bench: takeover.BenchEvidence{Cases: 3, Caught: 1, Open: false}}, nil
	}}
	if why, err := g.Check(ctx, ask(takeover.StageDispatch)); err != nil || why != "" {
		t.Fatalf("a held class whose evidence holds: %q %v", why, err)
	}
	if why, err := g.Check(ctx, ask(takeover.StagePush)); err != nil || why != "" || asked != 1 {
		t.Fatalf("a push: %q %v, %d rechecks; only a dispatch checks the evidence again", why, err, asked)
	}
	regressed = "the bench gate is shut: 1 blocking catch caught"
	why, err := g.Check(ctx, ask(takeover.StageDispatch))
	if err != nil || !strings.Contains(why, "is suspended (the bench gate is shut: 1 blocking catch caught)") {
		t.Fatalf("a regression: %q %v", why, err)
	}
	rec, _, err := takeover.Get(ctx, w.store, org, class)
	if err != nil || rec.State != takeover.Suspended || rec.Why != regressed || rec.ChangedBy != "daemon" {
		t.Fatalf("the record %+v %v", rec, err)
	}
	evs, err := w.store.ReadStream(ctx, takeover.Stream(org, class), 0, 10)
	if err != nil || len(evs) != 2 || evs[1].Type != "takeover.suspended" || !strings.Contains(string(evs[1].Payload), `"caught":1`) {
		t.Fatalf("the stream: %+v %v", evs, err)
	}
	for _, stage := range stages {
		why, err := g.Check(ctx, ask(stage))
		inFlight := stage == takeover.StageCheckout || stage == takeover.StagePush || stage == takeover.StageProof
		if err != nil || (why == "") != inFlight {
			t.Errorf("%s of a suspended class: %q %v", stage, why, err)
		}
	}
	if asked != 2 {
		t.Fatalf("%d rechecks: a suspended class is not checked again", asked)
	}
	// Taking it over again holds it again; nothing ever handed it back.
	appendTo(t, w.store, taken())
	regressed = ""
	if why, err := g.Check(ctx, ask(takeover.StageDispatch)); err != nil || why != "" {
		t.Fatalf("taken again: %q %v", why, err)
	}
}

// The evidence a dispatch checks again is the takeover's own: with no shadow task and no bench case,
// it has regressed.
func TestRegressedReadsTheShadowAndTheBench(t *testing.T) {
	w := newWorld(t)
	why, _, err := takeover.Regressed(ctx, w.store, org, class)
	if err != nil || !strings.Contains(why, "the shadow class has no task") || !strings.Contains(why, "the bench gate has no cases") {
		t.Fatalf("no evidence: %q %v", why, err)
	}
	w = evidenced(t)
	why, ev, err := takeover.Regressed(ctx, w.store, org, class)
	if err != nil || why != "" || !ev.Bench.Open || ev.Shadow.Tasks != 2 {
		t.Fatalf("evidence that holds: %q %+v %v", why, ev, err)
	}
	w.shadowTask(t, "t-3", "looser")
	if why, _, err = takeover.Regressed(ctx, w.store, org, class); err != nil || !strings.Contains(why, "the shadow class is blocked: 1 looser") {
		t.Fatalf("a looser task: %q %v", why, err)
	}
}
