package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/harness/claudecode"
)

// The oracle is LUCY-VAL-002: when a Pilot's turn ends well the runner runs lucy check in the
// run's work tree; failures go back to the same warm session, at most two fix rounds, and the run
// then ends for the owner to decide (needs_owner, checks_failed). A Runway without checks, or a run
// with no repository, ends as before.

// fakeChecks gives one stage that fails until it has run passAfter times (never, when 0).
type fakeChecks struct {
	counter   string
	passAfter int
	none      bool
}

func (f fakeChecks) Config(context.Context, string, string) (check.Config, bool, error) {
	if f.none {
		return check.Config{}, false, nil
	}
	script := `n=$(cat "$1" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$1"; echo "TestLogin failed (run $n)"; `
	if f.passAfter > 0 {
		script += `[ $n -ge ` + strconv.Itoa(f.passAfter) + ` ]`
	} else {
		script += `exit 2`
	}
	return check.Config{Org: "acme", Runway: "web", Stages: []check.Stage{{Name: "test", Run: []string{"sh", "-c", script, "sh", f.counter},
		Timeout: 10 * time.Second, Enforcement: check.Hard}}}, true, nil
}

func (fakeChecks) Cache(string, string) check.Cache { return nil }

func runWithChecks(t *testing.T, name string, ch Checks, gitInit bool) ([]string, Result) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	pf := newProc(t)
	pf.ex.Harness = claudecode.Adapter{}
	pf.ex.Checks = ch
	if gitInit {
		pf.ex.prepare = func(dir string) error { return exec.Command("git", "-C", dir, "init", "-q").Run() }
	}
	harnessLogin(t, pf.root)
	p, err := filepath.Abs(filepath.Join("testdata", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	x, err := pf.ex.Start(context.Background(), procLease("harness - "+p))
	if err != nil {
		t.Fatal(err)
	}
	return drain(t, x)
}

func runs(t *testing.T, counter string) int {
	b, _ := os.ReadFile(counter)
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}

func TestAFailedCheckGoesBackToTheSameSession(t *testing.T) {
	counter := filepath.Join(t.TempDir(), "runs")
	lines, res := runWithChecks(t, "fix-once", fakeChecks{counter: counter, passAfter: 2}, true)
	if res.Outcome != OutcomeDone || res.PR != 42 || runs(t, counter) != 2 {
		t.Fatalf("result %+v after %d check runs; events %q", res, runs(t, counter), lines)
	}
	joined := strings.Join(lines, "|")
	if !strings.Contains(joined, "lucy check failed (test: exit 1); fix round 1 of 2 in the same session") || !strings.Contains(joined, "lucy check passed (1 stages)") {
		t.Fatalf("events %q", lines)
	}
}

func TestChecksThatStillFailGoToTheOwner(t *testing.T) {
	counter := filepath.Join(t.TempDir(), "runs")
	lines, res := runWithChecks(t, "fix-twice", fakeChecks{counter: counter}, true)
	if res.Outcome != OutcomeNeedsOwner || res.Need != NeedChecks || res.PR != 0 || !strings.Contains(res.Reason, "test: exit 2") || runs(t, counter) != 3 {
		t.Fatalf("result %+v after %d check runs; events %q", res, runs(t, counter), lines)
	}
	if !strings.Contains(strings.Join(lines, "|"), "still fails after 2 fix rounds") {
		t.Fatalf("events %q", lines)
	}
}

func TestNoChecksEndsAsBefore(t *testing.T) {
	counter := filepath.Join(t.TempDir(), "runs")
	for name, c := range map[string]struct {
		ch      Checks
		gitInit bool
		note    string
	}{
		"no binding":    {fakeChecks{counter: counter, none: true}, true, "has no lucy-check binding"},
		"no repository": {fakeChecks{counter: counter}, false, "has no repository checkout"},
	} {
		t.Run(name, func(t *testing.T) {
			lines, res := runWithChecks(t, "fix-once", c.ch, c.gitInit)
			// The session ends after its first turn: the transcript's continuation is never asked for.
			if res.Outcome != OutcomeDone || res.PR != 42 || !strings.Contains(strings.Join(lines, "|"), c.note) || runs(t, counter) != 0 {
				t.Fatalf("result %+v; events %q", res, lines)
			}
		})
	}
}
