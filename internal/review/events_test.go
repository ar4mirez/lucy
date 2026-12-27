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
