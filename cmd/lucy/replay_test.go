package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/runner"
)

// lucy replay shows a run's recording from this machine only, with no daemon (LUCY-OPS-004).
func TestReplay(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(dir, "no-daemon"))
	rec := filepath.Join(dir, "lucy", "recorder")
	path := runner.RecordingPath(rec, "acme", "f1#1")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	var b bytes.Buffer
	for _, r := range []runner.Record{
		{Time: t0, Stream: "out", Line: "starting"},
		{Time: t0.Add(1500 * time.Millisecond), Stream: "err", Line: "a warning \x1b[31mred\x1b[0m"},
		{Time: t0.Add(2 * time.Second), Truncated: true},
	} {
		line, _ := json.Marshal(r)
		b.Write(append(line, '\n'))
	}
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string) {
		var out, errb bytes.Buffer
		code := runReplay(args, &out, &errb)
		return code, out.String() + errb.String()
	}
	code, out := run("acme/f1#1")
	for _, want := range []string{"+0s out starting", "+1.5s err ", "lines: 2", "truncated:"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	if code != 0 || strings.Contains(out, "\x1b") {
		t.Errorf("replay: %d, an escape reached the terminal: %q", code, out)
	}
	if code, out := run("acme/f1#1", "--json"); code != 0 || strings.Count(out, "\n") != 3 || !strings.Contains(out, `"truncated":true`) {
		t.Errorf("--json: %d %s", code, out)
	}
	if code, out := run("acme/f9#1"); code != 1 || !strings.Contains(out, "no recording") {
		t.Errorf("a missing recording: %d %s", code, out)
	}
	if code, out := run("--recorder-dir", rec, "acme/f1#1"); code != 0 || !strings.Contains(out, "+0s out starting") {
		t.Errorf("--recorder-dir: %d %s", code, out)
	}
	for _, args := range [][]string{{}, {"acme"}, {"acme/"}, {"/f1#1"}, {"acme/../x"}, {"../acme/f1#1"}, {"acme/f1#1", "extra"}} {
		if code, _ := run(args...); code != 2 {
			t.Errorf("%v: exit %d, want a usage error", args, code)
		}
	}
}
