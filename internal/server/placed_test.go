package server

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/sandbox/berth"
	"github.com/ar4mirez/lucy/internal/sandbox/berth/berthtest"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// placedFixture is a daemon with a broker, a capability issuer and acme's Sandbox binding open, as
// the fake berth serves it, and a container lease of acme's run f1#1 by runner box.
func placedFixture(t *testing.T) (*fixture, api.RunLease) {
	t.Helper()
	b := berthtest.Start(t, "acme")
	b.SetRunning("acme", true)
	cl, err := berth.New(berth.Options{Socket: b.Socket})
	if err != nil {
		t.Fatal(err)
	}
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		o.Runs = runner.NewBroker(o.Store, nil)
		o.Capabilities = &capability.Issuer{Store: o.Store, Leases: o.Runs}
		o.Placements = func(org string) (PlacementSource, error) {
			if org != "acme" {
				return nil, nil
			}
			return cl, nil
		}
	})
	for _, run := range []string{"f1#1", "f2#1"} {
		if err := f.srv.opts.Runs.Submit(ctx, runner.Task{Run: run, Org: "acme", Project: "web", Flight: run[:2], Generation: 1, Goal: "g"}); err != nil {
			t.Fatal(err)
		}
	}
	res, err := f.client.RunnerLease(ctx, api.LeaseParams{Runner: "box", Placement: "container", Org: "acme"})
	if err != nil || !res.Leased || res.Run.Run != "f1#1" {
		t.Fatalf("a container lease: %+v, %v", res, err)
	}
	return f, res.Run
}

// A runner placed in a container stays on the host (D16): its lease proves nothing and carries no
// capability. Each of the run's processes proves its placement with runner.placed, which the
// daemon verifies against the org's Sandbox provider and records; the run's Pilot, placed, gets
// the run's capability, once per lease, and a check process gets none.
func TestRunnerPlacedProvesAContainerRunsProcesses(t *testing.T) {
	f, l := placedFixture(t)
	if l.Capability != "" {
		t.Fatal("a container lease carried a capability before its Pilot was placed")
	}
	pilot := runner.ProcessName("f1#1")
	placed := func(process string, tweak func(map[string]any)) (api.PlacedResult, error) {
		return f.client.RunnerPlaced(ctx, api.PlacedParams{Runner: "box", Run: "f1#1", Fence: l.Fence, Process: process,
			Token: berthtest.PlacementToken("acme", process, time.Now(), tweak)})
	}
	for name, tweak := range map[string]func(map[string]any){
		"an expired token":               func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() },
		"another org's container":        func(c map[string]any) { c["org"] = "beta" },
		"a container recreated since":    func(c map[string]any) { c["container_started_at"] = "2026-12-01T00:00:00Z" },
		"another process's token":        func(c map[string]any) { c["process"] = runner.ProcessName("f2#1") },
		"a token issued by someone else": func(c map[string]any) { c["iss"] = "someone" },
	} {
		_, err := placed(pilot, tweak)
		if ae := wantCode(t, err, api.CodePlacementProof); ae.Data.Field != "token" {
			t.Errorf("%s: %+v", name, ae)
		}
	}
	_, err := f.client.RunnerPlaced(ctx, api.PlacedParams{Runner: "box", Run: "f1#1", Fence: l.Fence, Process: runner.ProcessName("f2#1"),
		Token: berthtest.PlacementToken("acme", runner.ProcessName("f2#1"), time.Now(), nil)})
	wantCode(t, err, api.CodePlacementProof) // another run's process, with its own valid token
	_, err = f.client.RunnerPlaced(ctx, api.PlacedParams{Runner: "other", Run: "f1#1", Fence: l.Fence, Process: pilot,
		Token: berthtest.PlacementToken("acme", pilot, time.Now(), nil)})
	wantCode(t, err, api.CodeFenced)
	if ri, _ := f.srv.opts.Runs.Run(ctx, "f1#1"); ri.Placed != "" {
		t.Fatalf("a refused placement was recorded: %q", ri.Placed)
	}

	check, err := placed(pilot+"-c1", nil)
	if err != nil || check.Container != "test-container-acme" || check.Capability != "" {
		t.Fatalf("a check process: %+v, %v", check, err)
	}
	got, err := placed(pilot, nil)
	if err != nil || got.Container != "test-container-acme" || got.Capability == "" {
		t.Fatalf("the run's Pilot: %+v, %v", got, err)
	}
	if ri, _ := f.srv.opts.Runs.Run(ctx, "f1#1"); ri.Placed != "test-container-acme" {
		t.Fatalf("the run's Pilot is recorded placed in %q", ri.Placed)
	}
	_, err = placed(pilot, nil)
	wantCode(t, err, api.CodePlacementProof) // once per lease
	if _, _, err := (runner.Remote{Client: f.client}).Placed(ctx, "box", "f1#1", l.Fence, pilot, berthtest.PlacementToken("acme", pilot, time.Now(), nil)); !errors.Is(err, runner.ErrPlacementProof) {
		t.Fatalf("a remote second placement: %v, want ErrPlacementProof", err)
	}
	evs, err := f.store.ReadStream(ctx, runner.Stream("acme", "f1#1"), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, e := range evs {
		kinds = append(kinds, e.Type)
	}
	if n := countOf(kinds, "run.placed"); n != 2 {
		t.Fatalf("run.placed recorded %d times: %v", n, kinds)
	}
}

