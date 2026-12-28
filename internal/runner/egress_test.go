//go:build unix

package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth"
	"github.com/ar4mirez/lucy/internal/sandbox/berth/berthtest"
	"github.com/ar4mirez/lucy/internal/tower"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// egressContainer is fakeContainer with a provider that narrows the container's network for a
// run (sandbox.Egress), recording each call in order with the processes started and stopped.
type egressContainer struct {
	*fakeContainer
	mu       sync.Mutex
	lifting  chan struct{}       // when set, told that a lift was asked for
	hold     chan struct{}       // a lift told to lifting waits for it to close
	calls    []string            // "narrow <holder> <hosts>", "lift <holder>", "start <name>", "stop <name>"
	narrowed map[string][]string // org -> the hosts its container reaches now; absent: the org's allowlist
	fail     error               // what NarrowEgress answers, after it narrowed
}

func (e *egressContainer) NarrowEgress(_ context.Context, org, holder string, hosts []string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, "narrow "+holder+" "+strings.Join(hosts, ","))
	if errors.Is(e.fail, sandbox.ErrUnsupported) {
		return e.fail
	}
	if e.narrowed == nil {
		e.narrowed = map[string][]string{}
	}
	e.narrowed[org] = slices.Clone(hosts)
	return e.fail
}

func TestEgressHolderUsesTheWholeRunIdentity(t *testing.T) {
	prefix := strings.Repeat("long-flight-", 20)
	valid := regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	first := egressHolder("acme", prefix+"#1")
	second := egressHolder("acme", prefix+"#2")
	if !valid.MatchString(first) || !valid.MatchString(second) || first == second ||
		first == egressHolder("other", prefix+"#1") || first != egressHolder("acme", prefix+"#1") {
		t.Fatalf("invalid or shared holders: %q, %q", first, second)
	}
}

func (e *egressContainer) LiftEgress(_ context.Context, org, holder string) error {
	if e.lifting != nil {
		e.lifting <- struct{}{}
		<-e.hold
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, "lift "+holder)
	delete(e.narrowed, org)
	return nil
}

func (e *egressContainer) StartProcess(ctx context.Context, org, name string, spec sandbox.ProcessSpec) (sandbox.Process, error) {
	e.mu.Lock()
	e.calls = append(e.calls, "start "+name)
	e.mu.Unlock()
	return e.fakeContainer.StartProcess(ctx, org, name, spec)
}

func (e *egressContainer) StopProcess(ctx context.Context, org, name string) (sandbox.Process, error) {
	e.mu.Lock()
	e.calls = append(e.calls, "stop "+name)
	e.mu.Unlock()
	return e.fakeContainer.StopProcess(ctx, org, name)
}

func (e *egressContainer) record() ([]string, map[string][]string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.calls), e.narrowed
}

// egressFixture runs acme/web in a container whose provider narrows, its Runway naming hosts as
// its spec.egress; nil hosts is a Runway that names no spec.egress at all.
func egressFixture(t *testing.T, hosts []string) (procFixture, *egressContainer) {
	t.Helper()
	pf, fc := containerFixture(t, nil)
	ec := &egressContainer{fakeContainer: fc}
	pf.ex.Container.Provider = ec
	pf.ex.Container.Egress = func(org, project string) ([]string, bool, error) {
		if org != "acme" || project != "web" {
			return nil, false, errors.New("no such Runway")
		}
		return hosts, hosts != nil, nil
	}
	return pf, ec
}

