package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"github.com/ar4mirez/lucy/internal/preflight"
)

// --socket names the daemon preflight checks: its lock and runtime directory are the ones beside
// that socket, not the default daemon's.
func TestPreflightSocketFlagChecksItsOwnLock(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the lock is read from /proc/locks on Linux only")
	}
	dir := t.TempDir()
	t.Setenv("PATH", filepath.Join(dir, "bin"))
	t.Setenv("HOME", dir)
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(dir, "run"))
	// The default runtime directory's lock is held by a live process: this test.
	def := filepath.Join(dir, "run", "lucy")
	if err := os.MkdirAll(def, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(def, "lucy.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(other, 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	runPreflight([]string{"--check", "--json", "--socket", filepath.Join(other, "lucy.sock")}, &out, &errb)
	var rs []preflight.Result
	if err := json.Unmarshal(out.Bytes(), &rs); err != nil {
		t.Fatalf("%v: %s %s", err, out.String(), errb.String())
	}
	m := map[string]preflight.Result{}
	for _, r := range rs {
		m[r.Area+"/"+r.ID] = r
	}
	if r := m["incidents/daemon-lock"]; r.Status == preflight.Fail || r.Status == "" {
		t.Errorf("another directory's lock failed the check: %+v", r)
	}
	if r := m["invariants/runtime-dir"]; r.Status != preflight.Fail {
		t.Errorf("the --socket directory (0755) was not the one checked: %+v", r)
	}
}
