package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The oracle is the flight recorder as decided (LUCY-OPS-004): every line a run's program writes,
// redacted before it is written, in a 0600 file of the run's own, at most RecorderMax bytes (then
// marked truncated), kept RecorderKeep; a recording that cannot be opened never stops the run.

const planted = "ghp_0123456789abcdefABCDEF0123" // the made-up token .gitleaks.toml already allows

func records(t *testing.T, path string) []Record {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []Record
	for sc := bufio.NewScanner(f); sc.Scan(); {
		var r Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("%q: %v", sc.Text(), err)
		}
		out = append(out, r)
	}
	return out
}

func TestTheFlightRecorderKeepsARunRedacted(t *testing.T) {
	pf := newProc(t)
	rec := filepath.Join(t.TempDir(), "recorder")
	pf.ex.RecorderDir = rec
	pf.ex.Command = []string{"/bin/sh", "-c", `echo "line one"; echo "token ` + planted + `"; echo "GITHUB_TOKEN=s3cr3tvalue"; echo "a warning" >&2`}
	x, err := pf.ex.Start(context.Background(), procLease("work"))
	if err != nil {
		t.Fatal(err)
	}
	if _, res := drain(t, x); res.Outcome != OutcomeDone {
		t.Fatalf("%+v", res)
	}
	path := RecordingPath(rec, "acme", "f1#2")
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", fi, err)
	}
	raw, _ := os.ReadFile(path)
	for _, secret := range []string{planted, "s3cr3tvalue"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("the recording holds %q", secret)
		}
	}
	got := map[string]string{}
	for _, r := range records(t, path) {
		got[r.Line] = r.Stream
	}
	if got["line one"] != "out" || got["a warning"] != "err" || len(got) != 4 {
		t.Fatalf("recorded %v", got)
	}
}

func TestAFullRecordingIsTruncated(t *testing.T) {
	old := recorderMax
	recorderMax = 200
	t.Cleanup(func() { recorderMax = old })
	dir := t.TempDir()
	r, err := newRecorder(dir, t.TempDir(), "acme", "f1#1", time.Now)
	if err != nil {
		t.Fatal(err)
	}
	w := r.writer("out")
	for range 20 {
		if _, err := w.Write([]byte("a line of output\n")); err != nil {
			t.Fatal(err)
		}
	}
	r.close()
	rs := records(t, RecordingPath(dir, "acme", "f1#1"))
	if len(rs) < 2 || !rs[len(rs)-1].Truncated || rs[0].Line != "a line of output" {
		t.Fatalf("%+v", rs)
	}
	for _, x := range rs[:len(rs)-1] {
		if x.Truncated {
			t.Fatalf("truncated twice: %+v", rs)
		}
	}
}

func TestOldRecordingsArePruned(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "acme"), 0o700); err != nil {
		t.Fatal(err)
	}
	old, recent, other := RecordingPath(dir, "acme", "f0#1"), RecordingPath(dir, "acme", "f2#1"), filepath.Join(dir, "acme", "notes.txt")
	for _, p := range []string{old, recent, other} {
		if err := os.WriteFile(p, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	for _, p := range []string{old, other} {
		if err := os.Chtimes(p, now.Add(-15*24*time.Hour), now.Add(-15*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	r, err := newRecorder(dir, t.TempDir(), "acme", "f3#1", func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	r.close()
	for p, want := range map[string]bool{old: false, recent: true, other: true} {
		if _, err := os.Stat(p); (err == nil) != want {
			t.Errorf("%s kept %v, want %v", p, err == nil, want)
		}
	}
	for _, bad := range [][2]string{{"..", "f1#1"}, {"acme", "../x"}, {"acme", ".hidden"}, {"a/b", "f1#1"}} {
		if _, err := newRecorder(dir, t.TempDir(), bad[0], bad[1], time.Now); err == nil {
			t.Errorf("%v was recorded", bad)
		}
	}
}

func TestARecorderThatCannotOpenStopsNoRun(t *testing.T) {
	pf := newProc(t)
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	pf.ex.RecorderDir = filepath.Join(blocked, "recorder") // under a file: cannot be made
	x, err := pf.ex.Start(context.Background(), procLease("work"))
	if err != nil {
		t.Fatal(err)
	}
	if _, res := drain(t, x); res.Outcome != OutcomeDone {
		t.Fatalf("%+v", res)
	}
}
