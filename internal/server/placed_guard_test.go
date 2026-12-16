package server

import (
	"errors"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/sandbox/berth/berthtest"
)

// An unproven container lease records no check results and does not finish its run as done, until
// the run's Pilot is proven placed: a probe or a check process is not enough. A failed finish, how
// a runner ends a run whose placement failed, is taken unplaced.
func TestAnUnplacedContainerRunRecordsNoChecksAndIsNotDone(t *testing.T) {
	stage := check.Stage{Name: "test", Run: []string{"true"}, Enforcement: check.Hard}
	withChecks := func(o *Options) {
		o.Checks = func(org, runway string) (check.Config, bool) {
			return check.Config{Org: org, Runway: runway, Stages: []check.Stage{stage}}, true
		}
	}
	f, l := placedFixtureWith(t, withChecks)
	const tree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	pass := api.CheckResult{Stage: "test", Enforcement: check.Hard, Tree: tree, Config: stage.ConfigHash(), Key: stage.Key(tree), Outcome: check.Pass}
	record := func() error {
		return f.client.Call(ctx, api.MethodChRecord, api.ChecksRecordParams{Org: "acme", Runway: "web",
			Runner: "box", Run: "f1#1", Fence: l.Fence, Results: []api.CheckResult{pass}}, &api.ChecksRecorded{})
	}
	done := func() error {
		return (runner.Remote{Client: f.client}).Finish(ctx, "box", "f1#1", l.Fence, runner.Result{Outcome: runner.OutcomeDone})
	}
	refused := func() {
		t.Helper()
		var ae *api.Error
		if err := record(); !errors.As(err, &ae) || ae.Code != api.CodePlacementProof || ae.Data.Field != "run" {
			t.Fatalf("checks.record unplaced: %v", err)
		}
		if err := done(); !errors.Is(err, runner.ErrPlacementProof) {
			t.Fatalf("runner.finish done unplaced: %v", err)
		}
		// The in-process caller of the broker is refused too.
		if err := f.srv.opts.Runs.Finish(ctx, "box", "f1#1", l.Fence, runner.Result{Outcome: runner.OutcomeDone}); !errors.Is(err, runner.ErrPlacementProof) {
			t.Fatalf("Broker.Finish done unplaced: %v", err)
		}
		if evs, err := f.store.ReadStream(ctx, check.Stream("acme"), 0, 10); err != nil || len(evs) != 0 {
			t.Fatalf("results kept unplaced: %d, %v", len(evs), err)
		}
	}
	place := func(process string) {
		t.Helper()
		if _, err := f.client.RunnerPlaced(ctx, api.PlacedParams{Runner: "box", Run: "f1#1", Fence: l.Fence, Process: process,
			Token: berthtest.PlacementToken("acme", process, time.Now(), nil)}); err != nil {
			t.Fatal(err)
		}
	}
	refused()
	place(runner.ProbeName("f1#1"))
	place(runner.ProcessName("f1#1") + "-c1")
	refused()
	place(runner.ProcessName("f1#1"))
	if err := record(); err != nil {
		t.Fatalf("checks.record placed: %v", err)
	}
	if err := done(); err != nil {
		t.Fatalf("runner.finish done placed: %v", err)
	}

	other, l2 := placedFixtureWith(t, withChecks)
	if err := (runner.Remote{Client: other.client}).Finish(ctx, "box", "f1#1", l2.Fence,
		runner.Result{Outcome: runner.OutcomeFailed, Reason: "no placement"}); err != nil {
		t.Fatalf("runner.finish failed unplaced: %v", err)
	}
}
