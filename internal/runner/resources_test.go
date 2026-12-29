package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/harness/claudecode"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
)

func TestResourceSessionProducesHandoffFromHarness(t *testing.T) {
	transcript := `{"version":"PINNED"}
{"in":{"type":"control_request","request_id":"lucy_init","request":{"subtype":"initialize"}}}
{"in":{"type":"user","message":{"role":"user"}}}
{"out":{"type":"assistant","message":{"id":"answer","content":[{"type":"text","text":"progress"}],"usage":{"input_tokens":250,"cache_read_input_tokens":20,"output_tokens":10}}}}
{"out":{"type":"result","subtype":"success","result":"lucy:handoff\nReview the fixture output and finish the test."}}
`
	path := filepath.Join(t.TempDir(), "handoff.jsonl")
	if err := os.WriteFile(path, []byte(strings.Replace(transcript, "PINNED", claudecode.Pinned, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		reason  string
		session resourcepolicy.Session
	}{
		{"turns", resourcepolicy.Session{Turns: 1, HandoffSeconds: 2}},
		{"context_tokens", resourcepolicy.Session{ContextTokens: 270, HandoffSeconds: 2}},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			pf := newProc(t)
			pf.ex.Harness = claudecode.Adapter{}
			harnessLogin(t, pf.root)
			l := procLease("harness - " + path)
			l.Policy.Session = tc.session
			x, err := pf.ex.Start(context.Background(), l)
			if err != nil {
				t.Fatal(err)
			}
			lines, result := drain(t, x)
			if result.Outcome != OutcomeHandoff || result.Reason != tc.reason || result.Handoff != "Review the fixture output and finish the test." {
				t.Fatalf("outcome %+v, events %q", result, lines)
			}
		})
	}
}

