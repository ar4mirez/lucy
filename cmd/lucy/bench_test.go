package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/bench"
	"github.com/ar4mirez/lucy/internal/daemon"
	"github.com/ar4mirez/lucy/internal/eventstore"
)

func TestBenchReportShowsJudgments(t *testing.T) {
	sock := startDaemonWith(t, func(db string) {
		res := filepath.Join(filepath.Dir(filepath.Dir(db)), "config", "lucy", "resources")
		if err := os.MkdirAll(res, 0o700); err != nil {
			t.Fatal(err)
		}
		const airspace = "apiVersion: lucy/v1alpha1\nkind: Airspace\nmetadata: { name: acme, namespace: acme }\nspec: { bench: { minCaught: 1 } }\n"
		if err := os.WriteFile(filepath.Join(res, "airspace.yaml"), []byte(airspace), 0o600); err != nil {
			t.Fatal(err)
		}
		reg, err := daemon.Registry()
		if err != nil {
			t.Fatal(err)
		}
		st, err := eventstore.Open(t.Context(), db, eventstore.Options{Registry: reg, Projectors: daemon.Projectors()})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		c := bench.Case{Org: "acme", ID: "pr-12", Class: "fix", Runway: "web", Base: strings.Repeat("a", 40),
			Head: strings.Repeat("b", 40), Catches: []bench.Catch{
				{File: "a.go", Line: 1, Severity: "error", Title: "broken behavior", Blocking: true},
				{File: "b.go", Line: 2, Severity: "warning", Title: "choose a limit", Blocking: true},
				{File: "c.go", Line: 3, Severity: "warning", Title: "prefer simpler design", Blocking: true},
			}}
		r := bench.Replayed{Case: c.ID, Digest: bench.ReplayDigest(c), Engine: bench.Engine, Findings: []bench.Finding{
			{File: "a.go", Line: 1, Severity: "blocker"},
			{File: "b.go", Line: 2, Severity: "blocker"},
		}}
		if _, err := st.Append(t.Context(), bench.Stream(c.Org), eventstore.AnyVersion, "owner",
			bench.Imported{Case: c, Digest: bench.Digest(c)}, r); err != nil {
			t.Fatal(err)
		}
	})

	// Reclassify two catches through the CLI and RPC, using the replay already recorded.
	file := filepath.Join(t.TempDir(), "bench.jsonl")
	data := strings.ReplaceAll(`{"v":1,"type":"case","org":"acme","case":"pr-12","class":"fix","runway":"web","base":"BASE","head":"HEAD"}
{"v":1,"type":"catch","case":"pr-12","file":"a.go","line":1,"severity":"error","title":"broken behavior","blocking":true,"kind":"correctness"}
{"v":1,"type":"catch","case":"pr-12","file":"b.go","line":2,"severity":"warning","title":"choose a limit","blocking":true,"kind":"judgment"}
{"v":1,"type":"catch","case":"pr-12","file":"c.go","line":3,"severity":"warning","title":"prefer simpler design","blocking":true,"kind":"judgment"}
`, "BASE", strings.Repeat("a", 40))
	data = strings.ReplaceAll(data, "HEAD", strings.Repeat("b", 40))
	if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := lucy("bench", "import", "--socket", sock, file); code != 0 || !strings.Contains(out, "imported: 1\n") {
		t.Fatalf("import: %d stdout %q stderr %q", code, out, errOut)
	}

	code, out, errOut := lucy("bench", "report", "--socket", sock, "--org", "acme")
	if code != 0 || !strings.Contains(out, "judgment_caught,judgment_missed}") ||
		!strings.Contains(out, "judgment caught: acme/fix pr-12 b.go:2 choose a limit\n") ||
		!strings.Contains(out, "judgment missed: acme/fix pr-12 c.go:3 prefer simpler design\n") {
		t.Fatalf("text report: %d stdout %q stderr %q", code, out, errOut)
	}
	code, out, errOut = lucy("bench", "report", "--socket", sock, "--org", "acme", "--json")
	var report api.BenchReport
	if err := json.Unmarshal([]byte(out), &report); code != 0 || err != nil || len(report.Classes) != 1 {
		t.Fatalf("JSON report: %d stdout %q stderr %q decode %v", code, out, errOut, err)
	}
	k := report.Classes[0]
	if !k.GateOpen || !k.Matching || k.Blocking != 1 || k.Caught != 1 || k.Missed != 0 ||
		k.JudgmentCaught != 1 || k.JudgmentMissed != 1 ||
		!slices.Equal(k.JudgmentCatches, []string{"pr-12 b.go:2 choose a limit"}) ||
		!slices.Equal(k.JudgmentMisses, []string{"pr-12 c.go:3 prefer simpler design"}) {
		t.Fatalf("class %+v", k)
	}
}
