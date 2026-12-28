package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/bench"
	"github.com/ar4mirez/lucy/internal/daemon"
	"github.com/ar4mirez/lucy/internal/eventstore"
)

func TestBenchReportShowsJudgmentsAndLowerSeverity(t *testing.T) {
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
		r := bench.Replayed{Case: c.ID, Digest: bench.ReplayDigest(c), Engine: bench.Engine, ReviewSeq: 100, Findings: []bench.Finding{
			{File: "a.go", Line: 51, Severity: "blocker"},
			{File: "b.go", Line: 2, Severity: "blocker"},
			{File: "c.go", Line: 3, Severity: "minor", Title: "prefer simpler design"},
		}}
		comparison := bench.Compared{Replayed: bench.Replayed{Case: c.ID, Digest: r.Digest, Engine: bench.Engine, ReviewSeq: 101, Model: "alternate"},
			Configuration: bench.Configuration{Name: "alternative", ModelFamily: "anthropic", Harness: bench.ReviewerHarness},
			CostTokens:    420}
		if _, err := st.Append(t.Context(), bench.Stream(c.Org), eventstore.AnyVersion, "owner",
			bench.Imported{Case: c, Digest: bench.Digest(c)}, r, comparison); err != nil {
			t.Fatal(err)
		}
	})

	// Reclassify two catches through the CLI and RPC, using the replay already recorded.
	file := filepath.Join(t.TempDir(), "bench.jsonl")
	data := strings.ReplaceAll(`{"v":1,"type":"case","org":"acme","case":"pr-12","class":"fix","runway":"web","base":"BASE","head":"HEAD"}
{"v":1,"type":"catch","case":"pr-12","file":"a.go","line":1,"severity":"error","title":"broken behavior","blocking":true,"kind":"correctness","key":"broken","anchors":[{"file":"a.go","line":50,"end_line":52}]}
{"v":1,"type":"catch","case":"pr-12","file":"b.go","line":2,"severity":"warning","title":"choose a limit","blocking":true,"kind":"judgment","key":"limit"}
{"v":1,"type":"catch","case":"pr-12","file":"c.go","line":3,"severity":"warning","title":"prefer simpler design","blocking":true,"kind":"judgment","key":"simpler"}
{"v":1,"type":"adjudication","case":"pr-12","head":"HEAD","review_seq":100,"finding":1,"catch_key":"broken","verdict":"same-issue","reason":"Same synthetic issue."}
{"v":1,"type":"adjudication","case":"pr-12","head":"HEAD","review_seq":100,"finding":2,"catch_key":"limit","verdict":"same-issue","reason":"Same synthetic issue."}
{"v":1,"type":"adjudication","case":"pr-12","head":"HEAD","review_seq":100,"finding":3,"catch_key":"simpler","verdict":"same-issue","reason":"Same synthetic issue."}
`, "BASE", strings.Repeat("a", 40))
	data = strings.ReplaceAll(data, "HEAD", strings.Repeat("b", 40))
	if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := lucy("bench", "import", "--socket", sock, file); code != 0 || !strings.Contains(out, "imported: 1\n") {
		t.Fatalf("import: %d stdout %q stderr %q", code, out, errOut)
	}

	code, out, errOut := lucy("bench", "report", "--socket", sock, "--org", "acme")
	if code != 0 || !strings.Contains(out, "judgment_caught,judgment_missed,lower_severity}") ||
		!strings.Contains(out, "\n  acme,fix,true,true,1,1,0,0,1,1,0,0,0,") || !strings.Contains(out, ",,,1,1,1\n") ||
		!strings.Contains(out, "judgment caught: acme/fix pr-12 b.go:2 choose a limit\n") ||
		!strings.Contains(out, "judgment missed: acme/fix pr-12 c.go:3 prefer simpler design\n") ||
		!strings.Contains(out, "lower severity: acme/fix pr-12 simpler minor c.go:3 prefer simpler design\n") ||
		!strings.Contains(out, "acme,fix,alternative,anthropic,lucy-review,1,1,0,0,1,0,1,0.00,420\n") ||
		!strings.Contains(out, "comparison missed: acme/fix alternative/anthropic/lucy-review pr-12 a.go:50-52 broken behavior\n") {
		t.Fatalf("text report: %d stdout %q stderr %q", code, out, errOut)
	}
	code, out, errOut = lucy("bench", "ls", "--socket", sock)
	if code != 0 || !strings.Contains(out, "acme,pr-12,alternative,anthropic,lucy-review,alternate,replayed,420,101,,\n") {
		t.Fatalf("text list: %d stdout %q stderr %q", code, out, errOut)
	}
}

func TestBenchRunRefusesInvalidConfigurationFilesBeforeDialing(t *testing.T) {
	for _, data := range []string{
		`[]`,
		`[{"name":"example","model_family":"openai","harness":"lucy-review","route":"models"}]`,
		`[{"name":"example","name":"other","model_family":"openai","harness":"lucy-review"}]`,
	} {
		file := filepath.Join(t.TempDir(), "configs.json")
		if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		socket := filepath.Join(t.TempDir(), "unused.sock")
		if code, out, errOut := lucy("bench", "run", "--socket", socket, "--configs", file); code != 1 ||
			out != "" || !strings.Contains(errOut, "use a nonempty JSON array") {
			t.Fatalf("run with %s: %d stdout %q stderr %q", data, code, out, errOut)
		}
	}
}
