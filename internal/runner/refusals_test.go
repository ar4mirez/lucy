package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/harness/claudecode"
)

// The oracle is issue 230: a Pilot whose every tool call is refused keeps asking, and each ask costs
// tokens. After RefusalLimit refusals in a row, or of one tool that was never allowed, the session
// ends and the run is the owner's to decide, naming what was refused.

func TestTheRefusalBreakerCountsInARowAndPerTool(t *testing.T) {
	const why = "refused tool: Bash: no rule allows this action"
	t.Run("in a row", func(t *testing.T) {
		var b refusalBreaker
		for i := 1; i < RefusalLimit; i++ {
			if got := b.observe([]string{"Bash", "Edit", "WebFetch"}[i%3], true, why); got != "" {
				t.Fatalf("refusal %d tripped it: %s", i, got)
			}
		}
		got := b.observe("Read", true, why)
		if !strings.Contains(got, fmt.Sprintf("%d tool calls in a row", RefusalLimit)) || !strings.Contains(got, why) {
			t.Fatalf("refusal %d: %q", RefusalLimit, got)
		}
		if again := b.observe("Read", true, why); again != "" {
			t.Fatalf("it trips once: %q", again)
		}
	})
	t.Run("an allowed call ends the row", func(t *testing.T) {
		var b refusalBreaker
		for round := range 10 {
			for range RefusalLimit - 1 {
				if got := b.observe("Bash", true, why); got != "" {
					t.Fatalf("round %d tripped it: %s", round, got)
				}
			}
			b.observe("Bash", false, "allowed tool: Bash")
		}
	})
	t.Run("one tool that is never allowed", func(t *testing.T) {
		var b refusalBreaker
		var got string
		for i := 0; got == "" && i < 100; i++ {
			b.observe("Read", false, "allowed tool: Read") // other tools work, so no row builds
			got = b.observe("Bash", true, why)
		}
		if !strings.Contains(got, "Bash was refused 5 times without being allowed once") {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("an allowed call of the tool clears its count", func(t *testing.T) {
		var b refusalBreaker
		for round := range 10 {
			for range RefusalLimit - 1 {
				b.observe("Read", false, "allowed tool: Read")
				if got := b.observe("Bash", true, why); got != "" {
					t.Fatalf("round %d tripped it: %s", round, got)
				}
			}
			b.observe("Bash", false, "allowed tool: Bash")
		}
	})
	t.Run("tools the model names do not grow it without bound", func(t *testing.T) {
		var b refusalBreaker
		for i := range 10 * maxRefusedTools {
			b.observe(fmt.Sprintf("Tool%d", i), false, "x") // allowed: never counted
			b.observe(fmt.Sprintf("Tool%d", i), true, why)
			b.observe("Read", false, "allowed tool: Read")
			if len(b.byTool) > maxRefusedTools {
				t.Fatalf("%d tools tracked", len(b.byTool))
			}
		}
	})
}

// refusingTranscript writes a harness transcript in which the Pilot asks to run Bash n times, is
// refused each time, and then reports its result.
func refusingTranscript(t *testing.T, n int) string {
	t.Helper()
	b, err := os.ReadFile(transcript(t, "project"))
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		switch {
		case strings.Contains(l, `"can_use_tool"`):
			for i := 1; i <= n; i++ {
				req := strings.ReplaceAll(l, "req_1", fmt.Sprintf("req_%d", i))
				lines = append(lines, req)
				lines = append(lines, fmt.Sprintf(`{"in":{"type":"control_response","response":{"subtype":"success","request_id":"req_%d","response":{"behavior":"deny"}}}}`, i))
			}
		case strings.Contains(l, `"request_id":"req_1"`) && strings.Contains(l, `"in"`):
			// the one recorded response: replaced above
		default:
			lines = append(lines, l)
		}
	}
	dir := t.TempDir()
	// the transcript's project is found beside it
	if err := os.CopyFS(filepath.Join(dir, "repo"), os.DirFS(filepath.Join(filepath.Dir(transcript(t, "project")), "repo"))); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "refusing.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A session whose tool calls are all refused ends at the threshold, needing the owner, with the
// refused tool and the reason in the run's reason and one note in its events; nothing it asks later
// is acted on.
func TestASessionWhoseEveryToolCallIsRefusedEndsAtTheThreshold(t *testing.T) {
	pf := newProc(t)
	pf.ex.Harness = claudecode.Adapter{}
	harnessLogin(t, pf.root)
	x, err := pf.ex.Start(context.Background(), procLease("harness - "+refusingTranscript(t, 3*RefusalLimit)))
	if err != nil {
		t.Fatal(err)
	}
	lines, res := drain(t, x)
	if res.Outcome != OutcomeNeedsOwner || res.Need != NeedRefused || !KnownNeed(res.Need) {
		t.Fatalf("result %+v, events %q", res, lines)
	}
	if !strings.Contains(res.Reason, "Bash") || !strings.Contains(res.Reason, fmt.Sprintf("%d tool calls in a row were refused", RefusalLimit)) {
		t.Errorf("the reason does not name the tool and the count: %q", res.Reason)
	}
	notes := 0
	for _, l := range lines {
		if strings.Contains(l, "the refusal breaker ended the session") {
			notes++
		}
	}
	if notes != 1 {
		t.Errorf("%d breaker notes in %q, want one", notes, lines)
	}
	if left := scratchLeft(t, pf.root); len(left) != 0 {
		t.Errorf("scratch left: %v", left)
	}
}

// One refusal fewer than the threshold ends nothing: the session reports its result as it would.
func TestRefusalsBelowTheThresholdEndNothing(t *testing.T) {
	pf := newProc(t)
	pf.ex.Harness = claudecode.Adapter{}
	harnessLogin(t, pf.root)
	x, err := pf.ex.Start(context.Background(), procLease("harness - "+refusingTranscript(t, RefusalLimit-1)))
	if err != nil {
		t.Fatal(err)
	}
	lines, res := drain(t, x)
	if res.Outcome != OutcomeDone || res.Need != "" {
		t.Fatalf("result %+v, events %q", res, lines)
	}
	for _, l := range lines {
		if strings.Contains(l, "refusal breaker") {
			t.Errorf("the breaker spoke below its threshold: %q", l)
		}
	}
}
