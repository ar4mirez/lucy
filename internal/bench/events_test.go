package bench_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/bench"
	"github.com/ar4mirez/lucy/internal/eventstore"
)

func TestImportUpdatesTaskTextOnAnExistingV1Event(t *testing.T) {
	ctx := context.Background()
	reg, err := eventstore.NewRegistry(bench.Payloads()...)
	if err != nil {
		t.Fatal(err)
	}
	// An import recorded before task text was added, including its original digest.
	const digest = "6ac6c6f30780c15f8ce78fd7c93ce7b874d0e3a728bddcc3eaa1fbf7f176a8c7"
	payload := `{"case":{"org":"acme","case":"pr-12","class":"bugfix","runway":"web","base":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","head":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","catches":null},"digest":"` + digest + `"}`
	old, err := reg.Decode(eventstore.Event{Type: "bench.imported", TypeVersion: 1, Payload: []byte(payload)})
	if err != nil {
		t.Fatal(err)
	}
	store := openStore(t)
	if _, err := store.Append(ctx, bench.Stream("acme"), eventstore.AnyVersion, "owner", old); err != nil {
		t.Fatal(err)
	}
	if err := store.Rebuild(ctx, "bench"); err != nil {
		t.Fatal(err)
	}
	r := bench.Recorder{Store: store, Known: func(org string) bool { return org == "acme" }}
	c := bench.Case{Org: "acme", ID: "pr-12", Class: "bugfix", Runway: "web", Base: base, Head: head}
	if out, err := r.Import(ctx, "owner", c); err != nil || out != bench.Unchanged {
		t.Fatalf("legacy re-import %q, err %v", out, err)
	}
	c.Goal, c.Acceptance = "Fix failed login", "Return an error and leave the session open."
	if out, err := r.Import(ctx, "owner", c); err != nil || out != bench.Recorded {
		t.Fatalf("task text update %q, err %v", out, err)
	}
	if err := store.Rebuild(ctx, "bench"); err != nil {
		t.Fatal(err)
	}
	cases, err := bench.List(ctx, store, "acme")
	if err != nil || len(cases) != 1 || cases[0].Goal != c.Goal || cases[0].Acceptance != c.Acceptance {
		t.Fatalf("rebuilt cases %+v, err %v", cases, err)
	}
}

