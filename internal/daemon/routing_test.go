package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/bench"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/harness"
	"github.com/ar4mirez/lucy/internal/harness/claudecode"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/tower"
)

const routingRunway = `apiVersion: lucy/v1alpha1
kind: Runway
metadata: {name: web, namespace: acme}
spec:
  routing:
    default: strongest
    settings:
      - {name: strongest, harness: claude-code, model: claude-opus-4-6, effort: high}
      - {name: routine, harness: claude-code, model: claude-sonnet-4-6, effort: low}
    classes:
      docs: {setting: routine, revision: v1}
      design: {setting: routine, revision: v1}
    raiseOnLabels: [wide]
`

func admitRouting(t *testing.T, text string) spec.Result {
	t.Helper()
	docs, err := spec.Decode([]byte(text))
	if err != nil || len(docs) != 1 {
		t.Fatalf("decode: %v", err)
	}
	return spec.Admit(docs[0], spec.Source{})
}

func TestRoutingSpecRefusesInvalidTables(t *testing.T) {
	for _, change := range [][2]string{
		{"default: strongest", "default: routine"},
		{"name: routine", "name: strongest"},
		{"model: claude-sonnet-4-6, effort: low", "model: claude-opus-4-6, effort: high"},
		{"setting: routine", "setting: absent"},
		{"harness: claude-code", "harness: codex"},
		{"effort: low", "effort: xhigh"},
		{"model: claude-sonnet-4-6", "model: sonnet"},
		{"effort: low", "effort: low, version: 2.0.0"},
		{"revision: v1", "revision: v1, proof: true"},
	} {
		if r := admitRouting(t, strings.Replace(routingRunway, change[0], change[1], 1)); r.Valid() {
			t.Errorf("admitted invalid routing change %v", change)
		}
	}
	r := admitRouting(t, routingRunway)
	if !r.Valid() {
		t.Fatalf("valid table refused: %+v", r)
	}
	cfg, err := spec.ReadRouting(*r.Resource)
	if err != nil || cfg.Settings[0].Version != claudecode.Pinned {
		t.Fatalf("default pin: %+v, %v", cfg, err)
	}
}

func routingConfig(t *testing.T, limits string, jobs ...runner.Task) *resourcepolicy.Config {
	t.Helper()
	results := []spec.Result{admitRouting(t, routingRunway)}
	if limits != "" {
		results = append(results, admitRouting(t, "apiVersion: lucy/v1alpha1\nkind: ResourcePolicy\n"+
			"metadata: {name: policy, namespace: machine}\nspec:\n  defaults: "+limits+"\n"))
	}
	for _, job := range jobs {
		label := "{}"
		if _, tagged, ok := strings.Cut(job.Goal, "|"); ok {
			label = tagged
		}
		class := "docs"
		switch job.Flight {
		case "design":
			class = "design"
		case "unclassified":
			class = ""
		}
		data := fmt.Sprintf(`apiVersion: lucy/v1alpha1
kind: Flight
metadata: {name: %s, namespace: acme, labels: %s}
spec:
  runway: web
  goal: test the work
  acceptance: tests pass
  autonomy: owner
  delivery: pull-request
`, job.Flight, label)
		if class != "" {
			data += "  class: " + class + "\n"
		}
		results = append(results, admitRouting(t, data))
	}
	set := spec.Set{Results: results}
	if set.Invalid() != 0 {
		t.Fatalf("invalid test config: %+v", results)
	}
	cfg, err := resourcepolicy.Load(set)
	if err != nil || cfg == nil {
		t.Fatalf("load routing: %v", err)
	}
	return cfg
}

