package runner

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/harness"
	"github.com/ar4mirez/lucy/internal/harness/claudecode"
)

// TestHarnessUpgradedMidFlight is the chaos suite's harness upgrade (LUCY-SIM-003, LUCY-RUN-003):
// a flight's first Pilot runs on the pinned harness; the harness is then upgraded under it, and the
// next generation never starts a session on it, leaving nothing behind; rolled back to the pin, the
// generation after that runs again.
func TestHarnessUpgradedMidFlight(t *testing.T) {
	pf := newProc(t)
	pf.ex.Harness = claudecode.Adapter{}
	harnessLogin(t, pf.root)
	gen := func(n int, version string) Lease {
		l := procLease("harness " + version + " " + transcript(t, "done"))
		l.Generation, l.Run = n, "f1#"+string(rune('0'+n))
		return l
	}
	x, err := pf.ex.Start(context.Background(), gen(1, "-"))
	if err != nil {
		t.Fatalf("generation 1 on the pinned harness: %v", err)
	}
	if _, res := drain(t, x); res.Outcome != OutcomeDone {
		t.Fatalf("generation 1: %+v", res)
	}
	for _, c := range []struct {
		version  string
		unpinned bool // a version that reads, but is not the pin; else one that does not read at all
	}{{"2.1.999", true}, {"3.0.0", true}, {claudecode.Pinned + "-beta", false}} {
		_, err := pf.ex.Start(context.Background(), gen(2, c.version))
		unpinned := errors.Is(err, harness.ErrUnpinned)
		if err == nil || unpinned != c.unpinned || !c.unpinned && !strings.Contains(err.Error(), "cannot read a version") {
			t.Fatalf("generation 2 on harness %s: %v, want it refused (unpinned %v)", c.version, err, c.unpinned)
		}
		if left := scratchLeft(t, pf.root); len(left) != 0 {
			t.Fatalf("a refused generation left %v behind", left)
		}
	}
	x, err = pf.ex.Start(context.Background(), gen(3, "-"))
	if err != nil {
		t.Fatalf("generation 3, the harness rolled back to the pin: %v", err)
	}
	if _, res := drain(t, x); res.Outcome != OutcomeDone {
		t.Fatalf("generation 3: %+v", res)
	}
}
