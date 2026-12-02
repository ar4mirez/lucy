package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/tower"
)

// A research run (a scout's, LUCY-SPEC-012) carries its delivery from submit to lease, runs as a
// researcher, and finishes with its report and nothing else: no push, no pull request. A ship run
// never reports one.
func TestResearchRunsReport(t *testing.T) {
	ctx := context.Background()
	f := open(t)
	if err := f.b.Submit(ctx, Task{Run: "a#1", Org: "acme", Project: "web", Flight: "a", Generation: 1, Goal: "g", Delivery: "email"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an unknown delivery: %v, want ErrInvalid", err)
	}
	for _, task := range []Task{
		{Run: "scout#1", Org: "acme", Project: "web", Flight: "scout", Generation: 1, Goal: "why?", Delivery: tower.DeliveryReport},
		{Run: "ship#1", Org: "acme", Project: "web", Flight: "ship", Generation: 1, Goal: "fix it", Delivery: tower.DeliveryPullRequest},
	} {
		if err := f.b.Submit(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	scout, ship := f.lease("r1", 0), f.lease("r2", 0)
	if scout.Run != "scout#1" || !scout.Research() || scout.Role() != policy.RoleResearcher || ship.Research() || ship.Role() != policy.RoleWorker {
		t.Fatalf("leases %+v and %+v, want the scout's to name its report delivery and a researcher", scout.Task, ship.Task)
	}
	// A prompted write is the researcher's: only a ship worker changes a project.
	for _, c := range []struct {
		l    Lease
		want policy.Outcome
	}{{scout, policy.Denied}, {ship, policy.Cleared}} {
		perm, err := f.b.Permit(ctx, c.l.Runner, c.l.Run, c.l.Fence, PermitRequest{Tool: "Edit", Kind: policy.KindWrite, Resource: "/w/a.go"})
		if err != nil || perm.Outcome != c.want {
			t.Fatalf("%s's write: %+v, %v; want %s", c.l.Run, perm, err, c.want)
		}
	}
	report := "the cache key misses the lockfile\n\x1b[31mtext a Pilot wrote\x1b[0m"
	for _, bad := range []struct {
		run string
		res Result
	}{
		{"ship#1", Result{Outcome: OutcomeDone, Report: report}},                                         // a ship run delivers a push
		{"scout#1", Result{Outcome: OutcomeFailed, Reason: "x", Report: report}},                         // only a done run reports
		{"scout#1", Result{Outcome: OutcomeDone, Report: strings.Repeat("x", tower.MaxReportBytes+1)}},   // over the cap
		{"scout#1", Result{Outcome: OutcomeDone, Commit: "abc", Branch: "lucy/scout-1", Report: report}}, // never cleared to push
	} {
		l := scout
		if bad.run == ship.Run {
			l = ship
		}
		if err := f.b.Finish(ctx, l.Runner, l.Run, l.Fence, bad.res); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s finishing %+v: %v, want ErrInvalid", bad.run, bad.res, err)
		}
	}
	if err := f.b.Finish(ctx, scout.Runner, scout.Run, scout.Fence, Result{Outcome: OutcomeDone, Report: report}); err != nil {
		t.Fatal(err)
	}
	rt := Runtime{Broker: f.b}
	rep, err := rt.Poll(ctx, scout.Run)
	if err != nil || rep.State != tower.PilotDone || rep.Report != report || rep.Branch != "" || rep.PR != 0 {
		t.Fatalf("the scout's run as the Tower sees it: %+v, %v; want done with its report as it was written", rep, err)
	}
	f.reopen() // the report is in the log, not only in memory
	if ri := f.run("scout#1"); ri.Report != report || ri.Delivery != tower.DeliveryReport {
		t.Fatalf("after a restart: %+v", ri)
	}
	// A research run done without a report is a failed Pilot, not a delivery.
	if err := f.b.Submit(ctx, Task{Run: "mute#1", Org: "acme", Project: "web", Flight: "mute", Generation: 1, Goal: "g", Delivery: tower.DeliveryReport}); err != nil {
		t.Fatal(err)
	}
	mute := f.lease("r1", 0)
	if err := f.b.Finish(ctx, mute.Runner, mute.Run, mute.Fence, Result{Outcome: OutcomeDone}); err != nil {
		t.Fatal(err)
	}
	if rep, err := (Runtime{Broker: f.b}).Poll(ctx, mute.Run); err != nil || rep.State != tower.PilotFailed {
		t.Fatalf("a research run done without a report: %+v, %v; want a failed Pilot", rep, err)
	}
}

// A research run's Pilot is a researcher: lucy check, the review and the push gate never run for
// it, whatever the runner is configured with, and its final text is its report.
func TestResearchRunIsNeverCheckedOrPushed(t *testing.T) {
	pf := newProc(t)
	var argv []string
	pf.ex.Harness = recordArgs{got: &argv}
	harnessLogin(t, pf.root)
	counter := filepath.Join(t.TempDir(), "runs")
	pusher := &fakePusher{cleared: true, branch: "lucy/f1-2"}
	pf.ex.Checks, pf.ex.Pusher = &fakeChecks{counter: counter, passAfter: 1}, pusher
	l := procLease("harness - " + transcript(t, "done"))
	l.Delivery = tower.DeliveryReport
	x, err := pf.ex.Start(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	lines, res := drain(t, x)
	if want := (Result{Outcome: OutcomeDone, Report: "Opened the pull request.\nlucy:pr=42", CostMicros: 41200}); res != want {
		t.Fatalf("result %+v, want %+v; events %q", res, want, lines)
	}
	if _, err := os.Stat(counter); !errors.Is(err, os.ErrNotExist) || len(pusher.asked) != 0 {
		t.Fatalf("a research run was checked (%v) or asked the push gate (%v)", err, pusher.asked)
	}
	i := slices.Index(argv, "--append-system-prompt")
	if i < 0 || i+1 >= len(argv) || !strings.Contains(argv[i+1], "# lucy researcher") || strings.Contains(argv[i+1], "# lucy ship worker") {
		t.Errorf("the system prompt is not the researcher's (LUCY-SPEC-015): %q", argv)
	}
}
