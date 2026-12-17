package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/converge"
	"github.com/ar4mirez/lucy/internal/harness/claudecode"
)

// The oracle is LUCY-VAL-002: when a Pilot's turn ends well the runner runs lucy check in the
// run's work tree; failures go back to the same warm session, at most two fix rounds, and the run
// then ends for the owner to decide (needs_owner, checks_failed). A Runway without checks, or a run
// with no repository, ends as before.

// fakeChecks gives one stage that fails until it has run passAfter times (never, when 0), or runs
// script instead. Its Config fails configFails times first; its cache's lookups fail when
// lookupFails.
type fakeChecks struct {
	counter     string
	passAfter   int
	none        bool
	script      string
	scratch     string // given to the stage as $2 when set
	configFails int
	lookupFails bool
}

func (f *fakeChecks) Config(context.Context, string, string) (check.Config, bool, error) {
	if f.configFails > 0 {
		f.configFails--
		return check.Config{}, false, errors.New("the daemon did not answer in time")
	}
	if f.none {
		return check.Config{}, false, nil
	}
	script := f.script
	if script == "" {
		script = `n=$(cat "$1" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$1"; echo "TestLogin failed (run $n)"; `
		if f.passAfter > 0 {
			script += `[ $n -ge ` + strconv.Itoa(f.passAfter) + ` ]`
		} else {
			script += `exit 2`
		}
	}
	run := []string{"sh", "-c", script, "sh", f.counter}
	if f.scratch != "" {
		run = append(run, f.scratch)
	}
	return check.Config{Org: "acme", Runway: "web", Stages: []check.Stage{{Name: "test", Run: run,
		Timeout: 10 * time.Second, Enforcement: check.Hard}}}, true, nil
}

func (f *fakeChecks) Cache(string, string, LeaseRef) check.Cache {
	if f.lookupFails {
		return failingCache{}
	}
	return nil
}

type failingCache struct{}

func (failingCache) Lookup(context.Context, []string) (map[string]check.Result, error) {
	return nil, errors.New("checks.lookup: the daemon did not answer in time")
}

func (failingCache) Record(context.Context, []check.Result) error { return nil }

// runWithChecks plays the transcript name through the fake harness in mode ("harness", or
// "harness-exits" for one that exits after its first result), with ch as the Runway's checks.
func runWithChecks(t *testing.T, mode, name string, ch Checks, gitInit bool) ([]string, Result) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	pf := newProc(t)
	return runWithChecksIn(t, pf, mode, name, ch, gitInit)
}

