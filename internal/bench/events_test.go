package bench_test

import (
	"context"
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
