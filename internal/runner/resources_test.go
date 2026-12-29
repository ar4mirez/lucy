package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

func TestResourceWallLimitRecordsMissingHandoff(t *testing.T) {
	pf := newProc(t)
	pf.ex.Harness = claudecode.Adapter{}
	harnessLogin(t, pf.root)
	l := procLease("harness-on - " + transcript(t, "ask"))
	l.Policy.Session = resourcepolicy.Session{WallSeconds: 1, HandoffSeconds: 1}
	x, err := pf.ex.Start(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	lines, result := drain(t, x)
	if result.Outcome != OutcomeNeedsOwner || result.Need != NeedHandoff || !strings.Contains(result.Reason, "wall_time") {
		t.Fatalf("outcome %+v, events %q", result, lines)
	}
}
