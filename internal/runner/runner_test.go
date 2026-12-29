package runner

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
)

// scripted is an Execution whose updates a test feeds.
type scripted struct {
	queue   []Update
	stopped bool
}

func (s *scripted) Poll() Update {
	if len(s.queue) == 0 {
		if s.stopped {
			return Update{Result: &Result{Outcome: OutcomeStopped, Reason: "stopped"}}
		}
		return Update{}
	}
	u := s.queue[0]
	s.queue = s.queue[1:]
	return u
}

func (s *scripted) Stop() { s.stopped = true }

type fakeExecutor struct {
	execs map[string]*scripted
	err   error
}

func (e *fakeExecutor) Start(_ context.Context, l Lease) (Execution, error) {
	if e.err != nil {
		return nil, e.err
	}
	s := &scripted{}
	e.execs[l.Run] = s
	return s, nil
}

func newRunner(t *testing.T, f *fixture, id string, ex Executor, p Protocol) *Runner {
	t.Helper()
	if p == nil {
		p = f.b
	}
	r, err := New(Config{ID: id, Org: "acme", Protocol: p, Executor: ex, Now: f.clock.Now, TTL: 30 * time.Second,
		Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func step(t *testing.T, r *Runner) {
	t.Helper()
	if err := r.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestRunnerStreamsRenewsAndFinishes(t *testing.T) {
	f := open(t)
	ex := &fakeExecutor{execs: map[string]*scripted{}}
	r := newRunner(t, f, "r1", ex, nil)
	step(t, r) // nothing queued: no lease, nothing recorded
	if head, _ := f.store.Head(context.Background()); head != 0 {
		t.Fatalf("an idle runner appended %d events", head)
	}
	f.submit("a#1")
	step(t, r)
	if len(r.Held()) != 1 {
		t.Fatal("the runner did not lease the run")
	}
	s := ex.execs["a#1"]
	lines := make([]Event, MaxBatch+5)
	for i := range lines {
		lines[i] = Event{Kind: KindOutput, Text: "x"}
	}
	s.queue = []Update{{Events: lines}}
	step(t, r) // two heartbeats: a full batch, then the rest
	if ri := f.run("a#1"); ri.Accepted != int64(len(lines)) {
		t.Fatalf("accepted %d, want %d", ri.Accepted, len(lines))
	}

	// No news: no heartbeat until a third of the lease has passed.
	exp := f.run("a#1").Expires
	f.clock.Advance(5 * time.Second)
	step(t, r)
	if got := f.run("a#1").Expires; !got.Equal(exp) {
		t.Fatal("renewed early")
	}
	f.clock.Advance(5 * time.Second)
	step(t, r)
	if got := f.run("a#1").Expires; !got.Equal(f.clock.Now().Add(30 * time.Second)) {
		t.Fatalf("not renewed at a third of its life: expires %v", got)
	}

	s.queue = []Update{{Events: []Event{{Kind: KindAsking, Text: "which base?", Question: "q1"}}}}
	step(t, r)
	if ri := f.run("a#1"); !ri.Asking || ri.Question != "which base?" {
		t.Fatalf("question not recorded: %+v", ri)
	}
	s.queue = []Update{{Events: []Event{{Kind: KindActivity, Text: "edit"}}, Result: &Result{Outcome: OutcomeDone}}}
	step(t, r)
	if ri := f.run("a#1"); ri.State != StateDone || ri.Asking {
		t.Fatalf("finish: %+v", ri)
	}
	if len(r.Held()) != 0 {
		t.Fatal("the runner still holds a finished run")
	}
}

// A runner cut off past its lease is fenced: its late events are refused, its work is stopped
// and it holds nothing under the old fence.
func TestRunnerFenced(t *testing.T) {
	f := open(t)
	ex := &fakeExecutor{execs: map[string]*scripted{}}
	r := newRunner(t, f, "r1", ex, nil)
	f.submit("a#1")
	step(t, r)
	f.clock.Advance(31 * time.Second)
	if n, err := f.b.Expire(context.Background()); n != 1 || err != nil {
		t.Fatalf("expire: %d, %v", n, err)
	}
	ex.execs["a#1"].queue = []Update{{Events: []Event{{Kind: KindOutput, Text: "late"}}, Result: &Result{Outcome: OutcomeDone}}}
	step(t, r)
	if !ex.execs["a#1"].stopped || len(r.Held()) != 0 {
		t.Fatal("a fenced run was not dropped and stopped")
	}
	if ri := f.run("a#1"); ri.State != StateLost || ri.Accepted != 0 || ri.PR != 0 {
		t.Fatalf("late work was recorded: %+v", ri)
	}
}

func TestRunnerStopAndStartFailure(t *testing.T) {
	ctx := context.Background()
	f := open(t)
	ex := &fakeExecutor{execs: map[string]*scripted{}}
	r := newRunner(t, f, "r1", ex, nil)
	f.submit("a#1")
	step(t, r)
	if err := f.b.Stop(ctx, "a#1"); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(10 * time.Second)
	step(t, r) // the heartbeat says stop
	step(t, r) // the work reports stopped
	if ri := f.run("a#1"); ri.State != StateStopped || !ex.execs["a#1"].stopped {
		t.Fatalf("after a stop: %+v", ri)
	}

	ex.err = errors.New("no such program")
	f.submit("b#1")
	step(t, r)
	if ri := f.run("b#1"); ri.State != StateFailed || ri.Reason == "" {
		t.Fatalf("a run that could not start: %+v", ri)
	}
}

// A result the daemon refuses for good ends the run failed and frees its lease: sent again and again
// it would keep the lease renewed for work that is over.
func TestRunnerEndsARunWhoseResultIsRefused(t *testing.T) {
	for name, refused := range map[string]Result{
		"cost out of range":      {Outcome: OutcomeDone, CostMicros: maxCostMicros + 1},
		"push never cleared":     {Outcome: OutcomeDone, Commit: strings.Repeat("a", 40), Branch: "lucy/a-1"},
		"handoff of an open run": {Outcome: OutcomeHandoff, Reason: "turns", Handoff: "Continue."},
		"unknown need":           {Outcome: OutcomeNeedsOwner, Need: "a_newer_need"},
	} {
		t.Run(name, func(t *testing.T) {
			f := open(t)
			ex := &fakeExecutor{execs: map[string]*scripted{}}
			r := newRunner(t, f, "r1", ex, nil)
			f.submit("a#1")
			step(t, r)
			ex.execs["a#1"].queue = []Update{{Result: &refused}}
			step(t, r)
			if ri := f.run("a#1"); ri.State != StateFailed || !strings.Contains(ri.Reason, "refused") || len(r.Held()) != 0 {
				t.Fatalf("run %+v, held %d", ri, len(r.Held()))
			}
		})
	}
	if err := remoteError(api.NewError(api.CodeInvalidParams, "")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a refusal over the API is not recognized: %v", err)
	}
}

// flaky fails every heartbeat after the broker has recorded it, as when the reply is lost.
type flaky struct {
	*Broker
	fail bool
}

func (p *flaky) Heartbeat(ctx context.Context, runner, run string, fence int64, ttl time.Duration, events []Event, acked string) (Beat, error) {
	b, err := p.Broker.Heartbeat(ctx, runner, run, fence, ttl, events, acked)
	if err == nil && p.fail {
		return Beat{}, errors.New("reply lost")
	}
	return b, err
}

// A heartbeat whose reply is lost is resent; the broker records each event once.
func TestRunnerResendsAfterALostReply(t *testing.T) {
	f := open(t)
	ex := &fakeExecutor{execs: map[string]*scripted{}}
	p := &flaky{Broker: f.b}
	r := newRunner(t, f, "r1", ex, p)
	f.submit("a#1")
	step(t, r)
	ex.execs["a#1"].queue = []Update{{Events: []Event{{Kind: KindOutput, Text: "one"}, {Kind: KindOutput, Text: "two"}}}}
	p.fail = true
	if err := r.Step(context.Background()); err == nil {
		t.Fatal("a lost reply was not reported")
	}
	p.fail = false
	ex.execs["a#1"].queue = []Update{{Events: []Event{{Kind: KindOutput, Text: "three"}}, Result: &Result{Outcome: OutcomeDone}}}
	step(t, r)
	if ri := f.run("a#1"); ri.Accepted != 3 || ri.State != StateDone {
		t.Fatalf("after the resend: %+v", ri)
	}
	n := 0
	for _, typ := range f.types("acme", "a#1") {
		if typ == "run.event" {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("%d events recorded, want 3", n)
	}
}

func TestRunnerShutdownReportsLost(t *testing.T) {
	f := open(t)
	ex := &fakeExecutor{execs: map[string]*scripted{}}
	r := newRunner(t, f, "r1", ex, nil)
	f.submit("a#1")
	step(t, r)
	if err := r.Shutdown(context.Background(), time.Second); err != nil {
		t.Fatal(err)
	}
	if ri := f.run("a#1"); ri.State != StateLost || ri.Reason != "the runner shut down" {
		t.Fatalf("after shutdown: %+v", ri)
	}
}

// A draining runner leases nothing more, finishes what it holds and then Run returns nil, with
// nothing reported lost: the runs it never took stay queued for the next runner.
func TestRunnerDrains(t *testing.T) {
	f := open(t)
	ex := &fakeExecutor{execs: map[string]*scripted{}}
	r := newRunner(t, f, "r1", ex, nil)
	f.submit("a#1", "b#1")
	step(t, r)
	r.Drain()
	step(t, r) // a#1 still working: held, and b#1 is not leased
	if held := r.Held(); len(held) != 1 || held[0].Run != "a#1" || r.Drained() || !r.Draining() {
		t.Fatalf("draining runner holds %+v, drained %v", held, r.Drained())
	}
	ex.execs["a#1"].queue = append(ex.execs["a#1"].queue, Update{Result: &Result{Outcome: OutcomeDone}})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.Run(ctx, 10*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil {
		t.Fatal("Run returned only when its context ended, not once drained")
	}
	if a, b := f.run("a#1"), f.run("b#1"); a.State != StateDone || b.State != StateQueued {
		t.Fatalf("after the drain: a %+v, b %+v", a, b)
	}
}

func TestNewRefuses(t *testing.T) {
	f := open(t)
	for name, cfg := range map[string]Config{
		"bad id":        {ID: "R!", Protocol: f.b, Executor: &fakeExecutor{}},
		"no protocol":   {ID: "r1", Executor: &fakeExecutor{}},
		"no executor":   {ID: "r1", Protocol: f.b},
		"bad placement": {ID: "r1", Protocol: f.b, Executor: &fakeExecutor{}, Placement: "moon"},
	} {
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// renewing stands in for a daemon that renews the run's capability on every heartbeat.
type renewing struct {
	*Broker
	n int
}

func (p *renewing) Heartbeat(ctx context.Context, runner, run string, fence int64, ttl time.Duration, events []Event, acked string) (Beat, error) {
	b, err := p.Broker.Heartbeat(ctx, runner, run, fence, ttl, events, acked)
	if err == nil {
		p.n++
		b.Capability = "lcap_made-up-" + strconv.Itoa(p.n)
	}
	return b, err
}

// The runner keeps the newest capability a heartbeat brings, in its held lease.
func TestRunnerKeepsTheNewestCapability(t *testing.T) {
	f := open(t)
	ex := &fakeExecutor{execs: map[string]*scripted{}}
	p := &renewing{Broker: f.b}
	r := newRunner(t, f, "r1", ex, p)
	f.submit("a#1")
	step(t, r)
	for range 2 {
		f.clock.Advance(11 * time.Second)
		step(t, r)
	}
	held := r.Held()
	if len(held) != 1 || p.n == 0 || held[0].Capability != "lcap_made-up-"+strconv.Itoa(p.n) {
		t.Fatalf("held %+v after %d renewals", held, p.n)
	}
}

// Two runner processes placed in acme's container, each with room for two runs, share it: one
// leases a run, and while that run lives neither leases another of acme's, and neither step
// records anything. Once the run ends (its runner draining, so it takes no more), the other runner
// leases the next.
func TestTwoContainerRunnersOfOneOrgShareItsContainer(t *testing.T) {
	ctx := context.Background()
	f := open(t)
	ex := &fakeExecutor{execs: map[string]*scripted{}}
	runners := make([]*Runner, 2)
	for i, id := range []string{"box1", "box2"} {
		r, err := New(Config{ID: id, Org: "acme", Placement: PlacementContainer, MaxRuns: 2, Protocol: f.b, Executor: ex,
			Now: f.clock.Now, TTL: 30 * time.Second, Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		runners[i] = r
	}
	f.submit("a#1", "a#2")
	step(t, runners[0])
	head, err := f.store.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		step(t, runners[1])
		step(t, runners[0])
	}
	if len(runners[0].Held()) != 1 || len(runners[1].Held()) != 0 {
		t.Fatalf("held %d and %d runs; want one run in acme's container", len(runners[0].Held()), len(runners[1].Held()))
	}
	if now, _ := f.store.Head(ctx); now != head {
		t.Fatalf("waiting runners appended %d events", now-head)
	}
	// The fake executor places nothing, so the Pilot's proven placement is recorded here.
	if _, err := f.b.Placed(ctx, "box1", "a#1", runners[0].Held()[0].Fence, ProcessName("a#1"), "c", "2026-12-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	runners[0].Drain()
	ex.execs["a#1"].queue = []Update{{Result: &Result{Outcome: OutcomeDone}}}
	step(t, runners[0])
	if !runners[0].Drained() {
		t.Fatal("box1 still holds a run once a#1 ended")
	}
	step(t, runners[1])
	if h := runners[1].Held(); len(h) != 1 || h[0].Run != "a#2" {
		t.Fatalf("box2 holds %+v once a#1 ended; want a#2", h)
	}
}

// deferring is a Protocol whose leases come as the daemon leases a run placed in a container: with
// no goal, deferred until the run's placement is proven.
type deferring struct{ Protocol }

func (d deferring) Lease(ctx context.Context, runner string, placement Placement, org string, ttl time.Duration) (Lease, bool, error) {
	l, ok, err := d.Protocol.Lease(ctx, runner, placement, org, ttl)
	l.Deferred, l.Goal = true, ""
	return l, ok, err
}

// placingExecutor is an Executor that proves a deferred lease's placement, or fails to, and records
// the leases it was asked to start.
type placingExecutor struct {
	fakeExecutor
	err     error
	placed  []string
	started []Lease
}

func (e *placingExecutor) Place(_ context.Context, l Lease) (Lease, error) {
	e.placed = append(e.placed, l.Run)
	if e.err != nil {
		return l, e.err
	}
	l.Deferred, l.Goal = false, "the goal"
	return l, nil
}

func (e *placingExecutor) Start(ctx context.Context, l Lease) (Execution, error) {
	e.started = append(e.started, l)
	return e.fakeExecutor.Start(ctx, l)
}

// A run leased with no goal is placed before anything starts: the executor proves its placement,
// and the work starts only with the goal that then comes. A run whose placement cannot be proven
// is finished as failed without starting, as is one the executor cannot place at all.
func TestARunLeasedWithNoGoalIsPlacedBeforeItStarts(t *testing.T) {
	f := open(t)
	ex := &placingExecutor{fakeExecutor: fakeExecutor{execs: map[string]*scripted{}}}
	r := newRunner(t, f, "r1", ex, deferring{f.b})
	f.submit("a#1")
	step(t, r)
	if len(ex.placed) != 1 || len(ex.started) != 1 || ex.started[0].Goal != "the goal" || ex.started[0].Deferred {
		t.Fatalf("placed %v, started %+v", ex.placed, ex.started)
	}

	ex.err = errors.New("the probe was refused")
	f.submit("b#1")
	r1b := newRunner(t, f, "r1b", ex, deferring{f.b})
	step(t, r1b)
	if ri := f.run("b#1"); ri.State != StateFailed || !strings.Contains(ri.Reason, "could not prove the run's placement: the probe was refused") || len(ex.started) != 1 {
		t.Fatalf("a run whose placement was not proven: %+v, started %d", ri, len(ex.started))
	}

	plain := &fakeExecutor{execs: map[string]*scripted{}}
	r2 := newRunner(t, f, "r2", plain, deferring{f.b})
	f.submit("c#1")
	step(t, r2)
	if ri := f.run("c#1"); ri.State != StateFailed || len(plain.execs) != 0 {
		t.Fatalf("a deferred run for an executor that places none: %+v, started %d", ri, len(plain.execs))
	}
}
