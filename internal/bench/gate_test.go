package bench_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/bench"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/spec"
)

// The oracle is the takeover gate as decided for LUCY-VAL-008: a class qualifies only when every
// case replayed (none failed, none pending), at least the gate's share of its blocking catches was
// caught (70% by default) and at least its minimum (3 by default), per org.

func TestJudge(t *testing.T) {
	def := bench.DefaultGate
	if def.CaughtPercent != 70 || def.MinCaught != 3 {
		t.Fatalf("the default gate %+v", def)
	}
	for name, c := range map[string]struct {
		cr   bench.ClassReport
		g    bench.Gate
		open bool
		why  string
	}{
		"all three caught":       {bench.ClassReport{Blocking: 3, Caught: 3}, def, true, ""},
		"two of two: too few":    {bench.ClassReport{Blocking: 2, Caught: 2}, def, false, "2 correctness blockers caught, fewer than the 3 required"},
		"nothing to measure":     {bench.ClassReport{}, def, false, "0 correctness blockers caught, fewer than the 3 required"},
		"one missed":             {bench.ClassReport{Blocking: 5, Caught: 4}, def, true, ""},
		"two missed":             {bench.ClassReport{Blocking: 5, Caught: 3}, def, false, "3 of 5 correctness blockers caught, under the 70% required"},
		"one missed under 80%":   {bench.ClassReport{Blocking: 5, Caught: 4}, bench.Gate{CaughtPercent: 80, MinCaught: 3}, true, ""},
		"just under 80%":         {bench.ClassReport{Blocking: 100, Caught: 79}, bench.Gate{CaughtPercent: 80, MinCaught: 3}, false, "79 of 100"},
		"a pending case":         {bench.ClassReport{Blocking: 3, Caught: 3, Pending: 1}, def, false, "1 cases not replayed yet"},
		"a failed replay":        {bench.ClassReport{Blocking: 3, Caught: 3, Failed: 1}, def, false, "1 cases failed to replay"},
		"a minimum of one":       {bench.ClassReport{Blocking: 1, Caught: 1}, bench.Gate{CaughtPercent: 100, MinCaught: 1}, true, ""},
		"extras do not close it": {bench.ClassReport{Blocking: 3, Caught: 3, Extra: 9}, def, true, ""},
	} {
		open, why := bench.Judge(c.cr, c.g)
		if open != c.open || !strings.Contains(why, c.why) || open != (why == "") {
			t.Errorf("%s: %v %q", name, open, why)
		}
	}
}

func TestJudgeWithMixedCatchKinds(t *testing.T) {
	c := bench.Case{ID: "c1", Org: "acme", Class: "ship", Catches: []bench.Catch{
		{File: "a.go", Title: "implicit correctness", Blocking: true},
		{File: "b.go", Title: "explicit correctness", Blocking: true, Kind: bench.Correctness},
		{File: "c.go", Title: "judgment caught", Blocking: true, Kind: bench.Judgment},
		{File: "d.go", Title: "judgment missed", Blocking: true, Kind: bench.Judgment, Check: true},
	}}
	adjudicate(&c, 0, 2, 1)
	r := bench.Replayed{Case: c.ID, Digest: bench.ReplayDigest(c), Engine: bench.Engine, ReviewSeq: 1, Findings: []bench.Finding{
		{File: "a.go", Severity: "blocker"},
		{File: "c.go", Severity: "blocker"},
		{File: "b.go", Severity: "blocker"},
	}}
	for _, tc := range []struct {
		name     string
		findings int
		minimum  int
		open     bool
	}{
		{"judgment miss leaves the gate open", 3, 2, true},
		{"judgment catch cannot meet the minimum", 3, 3, false},
		{"correctness miss closes the gate", 2, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r.Findings = r.Findings[:tc.findings]
			report := bench.Report([]bench.Case{c}, map[string]bench.Replayed{"acme/c1": r})[0]
			if report.Blocking != 2 || report.Caught != tc.findings-1 || report.JudgmentCaught != 1 ||
				report.JudgmentMissed != 1 || report.Unmeasurable != 0 || report.Extra != 0 {
				t.Fatalf("report %+v", report)
			}
			if open, why := bench.Judge(report, bench.Gate{CaughtPercent: 100, MinCaught: tc.minimum}); open != tc.open {
				t.Fatalf("gate open = %v, want %v (%s)", open, tc.open, why)
			}
		})
	}
}