func queueRouting(t *testing.T, f *policyFixture, id, class string) runner.Task {
	t.Helper()
	task := policyTask(id)
	task.Run = runner.RunID(id, 1)
	if _, err := f.store.Append(t.Context(), "task/acme/"+id, eventstore.NoStream, runner.ActorDaemon,
		tower.Dispatched{Org: task.Org, Project: task.Project, Class: class, Goal: task.Goal, Acceptance: "tests pass"}); err != nil {
		t.Fatal(err)
	}
	if err := f.b.Submit(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	return task
}

func syntheticRoutingProof() resourcepolicy.RoutingProof {
	p := resourcepolicy.RoutingProof{
		ClassRevision: "v1", CorpusVersion: resourcepolicy.RoutingCorpus, CorpusPassed: true, BenchPassed: true,
		BenchEvidence: strings.Repeat("a", 64),
		Reference:     harness.Selection{Harness: claudecode.Name, Version: claudecode.Pinned, Model: "claude-opus-4-6", Effort: "high"},
		Candidate:     harness.Selection{Harness: claudecode.Name, Version: claudecode.Pinned, Model: "claude-sonnet-4-6", Effort: "low"},
	}
	for i := range resourcepolicy.RoutingMinTasks {
		p.Trials = append(p.Trials, resourcepolicy.RoutingTrial{ID: fmt.Sprintf("task-%d", i), Digest: fmt.Sprintf("%064x", i+1),
			CandidateCompleted: 3, CandidatePassed: 3, ReferenceCompleted: 3, ReferencePassed: 3})
	}
	return p
}

func recordRoutingProof(t *testing.T, f *policyFixture, p resourcepolicy.RoutingProof, actor string) {
	t.Helper()
	if _, err := f.store.Append(t.Context(), resourcepolicy.RoutingStream("acme", "web", "docs"),
		eventstore.AnyVersion, actor, p); err != nil {
		t.Fatal(err)
	}
}

func fakeRoutingBench(_ context.Context, _ *eventstore.Tx, _, _, _ string) (string, bool, error) {
	return strings.Repeat("a", 64), true, nil
}

func TestRoutingProofRequiresAllCurrentEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(*resourcepolicy.RoutingProof)
		actor      string
	}{
		{"complete", "qualified_class", func(*resourcepolicy.RoutingProof) {}, "daemon"},
		{"missing", "proof_missing", nil, "daemon"},
		{"untrusted", "proof_unreadable", func(*resourcepolicy.RoutingProof) {}, "pilot"},
		{"model", "proof_stale", func(p *resourcepolicy.RoutingProof) { p.Candidate.Model = "claude-opus-4-6" }, "daemon"},
		{"version", "proof_stale", func(p *resourcepolicy.RoutingProof) { p.Candidate.Version = "1.0.0" }, "daemon"},
		{"effort", "proof_stale", func(p *resourcepolicy.RoutingProof) { p.Candidate.Effort = "medium" }, "daemon"},
		{"reference", "proof_stale", func(p *resourcepolicy.RoutingProof) { p.Reference.Effort = "max" }, "daemon"},
		{"class", "proof_stale", func(p *resourcepolicy.RoutingProof) { p.ClassRevision = "v0" }, "daemon"},
		{"corpus version", "proof_stale", func(p *resourcepolicy.RoutingProof) { p.CorpusVersion = "v0" }, "daemon"},
		{"corpus failed", "proof_failed", func(p *resourcepolicy.RoutingProof) { p.CorpusPassed = false }, "daemon"},
		{"bench failed", "proof_failed", func(p *resourcepolicy.RoutingProof) { p.BenchPassed = false }, "daemon"},
		{"bench changed", "proof_stale", func(p *resourcepolicy.RoutingProof) { p.BenchEvidence = strings.Repeat("b", 64) }, "daemon"},
		{"too few tasks", "proof_incomplete", func(p *resourcepolicy.RoutingProof) { p.Trials = p.Trials[:1] }, "daemon"},
		{"duplicate task", "proof_incomplete", func(p *resourcepolicy.RoutingProof) { p.Trials[1] = p.Trials[0] }, "daemon"},
		{"interrupted", "proof_incomplete", func(p *resourcepolicy.RoutingProof) { p.Trials[0].CandidateCompleted = 1 }, "daemon"},
		{"weaker", "proof_failed", func(p *resourcepolicy.RoutingProof) { p.Trials[0].CandidatePassed-- }, "daemon"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPolicyFixture(t)
			task := queueRouting(t, f, "test", "docs")
			f.b.SetResourcePolicy(routingConfig(t, "", task))
			f.b.RoutingBench = fakeRoutingBench
			p := syntheticRoutingProof()
			if tc.change != nil {
				tc.change(&p)
				recordRoutingProof(t, f, p, tc.actor)
			}
			l := f.lease("worker", runner.MinTTL)
			got := l.Policy.Routing
			if got.Reason != tc.want || (got.Setting.Effort == "low") != (tc.want == "qualified_class") ||
				l.Policy.CheckLevel != "" || f.run(l.Run).Policy.Routing != got {
				t.Fatalf("lease = %+v, want %s and unchanged check level", l.Policy, tc.want)
			}
		})
	}
}

