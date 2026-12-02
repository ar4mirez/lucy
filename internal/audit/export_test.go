package audit

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"
)

// Export writes exactly the chain VerifyStore verifies, one canonical entry per line, and refuses a
// store whose chain does not verify, without writing past the break.
func TestExport(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state", "lucy.db")
	s := openStore(t, path)
	seed(t, s)
	want, err := VerifyStore(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	rep, through, err := Export(ctx, s, &out)
	if err != nil || rep != want || through != 3 {
		t.Fatalf("export: %+v through %d, %v; VerifyStore %+v", rep, through, err, want)
	}
	if lines := bytes.Count(out.Bytes(), []byte("\n")); lines != want.Entries {
		t.Fatalf("%d lines for %d entries", lines, want.Entries)
	}
	if got, err := VerifyJSONL(&out); err != nil || got != want {
		t.Fatalf("the exported chain verifies as %+v, %v", got, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	tamper(t, path, `UPDATE events SET payload = '{"text":"stopped"}' WHERE seq = 2`)
	s = openStore(t, path)
	out.Reset()
	if _, _, err := Export(ctx, s, &out); !errors.Is(err, ErrBroken) {
		t.Fatalf("a tampered store exported: %v", err)
	}
	if lines := bytes.Count(out.Bytes(), []byte("\n")); lines != 1 {
		t.Fatalf("%d lines written; want only the entry before the break", lines)
	}
}