func airspace(org string, b map[string]any) spec.Resource {
	r := spec.Resource{APIVersion: spec.LucyAPIVersion, Kind: "Airspace", Metadata: spec.Metadata{Name: org, Namespace: org}, Spec: map[string]any{}}
	if b != nil {
		r.Spec["bench"] = b
	}
	return r
}

func TestGates(t *testing.T) {
	gs := bench.Gates([]spec.Resource{
		airspace("acme", nil),
		airspace("beta", map[string]any{"caughtPercent": json.Number("90"), "minCaught": json.Number("5")}),
		airspace("gamma", map[string]any{"minCaught": json.Number("1")}),
		{APIVersion: spec.LucyAPIVersion, Kind: "Runway", Metadata: spec.Metadata{Name: "web", Namespace: "delta"}, Spec: map[string]any{}},
	})
	want := map[string]bench.Gate{"acme": bench.DefaultGate, "beta": {CaughtPercent: 90, MinCaught: 5}, "gamma": {CaughtPercent: 70, MinCaught: 1}}
	if len(gs) != len(want) {
		t.Fatalf("%+v", gs)
	}
	for org, g := range want {
		if gs[org] != g {
			t.Errorf("%s: %+v, want %+v", org, gs[org], g)
		}
	}
}

func openStore(t *testing.T) *eventstore.Store {
	t.Helper()
	reg, err := eventstore.NewRegistry(bench.Payloads()...)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil { // the store refuses a directory others can read
		t.Fatal(err)
	}
	s, err := eventstore.Open(context.Background(), filepath.Join(dir, "events.db"),
		eventstore.Options{Registry: reg, Projectors: []eventstore.Projector{bench.Projector{}}, SnapshotDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestGatesAreRecordedAndOpenDecides(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	// Each change of an org's gate is recorded, the default included; an unchanged one is not.
	for i, c := range []struct {
		gates map[string]bench.Gate
		want  int
	}{
		{map[string]bench.Gate{"acme": bench.DefaultGate}, 1},
		{map[string]bench.Gate{"acme": bench.DefaultGate}, 0},
		{map[string]bench.Gate{"acme": {CaughtPercent: 100, MinCaught: 4}}, 1},
	} {
		if n, err := bench.RecordGates(ctx, s, "daemon", c.gates); err != nil || n != c.want {
			t.Fatalf("record %d: %d %v", i, n, err)
		}
	}
	rec, err := bench.RecordedGates(ctx, s, "acme")
	if err != nil || rec["acme"].MinCaught != 4 || rec["acme"].Seq == 0 {
		t.Fatalf("recorded %+v %v", rec, err)
	}
	// A reload's gate changes are recorded together or not at all: beta's append fails, so acme's
	// change is not recorded either.
	if n, err := bench.RecordGates(ctx, s, "daemon", map[string]bench.Gate{
		"acme": {CaughtPercent: 90, MinCaught: 4}, "beta\x01": bench.DefaultGate}); err == nil || n != 0 {
		t.Fatalf("a failed append: %d %v", n, err)
	}
	if rec, err := bench.RecordedGates(ctx, s, ""); err != nil || len(rec) != 1 || rec["acme"].CaughtPercent != 100 {
		t.Fatalf("after a failed append: %+v %v", rec, err)
	}
	if n, err := bench.RecordGates(ctx, s, "daemon", map[string]bench.Gate{
		"acme": {CaughtPercent: 100, MinCaught: 4}, "beta": bench.DefaultGate, "gamma": bench.DefaultGate}); err != nil || n != 2 {
		t.Fatalf("two changed orgs: %d %v", n, err)
	}
	// Three cases of one class, each with a blocking catch lucy caught.
	for _, id := range []string{"c1", "c2", "c3"} {
		c := bench.Case{Org: "acme", ID: id, Class: "bugfix", Runway: "web", Base: base, Head: head,
			Catches: []bench.Catch{{File: "a.go", Line: 10, Severity: "error", Title: "t", Blocking: true}}}
		adjudicate(&c, 0)
		r := bench.Replayed{Case: id, Digest: bench.ReplayDigest(c), Engine: bench.Engine, ReviewSeq: 1,
			Findings: []bench.Finding{{Severity: "blocker", File: "a.go", Line: 11, Title: "t"}}}
		if _, err := s.Append(ctx, bench.Stream("acme"), eventstore.AnyVersion, "owner", bench.Imported{Case: c, Digest: bench.Digest(c)}, r); err != nil {
			t.Fatal(err)
		}
	}
	// Three caught, but the recorded gate asks for four.
	if open, why, err := bench.Open(ctx, s, "acme", "bugfix"); err != nil || open || !strings.Contains(why, "fewer than the 4 required") {
		t.Fatalf("under a minimum of four: %v %q %v", open, why, err)
	}
	// Back to the default: three are enough.
	if _, err := bench.RecordGates(ctx, s, "daemon", map[string]bench.Gate{"acme": bench.DefaultGate}); err != nil {
		t.Fatal(err)
	}
	if open, why, err := bench.Open(ctx, s, "acme", "bugfix"); err != nil || !open || why != "" {
		t.Fatalf("under the default: %v %q %v", open, why, err)
	}
	if open, _, err := bench.Open(ctx, s, "acme", "feature"); open || !errors.Is(err, bench.ErrNoCases) {
		t.Fatalf("a class with no case: %v %v", open, err)
	}
	// An org with nothing recorded is judged by the default gate.
	if open, _, err := bench.Open(ctx, s, "other", "bugfix"); open || !errors.Is(err, bench.ErrNoCases) {
		t.Fatalf("another org: %v %v", open, err)
	}
}

func TestNamedComparisonsCannotOpenOrCloseTakeoverGate(t *testing.T) {
	ctx := t.Context()
	s := openStore(t)
	if _, err := bench.RecordGates(ctx, s, "daemon", map[string]bench.Gate{
		"acme": {CaughtPercent: 100, MinCaught: 1},
	}); err != nil {
		t.Fatal(err)
	}
	c := bench.Case{Org: "acme", ID: "c1", Class: "bugfix", Runway: "web", Base: base, Head: head,
		Catches: []bench.Catch{{File: "a.go", Line: 10, Severity: "error", Title: "issue", Blocking: true}}}
	adjudicate(&c, 0)
	caught := replayed(c, bench.Finding{File: "a.go", Line: 10, Severity: "blocker"})
	missed := replayed(c)
	record := func(p ...eventstore.Payload) {
		t.Helper()
		if _, err := s.Append(ctx, bench.Stream(c.Org), eventstore.AnyVersion, "daemon", p...); err != nil {
			t.Fatal(err)
		}
	}
	judge := func(wantOpen bool) {
		t.Helper()
		open, why, err := bench.Open(ctx, s, c.Org, c.Class)
		if err != nil || open != wantOpen {
			t.Fatalf("takeover gate open = %t, want %t (%s, %v)", open, wantOpen, why, err)
		}
	}
	configuration := bench.Configuration{Name: "alternative", ModelFamily: "anthropic", Harness: bench.ReviewerHarness}
	record(bench.Imported{Case: c, Digest: bench.Digest(c)}, bench.Compared{Replayed: caught, Configuration: configuration, CostTokens: 120})
	judge(false)
	results, err := bench.Comparisons(ctx, s, c.Org)
	if err != nil {
		t.Fatal(err)
	}
	if reports := results.Reports([]bench.Case{c}); len(reports) != 1 || reports[0].Caught != 1 || reports[0].CostTokens != 120 {
		t.Fatalf("comparison should show the caught blocker: %+v", reports)
	}
	record(caught)
	judge(true)
	record(bench.Compared{Replayed: missed, Configuration: configuration})
	judge(true)
	record(missed, bench.Compared{Replayed: caught, Configuration: configuration})
	judge(false)
}