func TestImportUpdatesCatchKindOnAnExistingV2Event(t *testing.T) {
	ctx := context.Background()
	reg, err := eventstore.NewRegistry(bench.Payloads()...)
	if err != nil {
		t.Fatal(err)
	}
	const digest = "dc0ca7114be33f7f3e1c4b0f391f22550341a22d39fdfc03233fa9c6dc4ee9dc"
	payload := `{"case":{"org":"acme","case":"pr-12","class":"bugfix","runway":"web","base":"` + base + `","head":"` + head + `","catches":[{"file":"a.go","line":1,"severity":"warning","title":"pick a timeout","blocking":true}],"goal":"Handle timeouts"},"digest":"` + digest + `"}`
	old, err := reg.Decode(eventstore.Event{Type: "bench.imported", TypeVersion: 2, Payload: []byte(payload)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Decode(eventstore.Event{Type: "bench.imported", TypeVersion: 2,
		Payload: []byte(strings.Replace(payload, `"blocking":true`, `"blocking":true,"kind":"judgment"`, 1))}); err == nil {
		t.Fatal("v2 unexpectedly accepted a v3 catch")
	}
	store := openStore(t)
	replay := bench.Replayed{Case: "pr-12", Digest: digest, Engine: bench.Engine}
	if _, err := store.Append(ctx, bench.Stream("acme"), eventstore.AnyVersion, "owner", old, replay); err != nil {
		t.Fatal(err)
	}
	recorder := bench.Recorder{Store: store, Known: func(org string) bool { return org == "acme" }}
	c, err := bench.List(ctx, store, "acme")
	if err != nil || len(c) != 1 || len(c[0].Catches) != 1 || c[0].Catches[0].Kind != "" || !bench.Current(c[0], replay, true) {
		t.Fatalf("original case %+v, err %v", c, err)
	}
	update := c[0]
	update.Goal = "" // preserve the v2 goal
	update.Catches[0].Kind = bench.Correctness
	if out, err := recorder.Import(ctx, "owner", update); err != nil || out != bench.Unchanged {
		t.Fatalf("explicit default: %q, err %v", out, err)
	}
	update.Catches[0].Kind = bench.Judgment
	if out, err := recorder.Import(ctx, "owner", update); err != nil || out != bench.Recorded {
		t.Fatalf("kind update: %q, err %v", out, err)
	}
	if out, err := recorder.Import(ctx, "owner", update); err != nil || out != bench.Unchanged {
		t.Fatalf("kind re-import: %q, err %v", out, err)
	}
	if err := store.Rebuild(ctx, "bench"); err != nil {
		t.Fatal(err)
	}
	c, err = bench.List(ctx, store, "acme")
	if err != nil || len(c) != 1 || c[0].Goal != "Handle timeouts" || c[0].Catches[0].Kind != bench.Judgment || !bench.Current(c[0], replay, true) {
		t.Fatalf("rebuilt case %+v, err %v", c, err)
	}
	update.Catches[0].Title = "change the baseline"
	if _, err := recorder.Import(ctx, "owner", update); !errors.Is(err, bench.ErrConflict) {
		t.Fatalf("baseline change: %v", err)
	}
	update.Catches[0].Title = "pick a timeout"
	update.Catches[0].Kind = ""
	if out, err := recorder.Import(ctx, "owner", update); err != nil || out != bench.Recorded {
		t.Fatalf("restore default: %q, err %v", out, err)
	}
}

func TestImportUpdatesScoringAndRegradesAnExistingCase(t *testing.T) {
	reg, err := eventstore.NewRegistry(bench.Payloads()...)
	if err != nil {
		t.Fatal(err)
	}
	const digest = "dc0ca7114be33f7f3e1c4b0f391f22550341a22d39fdfc03233fa9c6dc4ee9dc"
	payload := `{"case":{"org":"acme","case":"pr-12","class":"bugfix","runway":"web","base":"` + base + `","head":"` + head + `","catches":[{"file":"a.go","line":1,"severity":"warning","title":"pick a timeout","blocking":true,"kind":"correctness"}],"goal":"Handle timeouts"},"digest":"` + digest + `"}`
	old, err := reg.Decode(eventstore.Event{Type: "bench.imported", TypeVersion: 3, Payload: []byte(payload)})
	if err != nil {
		t.Fatal(err)
	}
	store := openStore(t)
	r := bench.Replayed{Case: "pr-12", Digest: digest, Engine: bench.Engine, ReviewSeq: 7,
		Findings: []bench.Finding{{File: "a.go", Line: 44, Severity: "blocker"}}}
	if _, err := store.Append(t.Context(), bench.Stream("acme"), eventstore.AnyVersion, "owner", old, r); err != nil {
		t.Fatal(err)
	}
	cases, err := bench.List(t.Context(), store, "acme")
	if err != nil || len(cases) != 1 || !bench.Current(cases[0], r, true) {
		t.Fatalf("legacy case: %+v, err %v", cases, err)
	}
	recorder := bench.Recorder{Store: store, Known: func(org string) bool { return org == "acme" }}
	c := cases[0]
	c.Catches[0].Key = "timeout"
	c.Catches[0].Anchors = []bench.Anchor{{File: "a.go", Line: 41, EndLine: 44}}
	c.Adjudications = []bench.Adjudication{{Head: c.Head, CatchKey: "timeout", ReviewSeq: 7, Finding: 1,
		Verdict: bench.SameIssue, Reason: "Same synthetic contract and failure."}}
	if out, err := recorder.Import(t.Context(), "owner", c); err != nil || out != bench.Recorded || !bench.Current(c, r, true) {
		t.Fatalf("scoring update: %q, err %v", out, err)
	}
	if err := store.Rebuild(t.Context(), "bench"); err != nil {
		t.Fatal(err)
	}
	cases, err = bench.List(t.Context(), store, "acme")
	if err != nil || len(cases) != 1 || !bench.Current(cases[0], r, true) || cases[0].Catches[0].Line != 1 {
		t.Fatalf("rebuilt cases: %+v, err %v", cases, err)
	}
	if caught, _, _, _ := bench.Match(cases[0], r); len(caught) != 1 {
		t.Fatalf("scoring evidence after rebuild: %+v", cases[0])
	}
	c.Catches[0].Blocking = false
	if out, err := recorder.Import(t.Context(), "owner", c); err != nil || out != bench.Recorded || bench.Current(c, r, true) {
		t.Fatalf("blocking label correction: %q, err %v", out, err)
	}
	if out, err := recorder.Import(t.Context(), "owner", c); err != nil || out != bench.Unchanged {
		t.Fatalf("identical correction: %q, err %v", out, err)
	}
}