func TestRoutingRunsProtectedWorkAtTheStrongestSetting(t *testing.T) {
	for _, label := range []string{"auth", "billing", "credentials", "isolation", "merge-path", "migration", "production-deploy", "push-path", "security", "unknown"} {
		f := newPolicyFixture(t)
		task := queueRouting(t, f, "test", "docs")
		task.Goal += "|{risk/" + label + ": yes}"
		f.b.SetResourcePolicy(routingConfig(t, "", task))
		f.b.RoutingBench = fakeRoutingBench
		recordRoutingProof(t, f, syntheticRoutingProof(), "daemon")
		l := f.lease("worker", runner.MinTTL)
		if r := l.Policy.Routing; r.Setting.Effort != "high" || r.Reason != "protected_work" || l.Policy.CheckLevel != "" {
			t.Fatalf("label %s: %+v", label, l.Policy)
		}
	}
	for _, id := range []string{"design", "unclassified", "wide"} {
		f := newPolicyFixture(t)
		class := id
		if id == "unclassified" {
			class = ""
		}
		if id == "wide" {
			class = "docs"
		}
		task := queueRouting(t, f, id, class)
		if id == "wide" {
			task.Goal += "|{wide: yes}"
		}
		f.b.SetResourcePolicy(routingConfig(t, "", task))
		f.b.RoutingBench = fakeRoutingBench
		recordRoutingProof(t, f, syntheticRoutingProof(), "daemon")
		if l := f.lease("worker", runner.MinTTL); l.Policy.Routing.Setting.Effort != "high" || l.Policy.Routing.Candidate {
			t.Fatalf("unsafe choice for %s: %+v", id, l.Policy)
		}
	}
}

