package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/takeover"
	"github.com/ar4mirez/lucy/internal/tower"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// The oracle is D17's gate as the daemon asks it: by org, Runway and class, at a Flight's dispatch,
// a run's checkout, push and proof, a merge and every forge call. A Runway's real remote passes only
// for a class on record for it at the remote recorded when it was taken; a local fixture passes as
// before; and a regression found at a dispatch suspends the class and asks the owner.

const webRemote = "https://github.com/acme/web.git"

func takenWeb(class string) takeover.Taken {
	return takeover.Taken{Org: "acme", Class: class, Shape: takeover.ShapeShip, Posture: string(policy.PostureOwner),
		Runways: []takeover.Runway{{Name: "web", Repository: "acme/web", Remote: webRemote, Branch: "main", RequiredChecks: []string{"ci"}}}}
}

func recordTakeover(t *testing.T, st *eventstore.Store, class string, p eventstore.Payload) {
	t.Helper()
	if _, err := st.Append(context.Background(), takeover.Stream("acme", class), eventstore.AnyVersion, "local/uid/1000", p); err != nil {
		t.Fatal(err)
	}
}

func webRunway(repository string) []spec.Resource {
	return []spec.Resource{{APIVersion: spec.LucyAPIVersion, Kind: "Runway", Metadata: spec.Metadata{Namespace: "acme", Name: "web"},
		Spec: map[string]any{"repository": repository}}}
}