func runWithChecksIn(t *testing.T, pf procFixture, mode, name string, ch Checks, gitInit bool) ([]string, Result) {
	t.Helper()
	pf.ex.Harness = claudecode.Adapter{}
	pf.ex.Checks = ch
	pf.ex.CheckBackoff = converge.Options{MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond}
	if mode == "harness-exits" {
		pf.ex.StopGrace = 50 * time.Millisecond
	}
	if gitInit {
		pf.ex.prepare = func(dir string) error { return exec.Command("git", "-C", dir, "init", "-q").Run() }
	}
	harnessLogin(t, pf.root)
	p, err := filepath.Abs(filepath.Join("testdata", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	l := procLease(mode + " - " + p)
	if gitInit {
		l.Worktree = t.TempDir() // the run's leased checkout
	}
	x, err := pf.ex.Start(context.Background(), l)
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
	lines, res := runWithChecks(t, "harness", "fix-once", &fakeChecks{counter: counter, passAfter: 2}, true)
	if res.Outcome != OutcomeDone || res.PR != 0 || res.CostMicros != 20000 || runs(t, counter) != 2 {
		t.Fatalf("result %+v after %d check runs; events %q", res, runs(t, counter), lines)
	}
	joined := strings.Join(lines, "|")
	if !strings.Contains(joined, "lucy check failed (test: exit 1); fix round 1 of 2 in the same session") || !strings.Contains(joined, "lucy check passed (1 stages)") {
		t.Fatalf("events %q", lines)
	}
}

func TestChecksThatStillFailGoToTheOwner(t *testing.T) {
	counter := filepath.Join(t.TempDir(), "runs")
	lines, res := runWithChecks(t, "harness", "fix-twice", &fakeChecks{counter: counter}, true)
	if res.Outcome != OutcomeNeedsOwner || res.Need != NeedChecks || res.PR != 0 || res.CostMicros != 30000 || !strings.Contains(res.Reason, "test: exit 2") || runs(t, counter) != 3 {
		t.Fatalf("result %+v after %d check runs; events %q", res, runs(t, counter), lines)
	}
	joined := strings.Join(lines, "|")
	if !strings.Contains(joined, "still fails after 2 fix rounds") || strings.Count(joined, "lucy check: test (exit 2), the end of its output") != 3 ||
		!strings.Contains(joined, "TestLogin failed (run 3)") {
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
		"no binding":    {&fakeChecks{counter: counter, none: true}, true, "has no lucy-check binding"},
		"no repository": {&fakeChecks{counter: counter}, false, "has no repository checkout"},
	} {
		t.Run(name, func(t *testing.T) {
			lines, res := runWithChecks(t, "harness", "fix-once", c.ch, c.gitInit)
			// The session ends after its first turn: the transcript's continuation is never asked for.
			if res.Outcome != OutcomeDone || res.PR != 0 || !strings.Contains(strings.Join(lines, "|"), c.note) || runs(t, counter) != 0 {
				t.Fatalf("result %+v; events %q", res, lines)
			}
		})
	}
}

// A run whose scratch directory lies inside some other git work tree has no repository of its own:
// it ends done with the note, and nothing is checked in the enclosing repository.
func TestARunInsideAnotherWorkTreeHasNoRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	pf := newProc(t)
	if err := exec.Command("git", "-C", filepath.Dir(pf.root), "init", "-q").Run(); err != nil {
		t.Fatal(err)
	}
	counter := filepath.Join(t.TempDir(), "runs")
	lines, res := runWithChecksIn(t, pf, "harness", "fix-once", &fakeChecks{counter: counter}, false)
	if res.Outcome != OutcomeDone || res.PR != 0 || !strings.Contains(strings.Join(lines, "|"), "has no repository checkout") || runs(t, counter) != 0 {
		t.Fatalf("result %+v; events %q", res, lines)
	}
}

// A daemon that does not answer once is retried: the checks then run as if it had, with no fix
// round used.
func TestATransientDaemonErrorIsRetried(t *testing.T) {
	counter := filepath.Join(t.TempDir(), "runs")
	lines, res := runWithChecks(t, "harness", "fix-once", &fakeChecks{counter: counter, passAfter: 1, configFails: 1}, true)
	joined := strings.Join(lines, "|")
	if res.Outcome != OutcomeDone || res.PR != 0 || runs(t, counter) != 1 {
		t.Fatalf("result %+v after %d check runs; events %q", res, runs(t, counter), lines)
	}
	if !strings.Contains(joined, "reading the Runway's checks failed (try 1 of 5)") || !strings.Contains(joined, "lucy check passed") || strings.Contains(joined, "fix round") {
		t.Fatalf("events %q", lines)
	}
}

// Checks that cannot run at all are never checks_failed: after the retries the run ends for the
// owner with checks_unavailable and the true reason, no stage run and no fix round used.
func TestChecksThatCannotRunGoToTheOwner(t *testing.T) {
	counter := filepath.Join(t.TempDir(), "runs")
	lines, res := runWithChecks(t, "harness", "fix-once", &fakeChecks{counter: counter, lookupFails: true}, true)
	if res.Outcome != OutcomeNeedsOwner || res.Need != NeedChecksUnavailable || res.PR != 0 || runs(t, counter) != 0 ||
		!strings.HasPrefix(res.Reason, "checks could not run: ") || !strings.Contains(res.Reason, "checks.lookup: the daemon did not answer in time") {
		t.Fatalf("result %+v after %d check runs; events %q", res, runs(t, counter), lines)
	}
	joined := strings.Join(lines, "|")
	if !strings.Contains(joined, "running lucy check failed (try 4 of 5)") || strings.Contains(joined, "fix round") {
		t.Fatalf("events %q", lines)
	}
}

// A harness that exits while lucy check runs does not end the run early: the run ends with the
// check's outcome, and its directory is removed only after the stage is done with it (the stage
// passes only if its directory is still there when it ends).
func TestAHarnessExitingDuringTheChecksWaitsForThem(t *testing.T) {
	ch := &fakeChecks{script: `sleep 1; test -d "$PWD"`}
	lines, res := runWithChecks(t, "harness-exits", "fix-once", ch, true)
	if res.Outcome != OutcomeDone || res.PR != 0 || !strings.Contains(strings.Join(lines, "|"), "lucy check passed (1 stages)") {
		t.Fatalf("result %+v; events %q", res, lines)
	}
}

// Each turn's end is the session's latest: a fix round that ends in failure ends the run failed,
// with its reason and the session's cost so far, never done on the first turn's pull request.
func TestAFixRoundThatFailsEndsTheRunFailed(t *testing.T) {
	counter := filepath.Join(t.TempDir(), "runs")
	lines, res := runWithChecks(t, "harness", "fix-fails", &fakeChecks{counter: counter}, true)
	if res.Outcome != OutcomeFailed || res.Reason != "error_max_turns: Reached maximum number of turns (50)" || res.CostMicros != 50000 || runs(t, counter) != 1 {
		t.Fatalf("result %+v after %d check runs; events %q", res, runs(t, counter), lines)
	}
}

// The session's total cost is the run's; the pull request each turn reports is ignored and noted,
// never the run's.
func TestAFixRoundReportsTheSessionsCostAndNoPR(t *testing.T) {
	counter := filepath.Join(t.TempDir(), "runs")
	lines, res := runWithChecks(t, "harness", "fix-cost", &fakeChecks{counter: counter, passAfter: 2}, true)
	if res.Outcome != OutcomeDone || res.PR != 0 || res.CostMicros != 40000 || runs(t, counter) != 2 {
		t.Fatalf("result %+v after %d check runs; events %q", res, runs(t, counter), lines)
	}
	if !strings.Contains(strings.Join(lines, "|"), `lucy: ignored a pull request the work reported (untrusted text: "43")`) {
		t.Fatalf("events %q", lines)
	}
}

// A run whose leased worktree is no longer a top-level checkout of it (its .git deleted or
// corrupted) is never done: it ends for the owner, push_held, with the damage named, no check run
// and nothing pushed, and the pull request the work reported is ignored.
func TestADamagedWorktreeIsHeld(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	for name, damage := range map[string]func(dir string) error{
		"deleted": func(dir string) error { return os.RemoveAll(filepath.Join(dir, ".git")) },
		"corrupt": func(dir string) error {
			if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: /nonexistent/lucy\n"), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			counter := filepath.Join(t.TempDir(), "runs")
			pf := newProc(t)
			p := &fakePusher{cleared: true, branch: "lucy/f1-2-x"}
			pf.ex.Pusher = p
			pf.ex.Harness = claudecode.Adapter{}
			pf.ex.Checks = &fakeChecks{counter: counter, passAfter: 1}
			pf.ex.CheckBackoff = converge.Options{MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond}
			pf.ex.prepare = func(dir string) error {
				if err := exec.Command("git", "-C", dir, "init", "-q").Run(); err != nil {
					return err
				}
				return damage(dir)
			}
			harnessLogin(t, pf.root)
			tp, err := filepath.Abs(filepath.Join("testdata", "fix-once.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			l := procLease("harness - " + tp)
			l.Worktree = t.TempDir()
			x, err := pf.ex.Start(context.Background(), l)
			if err != nil {
				t.Fatal(err)
			}
			lines, res := drain(t, x)
			if res.Outcome != OutcomeNeedsOwner || res.Need != NeedPush || !strings.HasPrefix(res.Reason, "worktree damaged: ") ||
				res.PR != 0 || res.Commit != "" || len(p.asked) != 0 || runs(t, counter) != 0 {
				t.Fatalf("result %+v, asked %v, %d check runs; events %q", res, p.asked, runs(t, counter), lines)
			}
			joined := strings.Join(lines, "|")
			if !strings.Contains(joined, "lucy: nothing was pushed: worktree damaged: ") || !strings.Contains(joined, `ignored a pull request the work reported (untrusted text: "42")`) {
				t.Fatalf("events %q", lines)
			}
		})
	}
}

// A failure's event text is capped to MaxTextBytes: the failing lines keep the start of it and the
// end of the output the rest, so a long run of passing lines never pushes the failure out.
func TestStageOutputKeepsTheFailingLinesAndTheEnd(t *testing.T) {
	var log strings.Builder
	log.WriteString("--- FAIL: TestTimingFlake (0.01s)\n    flake_test.go:12: took 3s\nFAIL\nFAIL\texample.com/sandbox\t0.30s\n")
	for i := 0; i < 200; i++ {
		log.WriteString("ok  \texample.com/pkg" + strconv.Itoa(i) + "\t0.01s\n")
	}
	log.WriteString("FAIL\n")
	r := check.Result{Stage: "test", Enforcement: check.Hard, Outcome: check.Fail, Exit: 1, Tail: check.Tail([]byte(log.String()))}
	got := stageOutput(r)
	if len(got) > MaxTextBytes || !strings.Contains(got, "--- FAIL: TestTimingFlake (0.01s)\n    flake_test.go:12: took 3s") ||
		!strings.HasSuffix(got, "example.com/pkg199      0.01s\nFAIL") || strings.Contains(got, "\t") {
		t.Fatalf("%d bytes: %q", len(got), got)
	}
	// The prompt back to the session carries the whole excerpt.
	if p := fixPrompt([]check.Result{r}, 1); !strings.Contains(p, "--- FAIL: TestTimingFlake (0.01s)") || !strings.Contains(p, "pkg199") {
		t.Fatalf("%q", p)
	}
}