func TestRoutingEscalationAndUsageSurviveRestart(t *testing.T) {
	ctx := t.Context()
	f := newPolicyFixture(t)
	task := queueRouting(t, f, "test", "docs")
	cfg := routingConfig(t, "", task)
	f.b.SetResourcePolicy(cfg)
	f.b.RoutingBench = fakeRoutingBench
	recordRoutingProof(t, f, syntheticRoutingProof(), "daemon")
	if _, ok, err := f.b.LeaseCompatible(ctx, "legacy", runner.PlacementHost, "acme", runner.MinTTL, true, false); ok || !errors.Is(err, runner.ErrInvalid) {
		t.Fatalf("old runner: %t, %v", ok, err)
	}
	one := f.lease("worker", runner.MinTTL)
	if _, err := f.b.Heartbeat(ctx, one.Runner, one.Run, one.Fence, runner.MinTTL, []runner.Event{
		{Seq: 1, Kind: runner.KindUsage, Tokens: runner.Tokens{Input: 12, CacheRead: 8}},
	}, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.b.Finish(ctx, one.Runner, one.Run, one.Fence, runner.Result{
		Outcome: runner.OutcomeNeedsOwner, Need: runner.NeedReview, RoutingRetry: true,
	}); err != nil {
		t.Fatal(err)
	}
	f.reopen()
	f.b.SetResourcePolicy(cfg)
	f.b.RoutingBench = fakeRoutingBench
	runtime := runner.Runtime{Broker: f.b}
	rep, err := runtime.Poll(ctx, one.Run)
	if err != nil || rep.State != tower.PilotEscalated || rep.Need != runner.NeedReview {
		t.Fatalf("escalation after restart: %+v, %v", rep, err)
	}
	if _, err := runtime.Start(ctx, tower.PilotRequest{Org: task.Org, Project: task.Project, Flight: task.Flight,
		Goal: task.Goal, Generation: 2, Continues: rep.Need}); err != nil {
		t.Fatal(err)
	}
	two := f.lease("worker", runner.MinTTL)
	if d := two.Policy.Routing; d.Reason != "escalated" || d.Setting.Effort != "high" || two.Continues != runner.NeedReview {
		t.Fatalf("retry: %+v", two)
	}
	if err := f.b.Finish(ctx, two.Runner, two.Run, two.Fence, runner.Result{
		Outcome: runner.OutcomeNeedsOwner, Need: runner.NeedReview, RoutingRetry: true,
	}); err != nil {
		t.Fatal(err)
	}
	if rep, err := runtime.Poll(ctx, two.Run); err != nil || rep.State != tower.PilotNeedsOwner {
		t.Fatalf("escalation was not bounded: %+v, %v", rep, err)
	}
	if _, err := f.store.Append(ctx, "task/acme/test", eventstore.AnyVersion, "daemon", tower.Takeoff{PR: 17}); err != nil {
		t.Fatal(err)
	}
	usage, err := f.b.RoutingUsage(ctx)
	if err != nil || len(usage) != 2 {
		t.Fatalf("usage: %+v, %v", usage, err)
	}
	if usage[0].Setting.Effort != "high" || usage[0].PullRequests != 1 || usage[0].Unknown != 1 || usage[0].Average != nil {
		t.Fatalf("missing usage was treated as known: %+v", usage[0])
	}
	if usage[1].Setting.Effort != "low" || usage[1].PullRequests != 1 || usage[1].Unknown != 0 ||
		usage[1].Average == nil || *usage[1].Average != 20 || usage[1].Class != "docs" {
		t.Fatalf("cheap work was not attributed: %+v", usage[1])
	}
}

func TestRoutingRegressionLatchesUntilNewProof(t *testing.T) {
	f := newPolicyFixture(t)
	var tasks []runner.Task
	for _, name := range []string{"first", "red", "still-red", "new-proof"} {
		tasks = append(tasks, queueRouting(t, f, name, "docs"))
	}
	f.b.SetResourcePolicy(routingConfig(t, "", tasks...))
	p := syntheticRoutingProof()
	for i := range 3 {
		c := bench.Case{Org: "acme", Runway: "web", Class: "docs", ID: fmt.Sprintf("case-%d", i),

			Head:          strings.Repeat("a", 40),
			Catches:       []bench.Catch{{File: "test.go", Line: 5, Severity: "error", Title: "catch", Blocking: true, Key: "catch"}},
			Adjudications: []bench.Adjudication{{Head: strings.Repeat("a", 40), CatchKey: "catch", ReviewSeq: 1, Finding: 1, Verdict: bench.SameIssue}},
		}
		replay := bench.Replayed{Case: c.ID, Digest: bench.ReplayDigest(c), Engine: bench.Engine, ReviewSeq: 1,
			Findings: []bench.Finding{{File: "test.go", Line: 5, Severity: "blocker", Title: "catch"}}}
		if _, err := f.store.Append(t.Context(), bench.Stream("acme"), eventstore.AnyVersion, "daemon",
			bench.Imported{Case: c, Digest: bench.Digest(c)}, replay); err != nil {
			t.Fatal(err)
		}
	}
	f.b.RoutingBench = routingBenchEvidence
	qualify := func() {
		t.Helper()
		err := f.store.Update(t.Context(), func(tx *eventstore.Tx) error {
			var passed bool
			var err error
			p.BenchEvidence, passed, err = routingBenchEvidence(t.Context(), tx, "acme", "web", "docs")
			if err != nil {
				return err
			}
			if !passed {
				return errors.New("benchmark gate is closed")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		recordRoutingProof(t, f, p, "daemon")
	}
	qualify()
	if l := f.lease("worker", runner.MinTTL); l.Policy.Routing.Reason != "qualified_class" {
		t.Fatal(l.Policy.Routing)
	}
	recordGate := func(min int) {
		t.Helper()
		_, err := bench.RecordGates(t.Context(), f.store, "daemon", map[string]bench.Gate{"acme": {CaughtPercent: 70, MinCaught: min}})
		if err != nil {
			t.Fatal(err)
		}
	}
	recordGate(4)
	if l := f.lease("worker", runner.MinTTL); l.Policy.Routing.Reason != "proof_regressed" {
		t.Fatal(l.Policy.Routing)
	}
	recordGate(3)
	if l := f.lease("worker", runner.MinTTL); l.Policy.Routing.Reason != "proof_regressed" {
		t.Fatal(l.Policy.Routing)
	}
	events, err := f.store.ReadStream(t.Context(), resourcepolicy.RoutingStream("acme", "web", "docs"), 0, 10)
	if err != nil || len(events) != 2 || events[1].Type != "routing.regressed" {
		t.Fatalf("regression log: %+v, %v", events, err)
	}
	qualify()
	if l := f.lease("worker", runner.MinTTL); l.Policy.Routing.Reason != "qualified_class" {
		t.Fatal(l.Policy.Routing)
	}
}

func TestRoutingRespectsPacingAndConcurrentDispatch(t *testing.T) {
	for _, proven := range []bool{false, true} {
		t.Run(fmt.Sprint(proven), func(t *testing.T) {
			f := newPolicyFixture(t)
			f.now = f.now.Add(time.Hour)
			first := queueRouting(t, f, "first", "docs")
			held := queueRouting(t, f, "held", "docs")
			urgent := queueRouting(t, f, "urgent", "docs")
			urgent.Goal += "|{urgency: urgent}"
			f.b.SetResourcePolicy(routingConfig(t, "{dailyTokens: 100, concurrency: 4, paceConcurrency: 1}", first, held, urgent))
			f.b.RoutingBench = fakeRoutingBench
			if proven {
				recordRoutingProof(t, f, syntheticRoutingProof(), "daemon")
			}
			l := f.lease("worker", runner.MinTTL)
			ctx := t.Context()
			if _, err := f.b.Heartbeat(ctx, l.Runner, l.Run, l.Fence, runner.MinTTL, []runner.Event{
				{Seq: 1, Kind: runner.KindUsage, Tokens: runner.Tokens{Input: 70}},
			}, ""); err != nil {
				t.Fatal(err)
			}
			if err := f.b.Finish(ctx, l.Runner, l.Run, l.Fence, runner.Result{Outcome: runner.OutcomeFailed}); err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			results := make(chan runner.Lease, 4)
			for i := range 4 {
				wg.Go(func() {
					l, ok, err := f.b.Lease(ctx, fmt.Sprintf("worker-%d", i), runner.PlacementHost, "acme", runner.MinTTL)
					if err != nil {
						t.Error(err)
					}
					if ok {
						results <- l
					}
				})
			}
			wg.Wait()
			close(results)
			leased := <-results
			if len(results) != 0 || leased.Run != urgent.Run || leased.Policy.Routing.Candidate != proven ||
				f.run(held.Run).ResourceDecision.Reason != "projected_runway" {
				t.Fatalf("paced dispatch: %+v, extra %d, held %+v", leased, len(results), f.run(held.Run).ResourceDecision)
			}
		})
	}
}

func TestRoutedLeaseDropsRemovedPolicyFacts(t *testing.T) {
	f := newPolicyFixture(t)
	first, next := queueRouting(t, f, "first", "docs"), queueRouting(t, f, "next", "docs")
	f.b.SetResourcePolicy(routingConfig(t, "{ concurrency: 1 }", first, next))
	f.lease("one", runner.MinTTL)
	if _, ok, err := f.b.Lease(t.Context(), "two", runner.PlacementHost, "acme", runner.MinTTL); ok || err != nil {
		t.Fatalf("concurrency limit did not hold: %t, %v", ok, err)
	}
	if d := f.run(next.Run).ResourceDecision; d.Reason != "org_concurrency" || d.Capacity == nil {
		t.Fatalf("deferral: %+v", d)
	}
	f.b.SetResourcePolicy(routingConfig(t, "", first, next))
	l := f.lease("two", runner.MinTTL)
	want := resourcepolicy.Decision{Org: "acme", Project: next.Project, Run: next.Run, Reason: "admitted", Routing: l.Policy.Routing}
	if d := f.run(next.Run).ResourceDecision; d != want {
		t.Fatalf("decision = %+v, want %+v", d, want)
	}
}