// A run's Pilot starts only once its org's container is narrowed to the run's egress set, the
// Runway's package registries, and the narrowing is lifted when the run ends, after its process is
// removed and before the container is free for the org's next run. The run's record says so.
func TestAContainerRunReachesOnlyItsEgressSet(t *testing.T) {
	pf, ec := egressFixture(t, []string{"proxy.golang.org", "*.npmjs.org", "@python"})
	x, err := pf.ex.Start(context.Background(), procLease("harness - "+transcript(t, "done")))
	if err != nil {
		t.Fatal(err)
	}
	lines, res := drain(t, x)
	if res.Outcome != OutcomeDone {
		t.Fatalf("result %+v; events %q", res, lines)
	}
	name := ProcessName("f1#2")
	calls, narrowed := ec.record()
	holder := egressHolder("acme", "f1#2")
	want := []string{"narrow " + holder + " proxy.golang.org,*.npmjs.org,@python", "start " + name, "stop " + name, "lift " + holder}
	if !slices.Equal(calls, want) {
		t.Fatalf("calls %q, want %q", calls, want)
	}
	if len(narrowed) != 0 {
		t.Fatalf("the container is still narrowed after the run: %v", narrowed)
	}
	if !slices.ContainsFunc(lines, func(l string) bool {
		return strings.Contains(l, "reaches only the run's egress set: proxy.golang.org, *.npmjs.org, @python (each name includes every name under it)")
	}) {
		t.Fatalf("the run's record does not say what its container reaches: %q", lines)
	}
}

// A Runway that names no egress set, as every Runway written before spec.egress, is not narrowed:
// its runs keep the org's whole allowlist, so the package downloads its checks need still work, and
// the run's record says so. With RequireEgress the run is refused instead, before anything starts.
func TestARunwayWithoutAnEgressSetIsNotNarrowed(t *testing.T) {
	pf, ec := egressFixture(t, nil)
	x, err := pf.ex.Start(context.Background(), procLease("harness - "+transcript(t, "done")))
	if err != nil {
		t.Fatal(err)
	}
	lines, res := drain(t, x)
	calls, narrowed := ec.record()
	if res.Outcome != OutcomeDone || slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "narrow ") }) || len(narrowed) != 0 ||
		!slices.ContainsFunc(lines, func(l string) bool {
			return strings.Contains(l, "uses its existing firewall during this run: Runway acme/web names no spec.egress")
		}) {
		t.Fatalf("result %+v; calls %q; events %q", res, calls, lines)
	}

	pf.ex.Container.RequireEgress = true
	before := len(calls)
	next := procLease("harness - " + transcript(t, "done"))
	next.Run = "f2#1"
	if _, err := pf.ex.Start(context.Background(), next); !errors.Is(err, ErrNoEgressSet) {
		t.Fatalf("a run that must be narrowed: %v, want ErrNoEgressSet", err)
	}
	if calls, _ := ec.record(); len(calls) != before {
		t.Fatalf("a refused run reached the provider: %q", calls[before:])
	}
}

// A Runway that names an empty egress set (`egress: []`) leaves its runs no outbound network.
func TestAnEmptyEgressSetReachesNoHost(t *testing.T) {
	pf, ec := egressFixture(t, []string{})
	x, err := pf.ex.Start(context.Background(), procLease("harness - "+transcript(t, "done")))
	if err != nil {
		t.Fatal(err)
	}
	lines, res := drain(t, x)
	calls, _ := ec.record()
	if res.Outcome != OutcomeDone || len(calls) == 0 || calls[0] != "narrow "+egressHolder("acme", "f1#2")+" " ||
		!slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "reaches only the run's egress set: no host") }) {
		t.Fatalf("result %+v; calls %q; events %q", res, calls, lines)
	}
}

// A provider that cannot narrow a container's network (berth, so far) leaves the run on the org's
// existing firewall, and the run's record says so; with RequireEgress the run is refused instead,
// before anything starts in the container, which stays free for the org's next run.
func TestAContainerThatCannotBeNarrowed(t *testing.T) {
	pf, fc := containerFixture(t, nil)
	pf.ex.Container.Egress = func(string, string) ([]string, bool, error) { return []string{"proxy.golang.org"}, true, nil }
	x, err := pf.ex.Start(context.Background(), procLease("harness - "+transcript(t, "done")))
	if err != nil {
		t.Fatal(err)
	}
	lines, res := drain(t, x)
	if res.Outcome != OutcomeDone || !slices.ContainsFunc(lines, func(l string) bool {
		return strings.Contains(l, "uses its existing firewall during this run, not the run's egress set (proxy.golang.org)")
	}) {
		t.Fatalf("result %+v; events %q", res, lines)
	}

	pf.ex.Container.RequireEgress = true
	started := len(fc.started)
	next := procLease("harness - " + transcript(t, "done"))
	next.Run = "f2#1"
	if _, err := pf.ex.Start(context.Background(), next); !errors.Is(err, ErrEgressUnavailable) {
		t.Fatalf("a run that must be narrowed: %v, want ErrEgressUnavailable", err)
	}
	if len(fc.started) != started {
		t.Fatalf("a refused run started %d processes", len(fc.started)-started)
	}
	pf.ex.Container.RequireEgress = false
	if x, err = pf.ex.Start(context.Background(), next); err != nil {
		t.Fatalf("the container was not freed by the refused run: %v", err)
	}
	drain(t, x)
}

