package claudecode_test

import (
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/harness"
	"github.com/ar4mirez/lucy/internal/harness/claudecode"
)

type sink struct{ io.Writer }

func (sink) Close() error { return nil }

func TestSelectedModelAndEffortAreExplicit(t *testing.T) {
	selection := harness.Selection{Harness: claudecode.Name, Version: claudecode.Pinned, Model: "claude-sonnet-4-6", Effort: "low"}
	a := claudecode.Adapter{}
	args := a.Args(harness.Session{Selection: selection})
	if !slices.Equal(args[len(args)-4:], []string{"--model", selection.Model, "--effort", selection.Effort}) {
		t.Fatal(args)
	}
	conn, err := a.Open(sink{io.Discard}, harness.Session{Selection: selection})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, exit := conn.Decode([]byte(`{"type":"system","subtype":"init","claude_code_version":"` + selection.Version +
		`","model":"` + selection.Model + `"}`)); exit != nil {
		t.Fatalf("refused exact model: %+v", exit)
	}
	if _, exit := conn.Decode([]byte(`{"type":"assistant","message":{"model":"claude-opus-4-6"}}`)); exit == nil || exit.OK {
		t.Fatalf("silent model replacement: %+v", exit)
	}
}

func TestSelectedModelKeepsTheHarnessAPIError(t *testing.T) {
	selection := harness.Selection{Harness: claudecode.Name, Version: claudecode.Pinned, Model: "claude-sonnet-4-6", Effort: "low"}
	conn, err := claudecode.Adapter{}.Open(sink{io.Discard}, harness.Session{Selection: selection})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, exit := conn.Decode([]byte(`{"type":"assistant","message":{"model":"<synthetic>","content":[{"type":"text","text":"usage limit reached"}]}}`)); exit != nil {
		t.Fatalf("local error message ended the session: %+v", exit)
	}
	_, exit := conn.Decode([]byte(`{"type":"result","subtype":"success","is_error":true,"result":"usage limit reached","total_cost_usd":0.5}`))
	if exit == nil || exit.OK || !strings.Contains(exit.Reason, "usage limit reached") || exit.CostMicros != 500000 {
		t.Fatalf("API error lost: %+v", exit)
	}
}
