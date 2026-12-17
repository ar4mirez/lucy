package check_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ar4mirez/lucy/internal/check"
)

// A go test log: a failing test early, then many passing packages and the last lines.
func longGoTestLog(passing int) string {
	var b strings.Builder
	b.WriteString("--- FAIL: TestTimingFlake (0.01s)\n")
	b.WriteString("    flake_test.go:12: took 3s, want under 1s\n")
	b.WriteString("FAIL\n")
	b.WriteString("FAIL\texample.com/sandbox\t0.30s\n")
	for i := 0; i < passing; i++ {
		fmt.Fprintf(&b, "ok  \texample.com/pkg%d\t0.%02ds\n", i, i%100)
	}
	b.WriteString("FAIL\n")
	return b.String()
}

func TestTailShowsAnEarlyFailureAboveTheEnd(t *testing.T) {
	tail := check.Tail([]byte(longGoTestLog(200)))
	lines := strings.Split(tail, "\n")
	if len(lines) > check.TailLines || len(tail) > check.TailBytes || !utf8.ValidString(tail) {
		t.Fatalf("%d lines, %d bytes: %q", len(lines), len(tail), tail)
	}
	fail := strings.Index(tail, "--- FAIL: TestTimingFlake")
	msg := strings.Index(tail, "flake_test.go:12: took 3s, want under 1s")
	pkg := strings.Index(tail, "FAIL    example.com/sandbox")
	end := strings.Index(tail, check.EndHeader)
	if lines[0] != check.FailHeader || fail < 0 || msg < fail || pkg < msg || end < pkg {
		t.Fatalf("the failing lines are not first, with their messages: %q", tail)
	}
	if !strings.HasSuffix(tail, "example.com/pkg199      0.99s\nFAIL") {
		t.Fatalf("the end of the output is not last: %q", tail[len(tail)-80:])
	}
	if strings.Contains(tail, "\t") {
		t.Fatalf("a tab is left in the tail: %q", tail)
	}
}

// A failure the end shows is not shown twice, and an end without one is the end alone, as before.
func TestTailShowsTheEndAloneWhenItHoldsTheFailure(t *testing.T) {
	short := "ok  \texample.com/a\t0.1s\n--- FAIL: TestX (0.00s)\n    x_test.go:3: no\nFAIL\n"
	got := check.Tail([]byte(short))
	if strings.Contains(got, check.FailHeader) || strings.Count(got, "--- FAIL: TestX") != 1 {
		t.Fatalf("%q", got)
	}
	var b strings.Builder
	for i := 1; i <= 100; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	lines := strings.Split(check.Tail([]byte(b.String())), "\n")
	if len(lines) != check.TailLines || lines[0] != "line 61" || lines[len(lines)-1] != "line 100" {
		t.Fatalf("%d lines: %q", len(lines), lines)
	}
}

// An excerpt cut again, as lucy check-stages' result is, comes out as it went in.
func TestTailOfAnExcerptIsTheExcerpt(t *testing.T) {
	once := check.Tail([]byte(longGoTestLog(200)))
	if twice := check.Tail([]byte(once)); twice != once {
		t.Fatalf("once %q\ntwice %q", once, twice)
	}
}

func TestTailKeepsOnlyTheFirstFailuresWhenThereAreMany(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&b, "--- FAIL: TestN%d (0.00s)\n    n_test.go:1: bad %d\n", i, i)
	}
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&b, "ok  \tpkg%d\n", i)
	}
	tail := check.Tail([]byte(b.String()))
	lines := strings.Split(tail, "\n")
	if len(lines) > check.TailLines || len(tail) > check.TailBytes || !strings.Contains(tail, "TestN0 ") || strings.Contains(tail, "TestN59 ") ||
		!strings.HasSuffix(tail, "ok      pkg99") {
		t.Fatalf("%d lines, %d bytes: %q", len(lines), len(tail), tail)
	}
}

func TestTailOfAPanicKeepsItsFirstFrames(t *testing.T) {
	out := "panic: test timed out after 10m0s\n\ngoroutine 33 [running]:\ntesting.(*M).startAlarm.func1()\n" + strings.Repeat("ok\n", 100)
	tail := check.Tail([]byte(out))
	if !strings.Contains(tail, "panic: test timed out after 10m0s\n\ngoroutine 33 [running]:\ntesting.(*M).startAlarm.func1()") {
		t.Fatalf("%q", tail)
	}
}