// A provider that answers it does not offer narrowing counts as one that cannot; one that fails
// otherwise refuses the run, lifting what it may have narrowed, and starts nothing.
func TestANarrowingThatFails(t *testing.T) {
	pf, ec := egressFixture(t, []string{"proxy.golang.org"})
	ec.fail = sandbox.ErrUnsupported
	x, err := pf.ex.Start(context.Background(), procLease("harness - "+transcript(t, "done")))
	if err != nil {
		t.Fatal(err)
	}
	lines, res := drain(t, x)
	if res.Outcome != OutcomeDone || !slices.ContainsFunc(lines, func(l string) bool {
		return strings.Contains(l, "uses its existing firewall during this run, not the run's egress set")
	}) {
		t.Fatalf("result %+v; events %q", res, lines)
	}

	ec.mu.Lock()
	ec.fail, ec.calls = sandbox.ErrUnavailable, nil
	ec.mu.Unlock()
	next := procLease("harness - " + transcript(t, "done"))
	next.Run = "f2#1"
	if _, err := pf.ex.Start(context.Background(), next); !errors.Is(err, sandbox.ErrUnavailable) || !strings.Contains(err.Error(), "could not be narrowed") {
		t.Fatalf("a failed narrowing: %v", err)
	}
	name := egressHolder("acme", "f2#1")
	if calls, narrowed := ec.record(); !slices.Equal(calls, []string{"narrow " + name + " proxy.golang.org", "lift " + name}) || len(narrowed) != 0 {
		t.Fatalf("calls %q, narrowed %v", calls, narrowed)
	}
}

type berthEgressContainer struct {
	*fakeContainer
	sandbox.Egress
}

