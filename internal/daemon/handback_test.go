package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/decision"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/takeover"
	"github.com/ar4mirez/lucy/internal/tower"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// D17 requires the handback to close the gate first and everything after it to be
// recoverable from the log. Seed a real lease and checkout, an orphaned queued run,
// an adopted PR in holding, and a Ready Flight.
func TestHandbackGroundsFromTheLog(t *testing.T) {
	for _, crash := range []bool{false, true} {
		name := "command"
		if crash {
			name = "restart_after_record"
		}
		t.Run(name, func(t *testing.T) { testHandbackGrounds(t, crash) })
	}
}

func testHandbackGrounds(t *testing.T, crash bool) {
	ctx := context.Background()
	// A fixture remote is a canonical path (ResolveFixture does this in production);
	// macOS temp dirs sit behind the /var -> /private/var symlink.
	dir, err := filepath.EvalSymlinks(shortTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	o := opts(dir)
	o.WorktreeRoot = filepath.Join(dir, "pool")
	writeClassFlights(t, o, map[string][2]string{
		"live": {"ship-web", "owner"}, "ready": {"ship-web", "owner"}, "queued": {"ship-web", "owner"},
	})
	remote := filepath.Join(dir, "web.git")
	work := filepath.Join(dir, "seed")
	gitRun(t, dir, "init", "--quiet", "--bare", "--initial-branch=main", remote)
	gitRun(t, dir, "clone", "--quiet", remote, work)
	handbackCommit(t, work, "README", "base")
	gitRun(t, work, "push", "--quiet", "origin", "HEAD:main")
	gitRun(t, work, "push", "--quiet", "origin", "HEAD:refs/heads/bot-update")
	refs := gitRun(t, remote, "for-each-ref")

	st, err := openStore(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	recordTakeover(t, st, "ship-web", takenWeb("ship-web"))
	appendEvent := func(stream string, ps ...eventstore.Payload) {
		t.Helper()
		if _, err := st.Append(ctx, stream, eventstore.AnyVersion, tower.ActorDaemon, ps...); err != nil {
			t.Fatal(err)
		}
	}
	gotHead := strings.Repeat("a", 40)
	dispatch := tower.Dispatched{Org: "acme", Project: "web", Class: "ship-web", Posture: policy.PostureOwner, Goal: "change a file"}
	held := dispatch
	held.Adopted = &tower.Adoption{PR: 7, Author: "test-bot", Head: gotHead, Branch: "bot-update"}
	appendEvent("task/acme/adopted", held, tower.Cleared{Outcome: policy.Holding, Rule: "merge.owner", DecisionSeq: 20, HeadSHA: gotHead})
	appendEvent("task/acme/live", dispatch, tower.PilotStarted{Session: "live#1", Generation: 1})
	appendEvent("task/acme/queued", dispatch) // the daemon had not recorded this run's start
	other := dispatch
	other.Class = "another-class"
	appendEvent("task/acme/unrelated", other, tower.PilotStarted{Session: "unrelated#1", Generation: 1})
	broker := runner.NewBroker(st, nil)
	for _, flight := range []string{"live", "queued", "unrelated"} {
		if err := broker.Submit(ctx, runner.Task{Org: "acme", Project: "web", Run: flight + "#1",
			Flight: flight, Generation: 1, Goal: "change a file"}); err != nil {
			t.Fatal(err)
		}
	}
	lease, ok, err := broker.Lease(ctx, "container-runner", runner.PlacementContainer, "acme", 0)
	if err != nil || !ok || lease.Run != "live#1" {
		t.Fatalf("lease: %+v %v", lease, err)
	}
	pool := &worktree.Pool{Store: st, Root: o.WorktreeRoot}
	slot, err := pool.Acquire(ctx, worktree.Repo{Org: "acme", Name: "web", Remote: remote, Fixture: true}, lease.Run, "main")
	if err != nil {
		t.Fatal(err)
	}
	handbackCommit(t, slot.Path, "work", "keep this work")
	head := gitRun(t, slot.Path, "rev-parse", "HEAD")
	if _, err := broker.Placed(ctx, lease.Runner, lease.Run, lease.Fence, runner.ProcessName(lease.Run), "test-container", "now"); err != nil {
		t.Fatal(err)
	}
	issuer := &capability.Issuer{Store: st, Leases: broker, Handback: handbackRun}
	var token string
	issue := func(tx *eventstore.Tx) error {
		var err error
		token, err = issuer.IssuePush(ctx, tx, "acme", "push", capability.PushBinding{
			Run: lease.Run, Fence: lease.Fence, Decision: 99, Repository: "acme/web", Upstream: "github.com",
			Ref: "refs/heads/" + slot.Branch, OldSHA: strings.Repeat("0", 40), NewSHA: head,
		})
		return err
	}
	if err := broker.ClearPushWith(ctx, lease.Runner, lease.Run, lease.Fence, head, slot.Branch, 99, issue); err != nil {
		t.Fatal(err)
	}
	pushCap, err := issuer.Verify(ctx, token, "acme", "push")
	if err != nil {
		t.Fatal(err)
	}
	if crash {
		// The durable cut: the gate closed, but no run, flight or slot has been grounded.
		if _, err := takeover.BeginHandback(ctx, st, "acme", "ship-web", "local/uid/1000"); err != nil {
			t.Fatal(err)
		}
		err := st.Update(ctx, func(tx *eventstore.Tx) error { return issuer.ConsumePush(ctx, tx, pushCap) })
		if !errors.Is(err, capability.ErrRunEnded) {
			t.Fatalf("a previously cleared push passed the closed gate: %v", err)
		}
		before, err := broker.Run(ctx, lease.Run)
		if err != nil || before.Stop || before.PushWithdrawn {
			t.Fatalf("the simulated crash must precede grounding: %+v %v", before, err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	r := startDaemon(t, o)
	c := client.New(r.sock, "test", "0")
	t.Cleanup(func() { c.Close() })
	params := api.HandbackParams{Org: "acme", Class: "ship-web"}
	var first api.HandbackResult
	if !crash {
		first, err = c.Handback(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
	}
	// In the restart case these must already hold before any handback RPC.
	beat, err := c.RunnerHeartbeat(ctx, api.HeartbeatParams{Runner: lease.Runner, Run: lease.Run, Fence: lease.Fence})
	if err != nil || !beat.Stop {
		t.Fatalf("the live runner was not told to stop: %+v %v", beat, err)
	}
	page, err := c.Runs(ctx, api.RunsParams{})
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]string{}
	for _, run := range page.Runs {
		states[run.Run] = run.State
	}
	if states["queued#1"] != "stopped" || states["unrelated#1"] != "queued" {
		t.Fatalf("run states: %v", states)
	}
	if d := dispatched(t, c, "acme", "ready"); d.Status != "False" || !strings.Contains(d.Message, "handed back") {
		t.Fatalf("Ready Flight's dispatch condition: %+v", d)
	}
	for _, f := range flightList(t, c) {
		if f.Name == "adopted" && (f.State != "grounded" || f.Dispatched.Status != "False") {
			t.Fatalf("holder flight was not released: %+v", f)
		}
	}
	var catalog api.CatalogList
	if err := c.Call(ctx, api.MethodDecList, api.CatalogParams{All: true}, &catalog); err != nil ||
		len(catalog.Decisions) != 1 || catalog.Decisions[0].Kind != "merge" || catalog.Decisions[0].Lifecycle != decision.Archived {
		t.Fatalf("the merge decision: %+v %v", catalog, err)
	}
	slots, err := c.Worktrees(ctx, "acme")
	if err != nil || len(slots.Slots) != 1 || slots.Slots[0].State != worktree.StateQuarantined ||
		gitRun(t, slot.Path, "show", "HEAD:work") != "keep this work" {
		t.Fatalf("the slot and its unlanded work: %+v %v", slots, err)
	}
	want := api.HandbackResult{Org: "acme", Class: "ship-web", Flights: []api.HandbackFlight{
		{Flight: "adopted", State: "grounded", Branch: "bot-update", PushedHead: gotHead,
			PullRequest: "https://github.com/acme/web/pull/7", UnpushedSlots: []api.HandbackSlot{}},
		{Flight: "live", State: "grounded", Branch: slot.Branch, UnpushedSlots: []api.HandbackSlot{{Repo: "web", Slot: slot.Slot}}},
		{Flight: "queued", State: "grounded", UnpushedSlots: []api.HandbackSlot{}},
		{Flight: "ready", State: "ready", UnpushedSlots: []api.HandbackSlot{}},
	}}
	if crash {
		first, err = c.Handback(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(first, want) {
		t.Fatalf("table: %+v, want %+v", first, want)
	}
	if _, err := c.RunnerFinish(ctx, api.FinishParams{Runner: lease.Runner, Run: lease.Run, Fence: lease.Fence,
		Outcome: string(runner.OutcomeStopped)}); err != nil {
		t.Fatal(err)
	}
	name := slots.Slots[0].Slot
	if _, err := c.WorktreeDiscard(ctx, api.WorktreeDiscardParams{Slot: name, Confirm: name}); err != nil {
		t.Fatal(err)
	}
	if again, err := c.Handback(ctx, params); err != nil || !reflect.DeepEqual(again, want) {
		t.Fatalf("table after the owner discarded the slot: %+v %v", again, err)
	}
	if got := gitRun(t, remote, "for-each-ref"); got != refs {
		t.Fatalf("the remote's refs changed:\n%s\nwant:\n%s", got, refs)
	}

	if _, err := c.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	verifyHandbackEvents(t, o)
}

func verifyHandbackEvents(t *testing.T, o Options) {
	t.Helper()
	ctx := context.Background()
	st, err := openStore(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	events, err := st.ReadAfter(ctx, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"takeover.handed_back": 1, "run.stop_requested": 2, "run.push_withdrawn": 1,
		"task.merge_withdrawn": 1, "task.grounded": 3, "worktree.handback_quarantined": 1,
		"takeover.handback_flight": 4, "takeover.handback_completed": 1}
	var handback int64
	counts := map[string]int{}
	for _, e := range events {
		if e.Type == "takeover.handed_back" {
			handback = e.Seq
		}
		if _, ok := want[e.Type]; ok {
			counts[e.Type]++
			if e.Seq < handback || handback == 0 {
				t.Fatalf("%s preceded the handback", e.Type)
			}
		}
	}
	if !reflect.DeepEqual(counts, want) {
		t.Fatalf("handoff events: %v, want %v", counts, want)
	}
}

func handbackCommit(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", "--", name)
	gitRun(t, dir, "commit", "--quiet", "-m", name)
}

// The embedded forge has no implementation: any attempt to inspect or mutate a
// pull request during handback or the next Tower step fails the test.
type untouchedHandbackForge struct{ tower.Forge }

func TestHandbackLeavesForgeUntouched(t *testing.T) {
	ctx := t.Context()
	o := opts(shortTempDir(t))
	st, err := openStore(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	recordTakeover(t, st, "ship-web", takenWeb("ship-web"))
	for _, tc := range []struct {
		id     string
		events []eventstore.Payload
	}{
		{"holder", []eventstore.Payload{tower.Dispatched{Org: "acme", Project: "web", Class: "ship-web",
			Adopted: &tower.Adoption{PR: 7}}}},
		{"merged", []eventstore.Payload{tower.Dispatched{Org: "acme", Project: "web", Class: "ship-web"},
			tower.PilotExited{Exit: tower.ExitDone, PR: 8}, tower.Takeoff{PR: 8}}},
	} {
		if _, err := st.Append(ctx, "task/acme/"+tc.id, eventstore.NoStream, "daemon", tc.events...); err != nil {
			t.Fatal(err)
		}
	}
	broker := runner.NewBroker(st, nil)
	wt := &worktree.Source{Pool: &worktree.Pool{Store: st}}
	tw, err := tower.New(ctx, tower.Config{Store: st, Runtime: runner.Runtime{Broker: broker},
		Forge: untouchedHandbackForge{}, Clock: wallClock{}})
	if err != nil {
		t.Fatal(err)
	}
	h := &hostedTower{store: st, broker: broker, worktrees: wt, tw: tw, set: &spec.Set{}}
	got, err := h.handback(ctx, "acme", "ship-web", "owner")
	if err != nil || len(got.Flights) != 2 || got.Flights[0].State != string(tower.StateGrounded) ||
		got.Flights[1].State != string(tower.StateTakeoff) {
		t.Fatalf("handback table: %+v %v", got, err)
	}
	if err := tw.Step(ctx); err != nil {
		t.Fatal(err)
	}
}
