package daemon

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
	"github.com/ar4mirez/lucy/internal/review"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/supervise"
	"github.com/ar4mirez/lucy/internal/tower"
)

type policyFixture struct {
	t     *testing.T
	dir   string
	store *eventstore.Store
	b     *runner.Broker
	now   time.Time
}

func newPolicyFixture(t *testing.T) *policyFixture {
	t.Helper()
	f := &policyFixture{t: t, dir: t.TempDir(), now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	f.reopen()
	t.Cleanup(func() {
		if err := f.store.Close(); err != nil {
			t.Error(err)
		}
	})
	return f
}

func (f *policyFixture) reopen() {
	f.t.Helper()
	if f.store != nil {
		if err := f.store.Close(); err != nil {
			f.t.Fatal(err)
		}
	}
	reg, err := Registry()
	if err != nil {
		f.t.Fatal(err)
	}
	now := func() time.Time { return f.now }
	st, err := eventstore.Open(context.Background(), filepath.Join(f.dir, "lucy", "lucy.db"),
		eventstore.Options{Registry: reg, Projectors: Projectors(), Now: now, SnapshotDir: filepath.Join(f.dir, "lucy", "state")})
	if err != nil {
		f.t.Fatal(err)
	}
	f.store = st
	f.b = runner.NewBroker(st, now)
}

func policyTask(id string) runner.Task {
	return runner.Task{Run: id, Org: "acme", Project: "web", Flight: id, Generation: 1, Goal: "test the work"}
}

func (f *policyFixture) submit(ids ...string) {
	f.t.Helper()
	for _, id := range ids {
		if err := f.b.Submit(context.Background(), policyTask(id)); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *policyFixture) lease(id string, ttl time.Duration) runner.Lease {
	f.t.Helper()
	l, ok, err := f.b.Lease(context.Background(), id, runner.PlacementHost, "acme", ttl)
	if err != nil || !ok {
		f.t.Fatalf("lease: %t, %v", ok, err)
	}
	return l
}

func (f *policyFixture) run(id string) runner.RunInfo {
	f.t.Helper()
	ri, err := f.b.Run(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return ri
}

func testResources(t *testing.T, settings string) *resourcepolicy.Config {
	t.Helper()
	dir := t.TempDir()
	data := "apiVersion: lucy/v1alpha1\nkind: ResourcePolicy\nmetadata: { name: policy, namespace: machine }\nspec:\n" + settings
	if err := os.WriteFile(filepath.Join(dir, spec.ResourcePolicyFile), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	set, err := spec.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := resourcepolicy.Load(set)
	if err != nil || cfg == nil {
		t.Fatalf("load policy: %v", err)
	}
	return cfg
}

func TestResourcePolicySerializesConcurrentLeases(t *testing.T) {
	for _, tc := range []struct {
		name, settings, reason string
	}{
		{"project", "  defaults: { concurrency: 8 }\n  orgs: { acme: { projects: { web: { concurrency: 1 } } } }", "project_concurrency"},
		{"org", "  orgs: { acme: { limits: { concurrency: 1 }, projects: { web: { concurrency: 8 } } } }", "org_concurrency"},
		{"machine", "  machine: { concurrency: 1 }", "machine_concurrency"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPolicyFixture(t)
			ctx := context.Background()
			cfg := testResources(t, tc.settings)
			f.b.SetResourcePolicy(cfg)
			const runs = 8
			for i := range runs {
				job := policyTask(fmt.Sprintf("r-%d", i))
				if tc.name == "machine" {
					job.Org = fmt.Sprintf("org-%d", i)
				}
				if err := f.b.Submit(ctx, job); err != nil {
					t.Fatal(err)
				}
			}
			results := make(chan runner.Lease, runs)
			var ready sync.WaitGroup
			start := make(chan struct{})
			for i := range runs {
				ready.Go(func() {
					<-start
					org, placement := "acme", runner.PlacementHost
					if tc.name == "machine" {
						org, placement = fmt.Sprintf("org-%d", i), runner.PlacementContainer
					}
					l, ok, err := f.b.Lease(ctx, fmt.Sprintf("worker-%d", i), placement, org, runner.MinTTL)
					if err != nil {
						t.Error(err)
					}
					if ok {
						results <- l
					}
				})
			}
			close(start)
			ready.Wait()
			close(results)
			var leased []runner.Lease
			for result := range results {
				leased = append(leased, result)
			}
			if len(leased) != 1 {
				t.Fatalf("leased %d runs at a limit of one", len(leased))
			}
			rs, err := f.b.Runs(ctx, 0, runs)
			if err != nil || len(rs) != runs {
				t.Fatalf("queue lost entries: %d, %v", len(rs), err)
			}
			var next runner.RunInfo
			for _, r := range rs {
				if r.State == runner.StateQueued {
					if r.ResourceDecision.Reason != tc.reason {
						t.Fatalf("%s had decision %+v", r.Run, r.ResourceDecision)
					}
					if next.Run == "" {
						next = r
					}
				}
			}
			f.reopen()
			f.b.SetResourcePolicy(cfg)
			pl := runner.PlacementHost
			if tc.name == "machine" {
				pl = runner.PlacementContainer
			}
			if _, ok, err := f.b.Lease(ctx, "waiting", pl, next.Org, runner.MinTTL); err != nil || ok {
				t.Fatalf("restart admitted an extra run: %v, %v", ok, err)
			}
			f.now = f.now.Add(runner.MinTTL)
			if n, err := f.b.Expire(ctx); n != 1 || err != nil {
				t.Fatalf("expire = %d, %v", n, err)
			}
			l, ok, err := f.b.Lease(ctx, "waiting", pl, next.Org, runner.MinTTL)
			if err != nil || !ok || l.Run != next.Run {
				t.Fatalf("lease after expiry = %s, %v, %v, want %s", l.Run, ok, err, next.Run)
			}
		})
	}
}

func TestResourceBudgetUsageSurvivesRestartAndResets(t *testing.T) {
	for _, window := range []string{"daily", "weekly"} {
		t.Run(window, func(t *testing.T) {
			f := newPolicyFixture(t)
			ctx := context.Background()
			cfg := testResources(t, fmt.Sprintf("  orgs: { acme: { limits: { %sTokens: 100 } } }", window))
			f.b.SetResourcePolicy(cfg)
			f.submit("first", "next")
			l := f.lease("worker", runner.MinTTL)
			charge := []runner.Event{{Kind: runner.KindUsage, Seq: 1, Tokens: runner.Tokens{Input: 20, Output: 10, CacheRead: 30, CacheWrite: 10}}}
			for range 2 {
				if _, err := f.b.Heartbeat(ctx, l.Runner, l.Run, l.Fence, runner.MinTTL, charge, ""); err != nil {
					t.Fatal(err)
				}
			}
			for _, tier := range []string{"review", "docs", "small"} {
				if _, err := f.store.Append(ctx, supervise.Stream(l.Org), eventstore.AnyVersion, "daemon",
					supervise.Called{Flight: l.Flight, Tier: tier, InputTokens: 5, OutputTokens: 5, Day: supervise.Day(f.now)}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.store.Append(ctx, review.Stream(l.Org), eventstore.AnyVersion, "daemon",
				review.Completed{Run: l.Run, Commit: "test-head", Tokens: 20}); err != nil {
				t.Fatal(err)
			}
			if err := f.b.Finish(ctx, l.Runner, l.Run, l.Fence, runner.Result{Outcome: runner.OutcomeFailed}); err != nil {
				t.Fatal(err)
			}
			f.reopen()
			f.b.SetResourcePolicy(cfg)
			for range 2 {
				if _, ok, err := f.b.Lease(ctx, "worker", runner.PlacementHost, "acme", runner.MinTTL); err != nil || ok {
					t.Fatalf("exhausted budget: %v, %v", ok, err)
				}
			}
			s, err := f.b.Resources(ctx)
			if err != nil || s.Scopes[0].Usage.Daily.Used != 100 || s.Scopes[0].Usage.Weekly.Used != 100 {
				t.Fatalf("status after restart: %+v, %v", s, err)
			}
			decisions, err := f.store.ReadStream(ctx, runner.Stream("acme", "next"), 0, 10)
			if err != nil || len(decisions) != 2 || f.run("next").ResourceDecision.Reason != window+"_budget" {
				t.Fatalf("deferral duplicated or missing: %+v, %v", decisions, err)
			}
			rollover := s.Scopes[0].Usage.Daily.ResetsAt
			if window == "weekly" {
				rollover = s.Scopes[0].Usage.Weekly.ResetsAt
			}
			f.now = rollover
			if got := f.lease("worker", runner.MinTTL); got.Run != "next" {
				t.Fatalf("lease after rollover = %s", got.Run)
			}
		})
	}
}

func TestResourceSessionHandoffSurvivesRestartAndIsBounded(t *testing.T) {
	f := newPolicyFixture(t)
	ctx := context.Background()
	cfg := testResources(t, "  defaults: { maxTurns: 10, maxHandoffs: 1 }")
	f.b.SetResourcePolicy(cfg)
	job := policyTask("flight")
	job.Run = runner.RunID(job.Flight, 1)
	if err := f.b.Submit(ctx, job); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := f.b.LeaseCompatible(ctx, "legacy", runner.PlacementHost, "acme", runner.MinTTL, false, false); ok || err == nil {
		t.Fatalf("legacy runner lease = %v, %v", ok, err)
	}
	l := f.lease("worker", runner.MinTTL)
	outcome := runner.Result{Outcome: runner.OutcomeHandoff, Reason: "turns", Handoff: "Checkpoint committed. Continue with tests."}
	if err := f.b.Finish(ctx, l.Runner, l.Run, l.Fence, outcome); err != nil {
		t.Fatal(err)
	}
	f.reopen()
	f.b.SetResourcePolicy(cfg)
	runtime := runner.Runtime{Broker: f.b}
	got, err := runtime.Poll(ctx, l.Run)
	if err != nil || got.State != tower.PilotHandoff {
		t.Fatalf("run poll = %+v, %v", got, err)
	}
	req := tower.PilotRequest{Flight: job.Flight, Org: job.Org, Project: job.Project, Goal: job.Goal, Generation: 2, Continues: runner.ContinuesHandoff}
	if _, err := runtime.Start(ctx, req); err != nil {
		t.Fatal(err)
	}
	l = f.lease("worker", runner.MinTTL)
	if l.Handoff != outcome.Handoff || !reflect.DeepEqual(l.Policy.Session, cfg.Defaults.Session()) {
		t.Fatalf("successor lease = %+v", l)
	}
	if err := f.b.Finish(ctx, l.Runner, l.Run, l.Fence, outcome); err != nil {
		t.Fatal(err)
	}
	req.Generation++
	id, err := runtime.Start(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := f.b.Lease(ctx, "worker", runner.PlacementHost, "acme", runner.MinTTL); ok || err != nil {
		t.Fatalf("over cap lease = %v, %v", ok, err)
	}
	if ri := f.run(id); ri.State != runner.StateNeedsOwner || ri.Reason != runner.NeedHandoffLimit ||
		ri.ResourceDecision.Reason != runner.NeedHandoffLimit {
		t.Fatalf("outcome at the bound = %+v", ri)
	}
}

// Only a session that a handoff started counts: runs that a refresh, a validation, a loss or a
// review that could not run started are leased however many there are.
func TestResourceHandoffBoundCountsNothingElse(t *testing.T) {
	head := strings.Repeat("a", 40)
	for name, kind := range map[string]runner.Task{
		"refresh":            {Refresh: "lucy/flight-1", Head: head, PullRequest: 3},
		"validation":         {Delivery: tower.DeliveryValidate, Head: head, PullRequest: 3},
		"lost":               {Continues: tower.ContinuesLost},
		"review unavailable": {Continues: runner.NeedReviewUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPolicyFixture(t)
			ctx := context.Background()
			f.b.SetResourcePolicy(testResources(t, "  defaults: { maxTurns: 10, maxHandoffs: 1 }"))
			next := func(generation int, job runner.Task) runner.Lease {
				t.Helper()
				job.Run, job.Org, job.Project, job.Flight = runner.RunID("flight", generation), "acme", "web", "flight"
				job.Generation, job.Goal = generation, "test the work"
				if err := f.b.Submit(ctx, job); err != nil {
					t.Fatal(err)
				}
				return f.lease("worker", runner.MinTTL)
			}
			end := func(l runner.Lease, res runner.Result) {
				t.Helper()
				if err := f.b.Finish(ctx, l.Runner, l.Run, l.Fence, res); err != nil {
					t.Fatal(err)
				}
			}
			end(next(1, runner.Task{}), runner.Result{Outcome: runner.OutcomeLost})
			for generation := 2; generation < 6; generation++ {
				end(next(generation, kind), runner.Result{Outcome: runner.OutcomeLost})
			}
			end(next(6, runner.Task{Continues: tower.ContinuesLost}), runner.Result{Outcome: runner.OutcomeHandoff, Reason: "turns", Handoff: "Continue."})
			next(7, runner.Task{Continues: runner.ContinuesHandoff})
		})
	}
}

func TestResourcePolicyRefusesInvalidStartupAndReload(t *testing.T) {
	dir := shortTempDir(t)
	o := opts(dir)
	if err := os.MkdirAll(o.ResourcesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(o.ResourcesDir, spec.ResourcePolicyFile)
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	write("apiVersion: [")
	if err := Run(ctx, o); err == nil || !strings.Contains(err.Error(), "resource policy") {
		t.Fatalf("invalid startup error = %v", err)
	}
	write(`apiVersion: lucy/v1alpha1
kind: ResourcePolicy
metadata: { namespace: machine, name: policy }
spec:
  machine: { concurrency: 2 }
  orgs: { acme: { limits: { dailyTokens: 300 } } }
`)
	d := startDaemon(t, o)
	c := client.New(d.sock, "test", "0")
	defer c.Close()
	st, err := c.Status(ctx)
	if err != nil || st.Resources == nil || st.Resources.MachineConcurrency != 2 {
		t.Fatalf("loaded status = %+v, %v", st.Resources, err)
	}
	write("apiVersion: [")
	var reload api.ReloadResult
	if err := c.Call(ctx, api.MethodReload, api.NoParams{}, &reload); err != nil || reload.Applied || len(reload.Refused) != 1 {
		t.Fatalf("invalid reload = %+v, %v", reload, err)
	}
	st, err = c.Status(ctx)
	if err != nil || st.Resources == nil || st.Resources.MachineConcurrency != 2 || st.Resources.Scopes[0].Usage.Daily.Limit != 300 {
		t.Fatalf("status after invalid reload = %+v, %v", st.Resources, err)
	}
}

func TestResourceQueueKeepsItsOrderWhenOneProjectIsHeld(t *testing.T) {
	f := newPolicyFixture(t)
	ctx := context.Background()
	f.b.SetResourcePolicy(testResources(t,
		"  defaults: { concurrency: 2 }\n  orgs: { acme: { projects: { web: { concurrency: 1 } } } }"))
	f.submit("old", "older-queued")
	other := policyTask("newer")
	other.Project = "docs"
	if err := f.b.Submit(ctx, other); err != nil {
		t.Fatal(err)
	}
	first := f.lease("one", runner.MinTTL)
	if got := f.lease("two", runner.MinTTL); got.Run != "newer" {
		t.Fatalf("an ineligible project blocked another project: %s", got.Run)
	}
	if err := f.b.Finish(ctx, first.Runner, first.Run, first.Fence, runner.Result{Outcome: runner.OutcomeFailed}); err != nil {
		t.Fatal(err)
	}
	if got := f.lease("three", runner.MinTTL); got.Run != "older-queued" {
		t.Fatalf("oldest deferred run lost its position: %s", got.Run)
	}
}

func TestResourcePacingRecordsAlertsAndRecoveryWithoutARunner(t *testing.T) {
	f := newPolicyFixture(t)
	ctx := context.Background()
	f.now = f.now.Add(12 * time.Hour)
	f.b.SetResourcePolicy(testResources(t, "  orgs: { acme: { limits: { concurrency: 4, dailyTokens: 100 } } }"))
	for _, tokens := range []int64{55, 20} {
		if _, err := f.store.Append(ctx, supervise.Stream("acme"), eventstore.AnyVersion, "daemon",
			supervise.Called{Tier: "small", InputTokens: tokens, Day: supervise.Day(f.now)}); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := f.b.ReconcileResourcePacing(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.now = f.now.Add(12 * time.Hour)
	if err := f.b.ReconcileResourcePacing(ctx); err != nil {
		t.Fatal(err)
	}
	s, err := f.b.Resources(ctx)
	if err != nil || len(s.Decisions) != 3 {
		t.Fatalf("pacing decisions: %+v, %v", s, err)
	}
	cleared, reduced, alert := s.Decisions[0], s.Decisions[1], s.Decisions[2]
	if cleared.Reason != "available" || reduced.Concurrent != 1 ||
		!alert.NonUrgent || alert.Concurrent != 0 || alert.Usage == nil || alert.Usage.Daily.Used != 55 {
		t.Fatalf("pacing did not record the expected stages: %+v", s.Decisions)
	}
}

// A policy that sets no check level leaves the lease's unset, so reviews are reused as without a
// policy, and still records that it admitted the run.
func TestResourceCheckLevelIsLeasedOnlyWhenChosen(t *testing.T) {
	for _, tc := range []struct{ settings, level string }{
		{"  defaults: { concurrency: 2 }", ""},
		{"  defaults: { checksByClass: { docs: light } }", resourcepolicy.Full},
		{"  machine: { checksByClass: { docs: light } }", resourcepolicy.Full},
		{"  orgs: { acme: { projects: { web: { checksByClass: { docs: light } } } } }", resourcepolicy.Full},
		{"  orgs: { acme: { projects: { other: { checksByClass: { docs: light } } } } }", ""},
	} {
		f := newPolicyFixture(t)
		f.b.SetResourcePolicy(testResources(t, tc.settings))
		f.submit("flight")
		l := f.lease("worker", runner.MinTTL)
		if l.Policy.CheckLevel != tc.level || f.run("flight").ResourceDecision.Reason != "admitted" {
			t.Errorf("%s: leased %+v, decision %+v", tc.settings, l.Policy, f.run("flight").ResourceDecision)
		}
	}
}

// Usage is read through an index of the event log: only the org's own usage records count, the
// totals are the same after an upgrade of a store that has none, and the read takes no write lock.
func TestResourceUsageIsTheSameAfterAnUpgrade(t *testing.T) {
	f := newPolicyFixture(t)
	ctx := context.Background()
	for _, org := range []string{"acme", "acme-b", "acme0"} {
		job := policyTask(org + "-flight")
		job.Org = org
		if err := f.b.Submit(ctx, job); err != nil {
			t.Fatal(err)
		}
		l, ok, err := f.b.Lease(ctx, org+"-worker", runner.PlacementContainer, org, runner.MinTTL)
		if err != nil || !ok {
			t.Fatalf("lease: %t, %v", ok, err)
		}
		if _, err := f.b.Heartbeat(ctx, l.Runner, l.Run, l.Fence, runner.MinTTL, []runner.Event{
			{Kind: runner.KindOutput, Seq: 1, Text: "not usage"},
			{Kind: runner.KindUsage, Seq: 2, Tokens: runner.Tokens{Input: 20, Output: 10, CacheRead: 30, CacheWrite: 10}},
		}, ""); err != nil {
			t.Fatal(err)
		}
	}
	read := func() (daily, weekly int64) {
		t.Helper()
		daily, weekly, err := resourcepolicy.ReadUsage(ctx, f.store, "acme", f.now)
		if err != nil {
			t.Fatal(err)
		}
		return daily, weekly
	}
	if d, w := read(); d != 70 || w != 70 {
		t.Fatalf("usage = %d, %d", d, w)
	}
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	f.store = nil
	db, err := sql.Open("sqlite", filepath.Join(f.dir, "lucy", "lucy.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{"DROP INDEX events_usage_window", "DROP INDEX events_recent_resource_decisions", "DELETE FROM schema_migrations WHERE version = 3"} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	f.reopen()
	if d, w := read(); d != 70 || w != 70 {
		t.Fatalf("usage after the upgrade = %d, %d", d, w)
	}
	f.b.SetResourcePolicy(testResources(t, "  orgs: { acme: { limits: { dailyTokens: 100 } } }"))
	if err := f.store.Update(ctx, func(*eventstore.Tx) error {
		short, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		s, err := f.b.Resources(short)
		if err == nil && s.Scopes[0].Usage.Daily.Used != 70 {
			err = fmt.Errorf("usage %+v", s.Scopes[0].Usage)
		}
		return err
	}); err != nil {
		t.Fatalf("status while the store is written: %v", err)
	}
}

func TestFlightsShowAnUnrecognizedRiskLabel(t *testing.T) {
	o := opts(shortTempDir(t))
	writeFlights(t, o, "spec: {}")
	path := filepath.Join(o.ResourcesDir, "ready.yaml")
	doc, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	labelled := strings.Replace(string(doc), "namespace: acme }", "namespace: acme, labels: { risk: securty } }", 1)
	if err := os.WriteFile(path, []byte(labelled), 0o600); err != nil {
		t.Fatal(err)
	}
	c := client.New(startDaemon(t, o).sock, "test", "0")
	defer c.Close()
	var list api.FlightList
	if err := c.Call(context.Background(), api.MethodFlights, api.NoParams{}, &list); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list.Flights, func(f api.FlightInfo) bool { return f.Name == "fix-login" })
	if i < 0 || len(list.Flights[i].Warnings) != 1 || !strings.Contains(list.Flights[i].Warnings[0], `"securty"`) {
		t.Fatalf("listed %+v", list.Flights)
	}
}
