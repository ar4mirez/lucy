package review

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/ar4mirez/lucy/internal/eventstore"
)

func TestVersionOneReviewResultsReplay(t *testing.T) {
	ctx := context.Background()
	reg, err := eventstore.NewRegistry(Payloads()...)
	if err != nil {
		t.Fatal(err)
	}
	store, err := eventstore.Open(ctx, filepath.Join(t.TempDir(), "lucy", "lucy.db"),
		eventstore.Options{Registry: reg, Projectors: []eventstore.Projector{Projector{}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	old := completedV1{Run: "f1#1", Commit: "previous", Model: "old-model", Family: "openai",
		Findings: []Finding{{Severity: Minor, File: "readme.md", Title: "A finding"}}}
	events, err := store.Append(ctx, Stream("acme"), eventstore.NoStream, "daemon", old)
	if err != nil {
		t.Fatal(err)
	}
	if decoded, err := eventstore.DecodeAs[completedV1](reg, events[0]); err != nil || decoded.Model != old.Model {
		t.Fatalf("legacy event did not decode: %+v, %v", decoded, err)
	}
	if err := store.Rebuild(ctx, (Projector{}).Name()); err != nil {
		t.Fatal(err)
	}
	got, seq, ok, err := LatestSeq(ctx, store, "acme", old.Run, old.Commit)
	if err != nil || !ok || seq != events[0].Seq || !got.Passed() || got.Model != old.Model ||
		len(got.Findings) != 1 || got.Findings[0] != old.Findings[0] {
		t.Fatalf("legacy event did not replay: %+v, %d, %t, %v", got, seq, ok, err)
	}
}

func TestOnlyARequestedVerdictReplacesTheRecordedOne(t *testing.T) {
	ctx := context.Background()
	reg, err := eventstore.NewRegistry(Payloads()...)
	if err != nil {
		t.Fatal(err)
	}
	store, err := eventstore.Open(ctx, filepath.Join(t.TempDir(), "lucy", "lucy.db"),
		eventstore.Options{Registry: reg, Projectors: []eventstore.Projector{Projector{}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, step := range []struct {
		c    Completed
		wins string
	}{
		{Completed{Run: "failed", Error: "unavailable"}, ""},
		{Completed{Run: "first"}, "first"},
		{Completed{Run: "ordinary", Blockers: 1}, "first"},
		{Completed{Run: "requested", Blockers: 1, Requested: true}, "requested"},
		{Completed{Run: "requested-failed", Error: "unavailable", Requested: true}, "requested"},
		{Completed{Run: "later"}, "requested"},
	} {
		step.c.Input = "same"
		if _, err := store.Append(ctx, Stream("acme"), eventstore.AnyVersion, "daemon", step.c); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			got, _, ok, err := reusable(ctx, store, "acme", "same")
			if err != nil || ok != (step.wins != "") || got.Run != step.wins {
				t.Fatalf("after %s: %+v, %t, %v", step.c.Run, got, ok, err)
			}
			if err := store.Rebuild(ctx, (Projector{}).Name()); err != nil {
				t.Fatal(err)
			}
		}
	}
}