func TestFitKeepsTheFailureAndTheEnd(t *testing.T) {
	tail := check.Tail([]byte(longGoTestLog(200)))
	fit := check.Fit(tail, 400)
	if len(fit) > 400 || !strings.HasPrefix(fit, check.FailHeader+"\n--- FAIL: TestTimingFlake") || !strings.HasSuffix(fit, "\nFAIL") ||
		!utf8.ValidString(fit) {
		t.Fatalf("%d bytes: %q", len(fit), fit)
	}
	if got := check.Fit("short", 400); got != "short" {
		t.Fatalf("%q", got)
	}
	plain := strings.Repeat("x\n", 500)
	if got := check.Fit(plain, 100); len(got) > 100 || !strings.HasSuffix(got, "x\n") {
		t.Fatalf("%q", got)
	}
}

// A stage that writes a lot, with its failure early: the failure is found as it goes by, not lost
// with the output the run does not keep.
func TestRunShowsAFailureThatScrolledOutOfTheKeptOutput(t *testing.T) {
	dir := repo(t)
	script := `echo '--- FAIL: TestEarly (0.00s)'; echo '    early_test.go:7: the cause'; ` +
		`i=0; while [ $i -lt 4000 ]; do echo "ok  	example.com/padding-padding-padding-$i	0.01s"; i=$((i+1)); done; echo FAIL; exit 1`
	r := &check.Runner{}
	rs, err := r.Run(ctx, dir, check.Config{Org: "acme", Runway: "web", Stages: []check.Stage{sh("test", script, check.Hard)}})
	if err != nil || rs[0].Outcome != check.Fail {
		t.Fatalf("%+v, %v", rs, err)
	}
	tail := rs[0].Tail
	if !strings.HasPrefix(tail, check.FailHeader+"\n--- FAIL: TestEarly (0.00s)\n    early_test.go:7: the cause\n"+check.EndHeader+"\n") ||
		!strings.HasSuffix(tail, "padding-3999        0.01s\nFAIL") ||
		len(tail) > check.TailBytes || strings.Count(tail, "\n") >= check.TailLines {
		t.Fatalf("%q", tail)
	}
}

// A flaky stage fails, then passes, on the same tree: the fail is not reused, so the pass shows.
func TestARecordedFailIsNotReusedOnTheSameTree(t *testing.T) {
	dir := repo(t)
	cache := &memCache{kept: map[string]check.Result{}}
	r := &check.Runner{Cache: cache}
	flag := filepath.Join(t.TempDir(), "seen")
	cfg := check.Config{Org: "acme", Runway: "web", Stages: []check.Stage{
		sh("test", "if [ -e "+flag+" ]; then exit 0; fi; touch "+flag+"; echo '--- FAIL: TestFlake (0.00s)'; exit 1", check.Hard),
	}}
	rs, err := r.Run(ctx, dir, cfg)
	if err != nil || rs[0].Outcome != check.Fail || rs[0].Cached || check.Passed(rs) {
		t.Fatalf("first: %+v, %v", rs, err)
	}
	rs, err = r.Run(ctx, dir, cfg)
	if err != nil || rs[0].Outcome != check.Pass || rs[0].Cached || !check.Passed(rs) {
		t.Fatalf("the same tree, after the fail: %+v, %v", rs, err)
	}
	if kept := cache.kept[rs[0].Key]; kept.Outcome != check.Pass {
		t.Fatalf("the kept result is %q, not the pass", kept.Outcome)
	}
	rs, err = r.Run(ctx, dir, cfg)
	if err != nil || rs[0].Outcome != check.Pass || !rs[0].Cached {
		t.Fatalf("a pass is reused: %+v, %v", rs, err)
	}
}

// A kept fail does not stop the stage from running elsewhere either (a runner's container).
func TestAKeptFailRunsAgainElsewhere(t *testing.T) {
	dir := repo(t)
	cfg := check.Config{Org: "acme", Runway: "web", Stages: []check.Stage{sh("test", "exit 1", check.Hard)}}
	probe := &check.Runner{}
	rs, err := probe.Run(ctx, dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	cache := &memCache{kept: map[string]check.Result{rs[0].Key: {Stage: "test", Enforcement: check.Hard, Key: rs[0].Key, Outcome: check.Fail, Exit: 1}}}
	elsewhere := &stagesStub{results: []check.Result{{Stage: "test", Outcome: check.Pass}}}
	rs, err = (&check.Runner{Cache: cache, Stages: elsewhere}).Run(ctx, dir, cfg)
	if err != nil || elsewhere.calls != 1 || rs[0].Outcome != check.Pass || rs[0].Cached {
		t.Fatalf("%+v, %d calls, %v", rs, elsewhere.calls, err)
	}
}

type stagesStub struct {
	results []check.Result
	calls   int
}

func (s *stagesStub) RunStages(_ context.Context, _ []check.Stage) ([]check.Result, error) {
	s.calls++
	return s.results, nil
}