func TestBerthEgressFallback(t *testing.T) {
	for _, tc := range []struct {
		name      string
		configure func(*berthtest.Server)
		legacy    bool
	}{
		{"old server", func(f *berthtest.Server) { f.SetRunning("acme", true) }, true},
		{"old image", func(f *berthtest.Server) { f.SetEgress("acme", false) }, true},
		{"unknown org", func(f *berthtest.Server) { f.SetEgress("acme", true) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			org := "acme"
			if tc.name == "unknown org" {
				org = "different"
			}
			f := berthtest.Start(t, org)
			f.SetRunning(org, true)
			tc.configure(f)
			c, err := berth.New(berth.Options{Socket: f.Socket})
			if err != nil {
				t.Fatal(err)
			}
			pf, fc := containerFixture(t, nil)
			placement := pf.ex.Container
			placement.Provider = &berthEgressContainer{fakeContainer: fc, Egress: c}
			placement.Egress = func(string, string) ([]string, bool, error) { return []string{"proxy.golang.org"}, true, nil }
			l := procLease("harness - " + transcript(t, "done"))
			x, err := pf.ex.Start(t.Context(), l)
			if !tc.legacy {
				if !errors.Is(err, sandbox.ErrNotFound) || len(fc.started) != 0 {
					t.Fatalf("unknown org: %v; processes: %v", err, fc.started)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			lines, result := drain(t, x)
			if result.Outcome != OutcomeDone || !slices.ContainsFunc(lines, func(line string) bool {
				return strings.Contains(line, "uses its existing firewall during this run, not the run's egress set")
			}) {
				t.Fatalf("fallback: %+v; events %q", result, lines)
			}
			placement.RequireEgress = true
			l.Run = "f2#1"
			if _, err := pf.ex.Start(t.Context(), l); !errors.Is(err, ErrEgressUnavailable) || len(fc.started) != 1 {
				t.Fatalf("required egress: %v; processes: %v", err, fc.started)
			}
		})
	}
}

func TestExpiredLeaseDoesNotRequestEgress(t *testing.T) {
	pf, ec := egressFixture(t, []string{"proxy.golang.org"})
	l := procLease("harness - " + transcript(t, "done"))
	l.Expires = time.Now().Add(-time.Second)
	if _, err := pf.ex.Start(t.Context(), l); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected expired lease error, got %v", err)
	}
	if calls, _ := ec.record(); len(calls) != 0 {
		t.Fatalf("expired lease reached the provider: %q", calls)
	}
}

// An egress set that is not one, or a Runway whose set cannot be read, refuses the run.
func TestABadEgressSetRefusesTheRun(t *testing.T) {
	for name, hosts := range map[string][]string{
		"a URL":        {"https://proxy.golang.org"},
		"upper case":   {"Proxy.golang.org"},
		"a bare label": {"localhost"},
		"twice":        {"proxy.golang.org", "proxy.golang.org"},
		"an address":   {"10.0.0.1"},
	} {
		t.Run(name, func(t *testing.T) {
			pf, ec := egressFixture(t, hosts)
			if _, err := pf.ex.Start(context.Background(), procLease("harness - "+transcript(t, "done"))); err == nil || !strings.Contains(err.Error(), "egress set of Runway acme/web") {
				t.Fatalf("hosts %q: %v", hosts, err)
			}
			if calls, _ := ec.record(); len(calls) != 0 {
				t.Fatalf("hosts %q reached the provider: %q", hosts, calls)
			}
		})
	}
}

// A validation run's checks run the work's code in the org's container: it is narrowed to the
// run's egress set too, from before its checks until the run ends.
func TestAValidationRunIsNarrowedToItsEgressSet(t *testing.T) {
	pf, ec := egressFixture(t, []string{"proxy.golang.org"})
	pe := &processExecution{dir: t.TempDir()}
	l := procLease("validate")
	if err := pf.ex.containStages(t.Context(), pe, l, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	name := egressHolder(l.Org, l.Run)
	if calls, narrowed := ec.record(); !slices.Equal(calls, []string{"narrow " + name + " proxy.golang.org"}) || !slices.Equal(narrowed["acme"], []string{"proxy.golang.org"}) {
		t.Fatalf("calls %q, narrowed %v", calls, narrowed)
	}
	pf.ex.Container.release(l.Org, l.Run)
	if calls, narrowed := ec.record(); calls[len(calls)-1] != "lift "+name || len(narrowed) != 0 {
		t.Fatalf("calls %q, narrowed %v", calls, narrowed)
	}
}

// A runner that reads no Runway for the run, as one started with --berth-socket and without the
// daemon's --resources, does not narrow it and does not refuse it either: the run starts on the
// org's whole allowlist and its record says so. With RequireEgress it is refused, before anything
// starts. Any other failure to read the set still refuses the run.
func TestARunWithoutARunwayIsNotNarrowed(t *testing.T) {
	pf, fc := containerFixture(t, nil)
	pf.ex.Container.Egress = func(org, project string) ([]string, bool, error) {
		return nil, false, fmt.Errorf("%w: no Runway %s/%s", ErrNoRunway, org, project)
	}
	x, err := pf.ex.Start(context.Background(), procLease("harness - "+transcript(t, "done")))
	if err != nil {
		t.Fatalf("a run without a Runway was refused: %v", err)
	}
	lines, res := drain(t, x)
	if res.Outcome != OutcomeDone || !slices.ContainsFunc(lines, func(l string) bool {
		return strings.Contains(l, "uses its existing firewall during this run: the runner reads no Runway acme/web")
	}) {
		t.Fatalf("result %+v; events %q", res, lines)
	}

	pf.ex.Container.RequireEgress = true
	started := len(fc.started)
	next := procLease("harness - " + transcript(t, "done"))
	next.Run = "f2#1"
	if _, err := pf.ex.Start(context.Background(), next); !errors.Is(err, ErrNoEgressSet) || !errors.Is(err, ErrNoRunway) {
		t.Fatalf("a run that must be narrowed: %v, want ErrNoEgressSet", err)
	}
	if len(fc.started) != started {
		t.Fatalf("a refused run started %d processes", len(fc.started)-started)
	}

	pf.ex.Container.RequireEgress = false
	pf.ex.Container.Egress = func(string, string) ([]string, bool, error) { return nil, false, errors.New("unreadable resources") }
	next.Run = "f3#1"
	if _, err := pf.ex.Start(context.Background(), next); err == nil || !strings.Contains(err.Error(), "unreadable resources") {
		t.Fatalf("a set that cannot be read: %v, want the run refused", err)
	}
}

// leaseQueue is a Protocol that leases its queued runs in order and records what became of each.
type leaseQueue struct {
	now      func() time.Time
	queued   []Lease
	beats    int
	fenced   bool
	ready    bool // heartbeats report the run's worktree ready
	finished map[string]Result
}

func (q *leaseQueue) Queued(context.Context, Placement, string) (int, error) {
	return len(q.queued), nil
}

func (q *leaseQueue) Lease(context.Context, string, Placement, string, time.Duration) (Lease, bool, error) {
	l := q.queued[0]
	q.queued = q.queued[1:]
	return l, true, nil
}

func (q *leaseQueue) Heartbeat(_ context.Context, _, _ string, _ int64, ttl time.Duration, events []Event, _ string) (Beat, error) {
	if q.fenced {
		return Beat{}, ErrFenced
	}
	q.beats++
	b := Beat{Expires: q.now().Add(ttl)}
	if q.ready {
		b.Expires, b.WorktreeState = time.Now().Add(500*time.Millisecond), WorktreeReady
	}
	if len(events) > 0 {
		b.Accepted = events[len(events)-1].Seq
	}
	return b, nil
}

func (q *leaseQueue) Finish(_ context.Context, _, run string, _ int64, res Result) error {
	q.finished[run] = res
	return nil
}

// stagesFixture is a runner whose container narrows and whose lifts wait for ec.hold, with a
// validation run and a review-only run ready to lease.
func stagesFixture(t *testing.T) (pf procFixture, ec *egressContainer, q *leaseQueue, r *Runner, clk *clock, validate, review Lease) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	pf, ec = egressFixture(t, []string{"proxy.golang.org"})
	ec.lifting, ec.hold = make(chan struct{}, 8), make(chan struct{})
	pf.ex.Checks, pf.ex.Prover = &fakeChecks{none: true}, &fakeProver{cleared: true}
	pf.ex.Reviewer, pf.ex.Pusher = &fakeReviewer{answers: []Review{clean}}, &fakePusher{}
	wt := t.TempDir()
	gitIn(t, wt, "init", "--quiet")
	gitIn(t, wt, "commit", "--quiet", "--allow-empty", "-m", "the work")
	head := gitIn(t, wt, "rev-parse", "HEAD")
	gitIn(t, wt, "update-ref", worktree.ResumeRef(resumeBranch), head)
	validate = procLease("validate")
	validate.Run, validate.Delivery, validate.Head, validate.PullRequest, validate.Worktree = "v#1", tower.DeliveryValidate, head, 7, wt
	review = procLease("fix the build")
	review.Run, review.Worktree, review.Branch, review.Continues = "r#2", wt, resumeBranch, NeedReviewUnavailable
	clk = newClock()
	q = &leaseQueue{now: clk.Now, finished: map[string]Result{}}
	r, err := New(Config{ID: "r1", Org: "acme", Protocol: q, Executor: pf.ex, Now: clk.Now, TTL: 30 * time.Second, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	return pf, ec, q, r, clk, validate, review
}

func awaitLift(t *testing.T, ec *egressContainer) {
	t.Helper()
	select {
	case <-ec.lifting:
	case <-time.After(20 * time.Second):
		t.Fatal("no lift was asked for")
	}
}

// A run that starts no Pilot is over only once its narrowing is lifted: until then its lease is
// renewed, the runner has not drained and the org's next run is not leased, which then starts
// rather than fails on a busy container.
func TestASlowLiftHoldsTheRunsResult(t *testing.T) {
	for _, kind := range []string{"validation", "review only"} {
		t.Run(kind, func(t *testing.T) {
			_, ec, q, r, clk, first, next := stagesFixture(t)
			want := map[string]Outcome{"v#1": OutcomeDone, "r#2": OutcomeNeedsOwner} // the push gate clears nothing
			if kind == "review only" {
				first, next = next, first
			}
			q.queued = []Lease{first, next}
			step(t, r)
			awaitLift(t, ec)
			for range 5 {
				beats := q.beats
				clk.Advance(10 * time.Second)
				step(t, r)
				time.Sleep(10 * time.Millisecond)
				if held := r.Held(); len(q.finished) != 0 || len(held) != 1 || held[0].Run != first.Run || q.beats == beats || len(q.queued) != 1 {
					t.Fatalf("while the lift is going on: finished %v, held %+v, %d beats, %d queued", q.finished, held, q.beats, len(q.queued))
				}
			}
			close(ec.hold)
			for deadline := time.Now().Add(20 * time.Second); len(q.finished) < 2 && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
				step(t, r)
			}
			for run, outcome := range want {
				if q.finished[run].Outcome != outcome {
					t.Errorf("run %s: %+v, want %s", run, q.finished[run], outcome)
				}
			}
		})
	}
}

// A run the runner was fenced from still holds the container while its narrowing is lifted: the
// runner leases nothing for the org and has not drained until the lift has ended.
func TestADroppedRunsLiftDelaysTheDrain(t *testing.T) {
	_, ec, q, r, clk, first, next := stagesFixture(t)
	q.queued = []Lease{first, next}
	step(t, r)
	awaitLift(t, ec)
	q.fenced = true
	clk.Advance(10 * time.Second)
	step(t, r)
	if len(r.Held()) != 0 || len(q.queued) != 1 {
		t.Fatalf("held %+v, %d queued", r.Held(), len(q.queued))
	}
	r.Drain()
	if r.Drained() {
		t.Fatal("drained while a dropped run's lift is going on")
	}
	close(ec.hold)
	for deadline := time.Now().Add(20 * time.Second); !r.Drained(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never drained after the lift")
		}
	}
}

// Shutdown reports a run lost once its grace is over, and returns only once the lift has ended.
func TestShutdownWaitsForALift(t *testing.T) {
	_, ec, q, r, _, first, _ := stagesFixture(t)
	q.queued = []Lease{first}
	step(t, r)
	awaitLift(t, ec)
	done := make(chan error, 1)
	go func() { done <- r.Shutdown(context.Background(), 20*time.Millisecond) }()
	select {
	case err := <-done:
		t.Fatalf("shut down while a lift is going on: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(ec.hold)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Shutdown did not return after the lift")
	}
	if q.finished[first.Run].Outcome != OutcomeLost {
		t.Fatalf("finished %+v", q.finished)
	}
	if _, narrowed := ec.record(); len(narrowed) != 0 {
		t.Fatalf("still narrowed: %v", narrowed)
	}
}

// unnarrowed is each reason a run goes on without its own narrowing. readerContainer's berth serves no
// egress endpoint to narrow with.
var unnarrowed = map[string]func(string, string) ([]string, bool, error){
	"no set":                    func(string, string) ([]string, bool, error) { return nil, false, nil },
	"no Runway":                 func(string, string) ([]string, bool, error) { return nil, false, ErrNoRunway },
	"a set that cannot be held": func(string, string) ([]string, bool, error) { return []string{"proxy.golang.org"}, true, nil },
}

type readerContainer struct {
	*fakeContainer
	sandbox.EgressReader
}

type brokenReader struct{ t *testing.T }

func (b brokenReader) EgressStatus(ctx context.Context, _ string) (sandbox.EgressStatus, error) {
	if d, ok := ctx.Deadline(); !ok || time.Until(d) > 10*time.Second {
		b.t.Error("the read of the egress state has no short bound")
	}
	return sandbox.EgressStatus{}, sandbox.ErrUnavailable
}

// Every run that is not narrowed, also one whose set an older image cannot hold, says in its record
// what berth reports of the firewall and what another holder left in force. It neither lifts that
// hold nor is refused for it.
func TestAHoldLeftByAnotherRunIsRecorded(t *testing.T) {
	const quiet, unread, held, open = "", "could not be read", "did not ask for", "its outbound network is unrestricted"
	stale := egressHolder("acme", "dead#1")
	for _, tc := range []struct {
		name   string
		setup  func(*berthtest.Server, *berth.Client) error
		broken bool
		want   string
	}{
		{"a hold", func(f *berthtest.Server, c *berth.Client) error {
			f.SetEgress("acme", true, "proxy.golang.org", "example.com")
			return c.NarrowEgress(context.Background(), "acme", stale, []string{"example.com"})
		}, false, held},
		{"no hold", func(f *berthtest.Server, _ *berth.Client) error { f.SetEgress("acme", true); return nil }, false, quiet},
		{"an old image", func(f *berthtest.Server, _ *berth.Client) error { f.SetEgress("acme", false); return nil }, false, quiet},
		{"the firewall off", func(f *berthtest.Server, _ *berth.Client) error {
			f.SetEgress("acme", true)
			f.SetFirewall("acme", false)
			return nil
		}, false, open},
		{"the firewall off on an old image", func(f *berthtest.Server, _ *berth.Client) error {
			f.SetEgress("acme", false)
			f.SetFirewall("acme", false)
			return nil
		}, false, open},
		{"a hold with the firewall off", func(f *berthtest.Server, c *berth.Client) error {
			f.SetEgress("acme", true, "example.com")
			f.SetFirewall("acme", false)
			return c.NarrowEgress(context.Background(), "acme", stale, []string{"example.com"})
		}, false, held},
		{"an old server", func(*berthtest.Server, *berth.Client) error { return nil }, false, quiet},
		{"a failed read", func(*berthtest.Server, *berth.Client) error { return nil }, true, unread},
	} {
		for why, egress := range unnarrowed {
			t.Run(tc.name+", "+why, func(t *testing.T) {
				t.Parallel()
				f := berthtest.Start(t, "acme")
				f.SetRunning("acme", true)
				c, err := berth.New(berth.Options{Socket: f.Socket})
				if err != nil {
					t.Fatal(err)
				}
				if err := tc.setup(f, c); err != nil {
					t.Fatal(err)
				}
				changes := len(f.Changes())
				pf, fc := containerFixture(t, nil)
				var reader sandbox.EgressReader = c
				if tc.broken {
					reader = brokenReader{t}
				}
				pf.ex.Container.Provider = &readerContainer{fc, reader}
				pf.ex.Container.Egress = egress
				x, err := pf.ex.Start(t.Context(), procLease("harness - "+transcript(t, "done")))
				if err != nil {
					t.Fatal(err)
				}
				lines, res := drain(t, x)
				i := slices.IndexFunc(lines, func(l string) bool {
					return strings.Contains(l, "org acme's container") && strings.Contains(l, " during this run")
				})
				if res.Outcome != OutcomeDone || i < 0 {
					t.Fatalf("result %+v; events %q", res, lines)
				}
				note := lines[i]
				if strings.Contains(note, held) != (tc.want == held) || strings.Contains(note, unread) != (tc.want == unread) ||
					strings.Contains(note, open) != (tc.want == open) || strings.Contains(note, "uses its existing firewall") != (tc.want == quiet || tc.want == held) ||
					strings.Contains(note, "not the run's egress set (proxy.golang.org)") != (why == "a set that cannot be held") {
					t.Fatalf("note %q", note)
				}
				if tc.want == held {
					for _, part := range []string{stale, "example.com", "package downloads may fail", "berth fw unnarrow acme"} {
						if !strings.Contains(note, part) {
							t.Errorf("note %q does not say %q", note, part)
						}
					}
				}
				if got := len(f.Changes()); got != changes {
					t.Errorf("the run changed berth's egress: %+v", f.Changes()[changes:])
				}
			})
		}
	}
}

func TestAProviderWithoutAnEgressReaderKeepsTheNote(t *testing.T) {
	_, fc := containerFixture(t, nil)
	c := &ContainerPlacement{Provider: struct{ ContainerProvider }{fc}, Egress: func(string, string) ([]string, bool, error) { return nil, false, nil }}
	note, err := c.narrow(t.Context(), procLease("work"))
	if err != nil || !strings.HasSuffix(note, "Runway acme/web names no spec.egress") {
		t.Fatalf("note %q, %v", note, err)
	}
}

type fixedReader sandbox.EgressStatus

func (s fixedReader) EgressStatus(context.Context, string) (sandbox.EgressStatus, error) {
	return sandbox.EgressStatus(s), nil
}

func TestAnUnconfirmedEgressStateIsRecorded(t *testing.T) {
	for state, want := range map[string]string{"sideways": `lucy does not know ("sideways")`, "unknown": "berth could not confirm", "down": "berth could not confirm"} {
		for why, egress := range unnarrowed {
			t.Run(state+", "+why, func(t *testing.T) {
				_, fc := containerFixture(t, nil)
				c := &ContainerPlacement{Provider: &readerContainer{fc, fixedReader{State: state}}, Egress: egress}
				note, err := c.narrow(t.Context(), procLease("work"))
				if err != nil || !strings.Contains(note, want) || strings.Contains(note, "existing firewall") {
					t.Fatalf("note %q, %v", note, err)
				}
			})
		}
	}
}

// slowNarrowing narrows only when its context ends, as a berth that waits for its lock.
type slowNarrowing struct {
	*egressContainer
	asked chan struct{}
}

func (s *slowNarrowing) NarrowEgress(ctx context.Context, org, holder string, hosts []string) error {
	_ = s.egressContainer.NarrowEgress(ctx, org, holder, hosts)
	s.asked <- struct{}{}
	<-ctx.Done()
	return ctx.Err()
}

// The runbook says a stopped runner's runs are reported lost, so the Tower replaces them: one still
// being narrowed too, once its hold is lifted. A narrowing that ran out of its own time is a failure.
func TestARunnerStoppedWhileNarrowingReportsTheRunLost(t *testing.T) {
	for _, kind := range []string{"pilot", "validation", "review only"} {
		for _, prepared := range []bool{true, false} {
			for _, stopped := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, worktree prepared %v, stopped %v", kind, prepared, stopped), func(t *testing.T) {
					pf, ec, q, r, clk, l, review := stagesFixture(t)
					close(ec.hold)
					slow := &slowNarrowing{ec, make(chan struct{}, 1)}
					pf.ex.Container.Provider = slow
					switch kind {
					case "pilot":
						l = procLease("harness - " + transcript(t, "done"))
					case "review only":
						l = review
					}
					if !prepared {
						l.WorktreeState = WorktreePreparing
						q.ready = true
					}
					if !stopped {
						l.Expires = time.Now().Add(500 * time.Millisecond)
					}
					q.queued = []Lease{l}
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					go func() {
						<-slow.asked
						if stopped {
							cancel()
						}
					}()
					_ = r.Step(ctx)
					if !prepared {
						clk.Advance(10 * time.Second)
						_ = r.Step(ctx)
					}
					want := OutcomeFailed
					if stopped {
						want = OutcomeLost
						if len(q.finished) != 0 {
							t.Fatalf("finished before the shutdown: %+v", q.finished)
						}
						if err := r.Shutdown(context.Background(), time.Second); err != nil {
							t.Fatal(err)
						}
					}
					if got := q.finished[l.Run]; got.Outcome != want {
						t.Fatalf("finished %+v, want %s", got, want)
					}
					holder := egressHolder(l.Org, l.Run)
					if calls, narrowed := ec.record(); !slices.Equal(calls, []string{"narrow " + holder + " proxy.golang.org", "lift " + holder}) || len(narrowed) != 0 {
						t.Fatalf("calls %q, narrowed %v", calls, narrowed)
					}
				})
			}
		}
	}
}