func TestTheDaemonsTakeoverGate(t *testing.T) {
	ctx := context.Background()
	st, err := openStore(ctx, opts(shortTempDir(t)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	source := &worktree.Source{}
	source.SetRunways(webRunway("acme/web"))
	gates := newTakeoverGates(st, source)
	gates.gate.Recheck = func(context.Context, string, string) (string, takeover.Evidence, error) {
		return "", takeover.Evidence{}, nil
	}
	dispatch := takeover.Ask{Org: "acme", Runway: "web", Class: "ship-web", Stage: takeover.StageDispatch, Shape: "ship", Posture: policy.PostureOwner}
	closed := func(what string, err error, says string) {
		t.Helper()
		if !errors.Is(err, ErrTakeoverGate) || !strings.Contains(err.Error(), says) {
			t.Fatalf("%s: %v, want the gate closed saying %q", what, err, says)
		}
	}
	closed("no record", gates.check(ctx, dispatch), "does not hold class ship-web")
	if why, err := gates.MergeRefusal(ctx, "acme", "web", "ship-web", policy.PostureOwner); err != nil || !strings.Contains(why, "does not hold") {
		t.Fatalf("a merge with no record: %q %v", why, err)
	}
	closed("the forge with no record", gates.forge("acme", "web", webRemote), "holds no class")

	recordTakeover(t, st, "ship-web", takenWeb("ship-web"))
	if err := gates.check(ctx, dispatch); err != nil {
		t.Fatalf("a held class: %v", err)
	}
	if why, err := gates.MergeRefusal(ctx, "acme", "web", "ship-web", policy.PostureOwner); err != nil || why != "" {
		t.Fatalf("a held class's merge: %q %v", why, err)
	}
	if why, _ := gates.MergeRefusal(ctx, "acme", "web", "ship-web", policy.PostureGreen); !strings.Contains(why, "looser") {
		t.Fatalf("a merge under a looser posture: %q", why)
	}
	if err := gates.forge("acme", "web", webRemote); err != nil {
		t.Fatalf("the forge of a held class: %v", err)
	}
	none := dispatch
	none.Class = ""
	closed("no class", gates.check(ctx, none), "has no class")

	// A flight in flight: its class is the one its dispatch recorded.
	if _, err := st.Append(ctx, "task/acme/f1", eventstore.NoStream, tower.ActorDaemon, tower.Dispatched{Org: "acme", Project: "web", Class: "ship-web"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append(ctx, "task/acme/f2", eventstore.NoStream, tower.ActorDaemon, tower.Dispatched{Org: "acme", Project: "web"}); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []takeover.Stage{takeover.StageCheckout, takeover.StagePush, takeover.StageProof} {
		if err := gates.run(ctx, "acme", "web", "f1", webRemote, stage); err != nil {
			t.Fatalf("%s of a held class: %v", stage, err)
		}
		closed(string(stage)+" of a flight with no class", gates.run(ctx, "acme", "web", "f2", webRemote, stage), "has no class")
	}

	// The remote is pinned: a config change does not carry the class to another repository.
	source.SetRunways(webRunway("acme/other"))
	closed("a changed remote", gates.check(ctx, dispatch), "not "+webRemote+" as recorded")
	if why, _ := gates.MergeRefusal(ctx, "acme", "web", "ship-web", policy.PostureOwner); !strings.Contains(why, "as recorded") {
		t.Fatalf("a merge after the remote changed: %q", why)
	}
	closed("the forge at the new remote", gates.forge("acme", "web", "https://github.com/acme/other.git"), "holds no class")
	source.SetRunways(webRunway("acme/web"))

	// Suspended: the work in flight goes on, but no new dispatch and no merge.
	recordTakeover(t, st, "ship-web", takeover.SuspendedEvent{Why: "the bench gate is shut"})
	closed("a dispatch of a suspended class", gates.check(ctx, dispatch), "is suspended")
	for _, stage := range []takeover.Stage{takeover.StageCheckout, takeover.StagePush, takeover.StageProof} {
		if err := gates.run(ctx, "acme", "web", "f1", webRemote, stage); err != nil {
			t.Fatalf("%s of a suspended class: %v", stage, err)
		}
	}
	if why, _ := gates.MergeRefusal(ctx, "acme", "web", "ship-web", policy.PostureOwner); !strings.Contains(why, "is suspended") {
		t.Fatalf("a suspended class's merge: %q", why)
	}
	if err := gates.forge("acme", "web", webRemote); err != nil {
		t.Fatalf("the forge of a suspended class: %v", err)
	}

	// Handed back (written directly; the command is a later step): nothing passes.
	recordTakeover(t, st, "ship-web", takeover.HandedBackEvent{})
	for _, stage := range []takeover.Stage{takeover.StageCheckout, takeover.StagePush, takeover.StageProof} {
		closed(string(stage)+" of a class handed back", gates.run(ctx, "acme", "web", "f1", webRemote, stage), "was handed back")
	}
	closed("the forge of a class handed back", gates.forge("acme", "web", webRemote), "holds no class")

	// A local fixture passes as before, whatever the record: no class is read.
	fixture := filepath.Join(t.TempDir(), "web.git")
	if err := os.MkdirAll(fixture, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := gates.run(ctx, "acme", "web", "f2", fixture, takeover.StagePush); err != nil {
		t.Fatalf("a local fixture: %v", err)
	}
	if err := gates.forge("acme", "web", "file://"+fixture); err != nil {
		t.Fatalf("a local fixture's forge: %v", err)
	}
}

// A run's checkout asks the gate with the class of the run's flight.
func TestTheCheckoutGateReadsTheRunsFlight(t *testing.T) {
	ctx := context.Background()
	st, err := openStore(ctx, opts(shortTempDir(t)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	source := &worktree.Source{}
	source.SetRunways(webRunway("acme/web"))
	gates := newTakeoverGates(st, source)
	broker := runner.NewBroker(st, nil)
	if _, err := st.Append(ctx, "task/acme/f1", eventstore.NoStream, tower.ActorDaemon, tower.Dispatched{Org: "acme", Project: "web", Class: "ship-web"}); err != nil {
		t.Fatal(err)
	}
	if err := broker.Submit(ctx, runner.Task{Run: "f1#1", Org: "acme", Project: "web", Flight: "f1", Generation: 1, Goal: "g"}); err != nil {
		t.Fatal(err)
	}
	checkout := gates.checkout(broker)
	if err := checkout(ctx, "acme", "web", "f1#1", webRemote); !errors.Is(err, ErrTakeoverGate) {
		t.Fatalf("no record: %v", err)
	}
	recordTakeover(t, st, "ship-web", takenWeb("ship-web"))
	if err := checkout(ctx, "acme", "web", "f1#1", webRemote); err != nil {
		t.Fatalf("a held class: %v", err)
	}
	if err := checkout(ctx, "acme", "web", "f1#9", webRemote); !errors.Is(err, ErrTakeoverGate) {
		t.Fatalf("an unknown run: %v", err)
	}
}

// writeClassFlights writes Flights of Runway acme/web on a real repository: each name's class and
// autonomy.
func writeClassFlights(t *testing.T, o Options, flights map[string][2]string) {
	t.Helper()
	writeFlights(t, o, "spec: { repository: acme/web }")
	if err := os.Remove(filepath.Join(o.ResourcesDir, "ready.yaml")); err != nil {
		t.Fatal(err)
	}
	for name, f := range flights {
		class := ""
		if f[0] != "" {
			class = ", class: " + f[0]
		}
		doc := "apiVersion: lucy/v1alpha1\nkind: Flight\nmetadata: { name: " + name + ", namespace: acme }\n" +
			"spec: { shape: ship, goal: fix the login page, runway: web, delivery: pull-request, autonomy: " + f[1] +
			", acceptance: the login test passes" + class + " }\n"
		if err := os.WriteFile(filepath.Join(o.ResourcesDir, name+".yaml"), []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func seed(t *testing.T, o Options, ps ...eventstore.Payload) {
	t.Helper()
	st, err := openStore(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		recordTakeover(t, st, "ship-web", p)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
}

// With --dispatch, a Flight on a real repository is dispatched only in a class lucy holds there,
// under a posture no looser than the record's; every other is refused and says why.
func TestADispatchOnARealRepositoryNeedsAHeldClass(t *testing.T) {
	o := opts(shortTempDir(t))
	o.TowerPollInterval = 20 * time.Millisecond
	o.Dispatch = true
	o.WorktreeRoot = filepath.Join(shortTempDir(t), "worktrees")
	o.onTakeoverGate = func(g *takeover.Gate) {
		g.Recheck = func(context.Context, string, string) (string, takeover.Evidence, error) {
			return "", takeover.Evidence{}, nil
		}
	}
	writeClassFlights(t, o, map[string][2]string{"held": {"ship-web", "owner"}, "stricter": {"ship-web", "client"},
		"looser": {"ship-web", "green"}, "other": {"ship-other", "owner"}, "none": {"", "owner"}})
	seed(t, o, takenWeb("ship-web"))
	c := startClient(t, o)
	for name, want := range map[string]string{"held": "", "stricter": "", "looser": "looser than the takeover's owner",
		"other": "does not hold class ship-other", "none": "has no class"} {
		d := dispatched(t, c, "acme", name)
		switch {
		case want == "" && (d.Status != "True" || d.Reason != ReasonDispatched):
			t.Errorf("%s: %+v, want dispatched", name, d)
		case want != "" && (d.Status != "False" || d.Reason != ReasonTakeoverGate || !strings.Contains(d.Message, want)):
			t.Errorf("%s: %+v, want refused saying %q", name, d, want)
		}
	}
	if n := queued(t, c, 2); n != 2 {
		t.Fatalf("%d runs queued, want the two held Flights'", n)
	}
}

// Evidence that regressed at a dispatch suspends the class: the Flight is not dispatched, the
// record says why, the owner is asked, and nothing hands the class back.
func TestARegressionAtDispatchSuspendsTheClass(t *testing.T) {
	o := opts(shortTempDir(t))
	o.TowerPollInterval = 20 * time.Millisecond
	o.Dispatch = true
	o.WorktreeRoot = filepath.Join(shortTempDir(t), "worktrees")
	writeClassFlights(t, o, map[string][2]string{"held": {"ship-web", "owner"}})
	seed(t, o, takenWeb("ship-web"))
	// The real recheck: this log holds no shadow task and no bench case of the class.
	c := startClient(t, o)
	if d := dispatched(t, c, "acme", "held"); d.Status != "False" || d.Reason != ReasonTakeoverGate ||
		!strings.Contains(d.Message, "is suspended (the shadow class has no task; the bench gate has no cases)") {
		t.Fatalf("the Dispatched condition: %+v", d)
	}
	if n := queued(t, c, 0); n != 0 {
		t.Fatalf("%d runs queued for a suspended class", n)
	}
	ctx := context.Background()
	list, err := c.Takeovers(ctx, "acme")
	if err != nil || len(list.Takeovers) != 1 || list.Takeovers[0].State != takeover.Suspended ||
		!strings.Contains(list.Takeovers[0].Why, "the bench gate has no cases") || list.Takeovers[0].ChangedBy != tower.ActorDaemon {
		t.Fatalf("the record: %+v %v", list, err)
	}
	var decisions api.CatalogList
	if err := c.Call(ctx, api.MethodDecList, api.CatalogParams{}, &decisions); err != nil {
		t.Fatal(err)
	}
	if len(decisions.Decisions) != 1 || decisions.Decisions[0].Kind != "takeover" || decisions.Decisions[0].Scope != "takeover:acme/ship-web" {
		t.Fatalf("the owner's decisions: %+v", decisions)
	}
}