// runner.placed is for a held run placed in a container, of an org whose Sandbox binding is open.
func TestRunnerPlacedRefusals(t *testing.T) {
	f, l := placedFixture(t)
	if err := f.srv.opts.Runs.Submit(ctx, runner.Task{Run: "h1#1", Org: "acme", Project: "web", Flight: "h1", Generation: 1, Goal: "g"}); err != nil {
		t.Fatal(err)
	}
	f.srv.opts.Placements = func(string) (PlacementSource, error) { return nil, nil }
	_, err := f.client.RunnerPlaced(ctx, api.PlacedParams{Runner: "box", Run: "f1#1", Fence: l.Fence, Process: runner.ProcessName("f1#1"),
		Token: berthtest.PlacementToken("acme", runner.ProcessName("f1#1"), time.Now(), nil)})
	wantCode(t, err, api.CodeUnavailable)
	host, err := f.client.RunnerLease(ctx, api.LeaseParams{Runner: "local", Org: "acme"})
	if err != nil || !host.Leased {
		t.Fatalf("a host lease: %+v, %v", host, err)
	}
	_, err = f.client.RunnerPlaced(ctx, api.PlacedParams{Runner: "local", Run: host.Run.Run, Fence: host.Run.Fence,
		Process: runner.ProcessName(host.Run.Run), Token: berthtest.PlacementToken("acme", runner.ProcessName(host.Run.Run), time.Now(), nil)})
	if ae := wantCode(t, err, api.CodeInvalidParams); ae.Data.Field != "run" {
		t.Fatalf("a host run placed: %+v", ae)
	}
}

func countOf(xs []string, x string) int {
	n := 0
	for _, s := range xs {
		if s == x {
			n++
		}
	}
	return n
}

// A container lease hands out nothing sensitive before its placement is proven: no goal and no
// slot of the worktree pool. runner.placed, on the first proven process, hands both over, so a
// runner that declares container placement for another org receives neither until it proves it.
func TestAContainerPlacementHandsOverTheGoalAndSlot(t *testing.T) {
	wt := &fakeWorktrees{}
	b := berthtest.Start(t, "acme")
	b.SetRunning("acme", true)
	cl, err := berth.New(berth.Options{Socket: b.Socket})
	if err != nil {
		t.Fatal(err)
	}
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		o.Runs = runner.NewBroker(o.Store, nil)
		o.Capabilities = &capability.Issuer{Store: o.Store, Leases: o.Runs}
		o.Worktrees = wt
		o.Placements = func(org string) (PlacementSource, error) {
			if org != "acme" {
				return nil, nil
			}
			return cl, nil
		}
	})
	if err := f.srv.opts.Runs.Submit(ctx, runner.Task{Run: "f1#1", Org: "acme", Project: "web", Flight: "f1", Generation: 1, Goal: "g"}); err != nil {
		t.Fatal(err)
	}
	res, err := f.client.RunnerLease(ctx, api.LeaseParams{Runner: "box", Placement: "container", Org: "acme"})
	if err != nil || !res.Leased {
		t.Fatalf("a container lease: %+v, %v", res, err)
	}
	if res.Run.Goal != "" || res.Run.Worktree != "" || res.Run.WorktreeState != "" {
		t.Fatalf("a container lease handed out %+v before placement; want no goal and no slot", res.Run)
	}
	if len(wt.acquired) != 0 {
		t.Fatalf("a slot was reserved before placement: %v", wt.acquired)
	}
	pilot := runner.ProcessName("f1#1")
	placed, err := f.client.RunnerPlaced(ctx, api.PlacedParams{Runner: "box", Run: "f1#1", Fence: res.Run.Fence, Process: pilot,
		Token: berthtest.PlacementToken("acme", pilot, time.Now(), nil)})
	if err != nil {
		t.Fatalf("a valid placement: %v", err)
	}
	if placed.Goal != "g" || placed.Worktree != "/pool/acme/web/slot-1" || placed.WorktreeState != worktree.PrepPreparing {
		t.Fatalf("the placed answer: %+v; want the goal and the slot", placed)
	}
	if len(wt.acquired) != 1 || wt.acquired[0] != "f1#1" {
		t.Fatalf("slots reserved %v; want f1#1 once placement was proven", wt.acquired)
	}
	// A second proven process of the same lease hands nothing new out.
	check := pilot + "-c1"
	if _, err := f.client.RunnerPlaced(ctx, api.PlacedParams{Runner: "box", Run: "f1#1", Fence: res.Run.Fence, Process: check,
		Token: berthtest.PlacementToken("acme", check, time.Now(), nil)}); err != nil {
		t.Fatalf("a second process's placement: %v", err)
	}
	if len(wt.acquired) != 1 {
		t.Fatalf("a second process reserved another slot: %v", wt.acquired)
	}
}
