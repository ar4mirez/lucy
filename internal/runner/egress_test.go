//go:build unix

package runner

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ar4mirez/lucy/internal/sandbox"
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
	if e.narrowed == nil {
		e.narrowed = map[string][]string{}
	}
	e.narrowed[org] = slices.Clone(hosts)
	return e.fail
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

func egressFixture(t *testing.T, hosts []string) (procFixture, *egressContainer) {
	t.Helper()
	pf, fc := containerFixture(t, nil)
	ec := &egressContainer{fakeContainer: fc}
	pf.ex.Container.Provider = ec
	pf.ex.Container.Egress = func(org, project string) ([]string, error) {
		if org != "acme" || project != "web" {
			return nil, errors.New("no such Runway")
		}
		return hosts, nil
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
	want := []string{"narrow " + name + " proxy.golang.org,*.npmjs.org,@python", "start " + name, "stop " + name, "lift " + name}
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

// A Runway that names no egress set leaves its runs no outbound network at all: an empty set.
func TestARunwayWithoutAnEgressSetReachesNoHost(t *testing.T) {
	pf, ec := egressFixture(t, nil)
	x, err := pf.ex.Start(context.Background(), procLease("harness - "+transcript(t, "done")))
	if err != nil {
		t.Fatal(err)
	}
	lines, res := drain(t, x)
	calls, _ := ec.record()
	if res.Outcome != OutcomeDone || len(calls) == 0 || calls[0] != "narrow "+ProcessName("f1#2")+" " ||
		!slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "reaches only the run's egress set: no host") }) {
		t.Fatalf("result %+v; calls %q; events %q", res, calls, lines)
	}
}

// A provider that cannot narrow a container's network (berth, so far) leaves the run on the org's
// whole allowlist, and the run's record says so; with RequireEgress the run is refused instead,
// before anything starts in the container, which stays free for the org's next run.
func TestAContainerThatCannotBeNarrowed(t *testing.T) {
	pf, fc := containerFixture(t, nil)
	pf.ex.Container.Egress = func(string, string) ([]string, error) { return []string{"proxy.golang.org"}, nil }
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
	name := ProcessName("f2#1")
	if calls, narrowed := ec.record(); !slices.Equal(calls, []string{"narrow " + name + " proxy.golang.org", "lift " + name}) || len(narrowed) != 0 {
		t.Fatalf("calls %q, narrowed %v", calls, narrowed)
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
	if err := pf.ex.containStages(pe, l, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	name := ProcessName(l.Run)
	if calls, narrowed := ec.record(); !slices.Equal(calls, []string{"narrow " + name + " proxy.golang.org"}) || !slices.Equal(narrowed["acme"], []string{"proxy.golang.org"}) {
		t.Fatalf("calls %q, narrowed %v", calls, narrowed)
	}
	pf.ex.Container.release(l.Org, l.Run)
	if calls, narrowed := ec.record(); calls[len(calls)-1] != "lift "+name || len(narrowed) != 0 {
		t.Fatalf("calls %q, narrowed %v", calls, narrowed)
	}
}