// sessionScript writes a harness transcript: the session's start, then lines.
func sessionScript(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	all := append([]string{`{"version":"` + claudecode.Pinned + `"}`,
		`{"in":{"type":"control_request","request_id":"lucy_init","request":{"subtype":"initialize"}}}`,
		`{"in":{"type":"user","message":{"role":"user"}}}`}, lines...)
	if err := os.WriteFile(path, []byte(strings.Join(all, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const (
	scriptTold     = `{"in":{"type":"user","message":{"role":"user"}}}`
	scriptWorking  = `{"out":{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","name":"Read"}]}}}`
	scriptFinished = `{"out":{"type":"result","subtype":"success","num_turns":1,"result":"The work is finished."}}`
	scriptHandoff  = `{"out":{"type":"result","subtype":"success","num_turns":2,"result":"lucy:handoff\nContinue with the parser."}}`
)

// boundedRun plays script in mode in a leased worktree: a repository with one commit on the run's
// branch, then changed by prepare.
func boundedRun(t *testing.T, mode, script string, session resourcepolicy.Session, checks Checks, prepare func(dir string)) ([]string, Result) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	pf := newProc(t)
	pf.ex.Harness, pf.ex.Checks = claudecode.Adapter{}, checks
	harnessLogin(t, pf.root)
	pf.ex.prepare = func(dir string) error {
		gitIn(t, dir, "init", "--quiet", "--initial-branch=lucy/f1-2")
		gitIn(t, dir, "commit", "--quiet", "--allow-empty", "-m", "the work")
		if prepare != nil {
			prepare(dir)
		}
		return nil
	}
	l := procLease(mode + " - " + script)
	l.Worktree, l.Branch, l.Policy.Session = t.TempDir(), "lucy/f1-2", session
	x, err := pf.ex.Start(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	return drain(t, x)
}

func TestResourceWallLimitTellsAWorkingPilotAtOnce(t *testing.T) {
	limits := resourcepolicy.Session{WallSeconds: 1, HandoffSeconds: 10}
	lines, res := boundedRun(t, "harness", sessionScript(t, scriptWorking, scriptTold, scriptHandoff), limits, nil, nil)
	if res.Outcome != OutcomeHandoff || res.Reason != "wall_time" || res.Handoff != "Continue with the parser." {
		t.Fatalf("outcome %+v, events %q", res, lines)
	}
	// Told, it never answers: the handoff interval ends the session.
	limits.HandoffSeconds = 1
	lines, res = boundedRun(t, "harness-on", sessionScript(t, scriptWorking, scriptTold), limits, nil, nil)
	if res.Outcome != OutcomeNeedsOwner || res.Need != NeedHandoff || !strings.Contains(res.Reason, "wall_time") {
		t.Fatalf("outcome %+v, events %q", res, lines)
	}
}

func TestResourceWallTimeStopsWhileTheOwnerIsAsked(t *testing.T) {
	pf := newProc(t)
	pf.ex.Harness = claudecode.Adapter{}
	harnessLogin(t, pf.root)
	l := procLease("harness - " + transcript(t, "ask"))
	l.Policy.Session = resourcepolicy.Session{WallSeconds: 2, HandoffSeconds: 1}
	x, err := pf.ex.Start(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for asked := false; !asked; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the session never asked")
		}
		for _, e := range x.Poll().Events {
			asked = asked || e.Kind == KindAsking
		}
	}
	time.Sleep(4 * time.Second) // longer than the wall time and the handoff interval together
	if err := x.(Answerer).Answer("use the staging account"); err != nil {
		t.Fatal(err)
	}
	if lines, res := drain(t, x); res.Outcome != OutcomeDone {
		t.Fatalf("the owner's time counted: %+v, events %q", res, lines)
	}
}

func TestResourceWallTimeStopsDuringLucysChecks(t *testing.T) {
	limits := resourcepolicy.Session{WallSeconds: 2, HandoffSeconds: 1}
	lines, res := boundedRun(t, "harness", sessionScript(t, scriptFinished), limits, &fakeChecks{script: "sleep 4"}, nil)
	if res.Outcome != OutcomeDone || !strings.Contains(strings.Join(lines, "|"), "lucy check passed") {
		t.Fatalf("the check's time counted: %+v, events %q", res, lines)
	}
}

// A turn that ends as a limit is reached goes through lucy's gates: finished work is delivered, and
// only work the gates send back goes to the next session.
func TestResourceLimitKeepsAFinishedTurn(t *testing.T) {
	limits := resourcepolicy.Session{Turns: 1, HandoffSeconds: 10}
	lines, res := boundedRun(t, "harness", sessionScript(t, scriptFinished), limits, &fakeChecks{script: "true"}, nil)
	if res.Outcome != OutcomeDone || !strings.Contains(strings.Join(lines, "|"), "session limit reached: turns") {
		t.Fatalf("outcome %+v, events %q", res, lines)
	}
	counter := filepath.Join(t.TempDir(), "runs")
	lines, res = boundedRun(t, "harness", sessionScript(t, scriptFinished,
		scriptTold, scriptHandoff), limits, &fakeChecks{counter: counter}, nil)
	if res.Outcome != OutcomeHandoff || res.Handoff != "Continue with the parser." || runs(t, counter) != 1 {
		t.Fatalf("outcome %+v after %d checks, events %q", res, runs(t, counter), lines)
	}
}

func TestResourceHostHandoffNeedsACleanCheckpointOnItsBranch(t *testing.T) {
	limits := resourcepolicy.Session{Turns: 1, HandoffSeconds: 10}
	for name, tc := range map[string]struct {
		prepare func(dir string)
		why     string
	}{
		"clean": {nil, ""},
		"dirty": {func(dir string) {
			if err := os.WriteFile(filepath.Join(dir, "later.txt"), []byte("later\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "not committed"},
		"detached": {func(dir string) { gitIn(t, dir, "checkout", "--quiet", "--detach") }, "not on the run's branch"},
	} {
		t.Run(name, func(t *testing.T) {
			lines, res := boundedRun(t, "harness", sessionScript(t, scriptHandoff), limits, nil, tc.prepare)
			if tc.why == "" && res.Outcome == OutcomeHandoff {
				return
			}
			if tc.why == "" || res.Outcome != OutcomeNeedsOwner || res.Need != NeedHandoff || !strings.Contains(res.Reason, tc.why) {
				t.Fatalf("outcome %+v, events %q", res, lines)
			}
		})
	}
}

// A Pilot stopped after it wrote its handoff ends stopped, and its notes are kept.
func TestResourceStopKeepsTheHandoffText(t *testing.T) {
	pf := newProc(t)
	pf.ex.Harness = claudecode.Adapter{}
	harnessLogin(t, pf.root)
	l := procLease("harness-on - " + sessionScript(t, scriptHandoff))
	l.Policy.Session = resourcepolicy.Session{Turns: 1, HandoffSeconds: 20}
	x, err := pf.ex.Start(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	pe := x.(*processExecution)
	deadline := time.Now().Add(15 * time.Second)
	for written := false; !written; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the Pilot never handed off")
		}
		pe.mu.Lock()
		written = pe.session.handoff != ""
		pe.mu.Unlock()
	}
	x.Stop()
	if lines, res := drain(t, x); res.Outcome != OutcomeStopped || res.Handoff != "Continue with the parser." {
		t.Fatalf("outcome %+v, events %q", res, lines)
	}
}
