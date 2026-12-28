//go:build unix

package runner

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth"
	"github.com/ar4mirez/lucy/internal/sandbox/berth/berthtest"
)

// egressContainer is fakeContainer with a provider that narrows the container's network for a
// run (sandbox.Egress), recording each call in order with the processes started and stopped.
type egressContainer struct {
	*fakeContainer
	mu       sync.Mutex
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
		return strings.Contains(l, "reaches only the run's egress set: proxy.golang.org, *.npmjs.org, @python")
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
// whole allowlist, and the run's record says so; with RequireEgress the run is refused instead,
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
		return strings.Contains(l, "keeps its whole firewall allowlist during this run, not the run's egress set (proxy.golang.org)")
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
	if res.Outcome != OutcomeDone || !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "keeps its whole firewall allowlist") }) {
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
				return strings.Contains(line, "keeps its whole firewall allowlist")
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
