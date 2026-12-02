package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/harness/claudecode"
	"github.com/ar4mirez/lucy/internal/preflight"
)

// lucy preflight --repair shows its plan, changes nothing without a yes, and then repairs only what
// lucy owns: modes, a stale socket, the pinned tools in its space.
func TestPreflightRepair(t *testing.T) {
	dir := t.TempDir()
	run := shortTempDir(t)
	fake := filepath.Join(dir, "fakebin")
	if err := os.MkdirAll(fake, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fake, "mise"), []byte(strings.ReplaceAll(fakeMiseScript, "PINNED", claudecode.Pinned)), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fake+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
	t.Setenv("HOME", dir)
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_RUNTIME_DIR", run)
	data := filepath.Join(dir, "data", "lucy")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(data, 0o755); err != nil {
		t.Fatal(err)
	}
	rt := filepath.Join(run, "lucy")
	if err := os.MkdirAll(rt, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(rt, "lucy.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close() // a dead daemon's socket
	oldIn, oldTerm := stdin, stdinIsTerminal
	t.Cleanup(func() { stdin, stdinIsTerminal = oldIn, oldTerm })
	stdin, stdinIsTerminal = strings.NewReader(""), func() bool { return false }

	code, out := runCapture(t, "--repair")
	for _, want := range []string{"invariants/data-dir,chmod 0700 (was 0755)", "incidents/daemon,remove the stale socket", "inventory/claude-code,install claude-code",
		"nothing repaired", "lucy preflight --repair --yes"} {
		if !strings.Contains(out, want) {
			t.Errorf("plan: missing %q in %s", want, out)
		}
	}
	if code != 0 {
		t.Errorf("plan only exited %d", code)
	}
	if strings.Contains(out, "invariants/socket,") {
		t.Errorf("the stale socket's mode is listed although the socket is removed: %s", out)
	}
	if fi, _ := os.Stat(data); fi.Mode().Perm() != 0o755 {
		t.Fatal("the plan changed a mode")
	}
	if _, err := os.Lstat(sock); err != nil {
		t.Fatal("the plan removed the socket")
	}
	code, out = runCapture(t, "--repair", "--yes")
	if !strings.Contains(out, "repaired ") || !strings.Contains(out, "summary:") || (code != 0 && code != 1) {
		t.Fatalf("repair: %d %s", code, out)
	}
	if fi, _ := os.Stat(data); fi.Mode().Perm() != 0o700 {
		t.Errorf("data dir %04o after repair", fi.Mode().Perm())
	}
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Errorf("the stale socket is still there: %v", err)
	}
	space := preflight.SpaceIn(data)
	for _, bin := range []string{"claude"} { // no berth is pinned until a release carries berth#216
		if _, err := os.Readlink(filepath.Join(space.Bin, bin)); err != nil {
			t.Errorf("bin/%s: %v", bin, err)
		}
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "state", "lucy", "preflight.log"))
	if !strings.Contains(string(raw), `"check":"incidents/daemon"`) || !strings.Contains(string(raw), `"check":"invariants/data-dir"`) {
		t.Errorf("log: %s", raw)
	}
	// Again: nothing of lucy's left to repair.
	if _, out = runCapture(t, "--repair"); !strings.Contains(out, "repairs[0]") || !strings.Contains(out, "nothing lucy can repair") {
		t.Errorf("second run: %s", out)
	}
}

// With --socket, the socket's directory is the user's choice: its mode is left, not repaired.
func TestPreflightRepairLeavesANamedSocketsDirectory(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "fakebin")
	if err := os.MkdirAll(fake, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fake, "mise"), []byte(strings.ReplaceAll(fakeMiseScript, "PINNED", claudecode.Pinned)), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fake+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
	t.Setenv("HOME", dir)
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
	named := filepath.Join(shortTempDir(t), "proj")
	if err := os.MkdirAll(named, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(named, 0o755); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(named, "x.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close() // a dead daemon's socket, in a directory lucy may not change
	if err := os.Chmod(sock, 0o755); err != nil {
		t.Fatal(err)
	}
	oldIn, oldTerm := stdin, stdinIsTerminal
	t.Cleanup(func() { stdin, stdinIsTerminal = oldIn, oldTerm })
	stdin, stdinIsTerminal = strings.NewReader(""), func() bool { return false }

	_, out := runCapture(t, "--repair", "--yes", "--socket", sock)
	if strings.Contains(out, "invariants/socket,chmod") {
		t.Errorf("planned a chmod of the stale socket: %s", out)
	}
	if strings.Contains(out, "incidents/daemon,remove") || !strings.Contains(out, "fix incidents/daemon: make "+named+" a private directory first") {
		t.Errorf("planned a removal that the loose directory would refuse: %s", out)
	}
	if _, err := os.Lstat(sock); err != nil {
		t.Errorf("the socket in the named directory was removed: %v", err)
	}
	space := preflight.SpaceIn(filepath.Join(dir, "data", "lucy"))
	for _, bin := range []string{"claude"} { // no berth is pinned until a release carries berth#216
		if _, err := os.Readlink(filepath.Join(space.Bin, bin)); err != nil {
			t.Errorf("the tool repairs did not run: bin/%s: %v\n%s", bin, err, out)
		}
	}
	if strings.Contains(out, "invariants/runtime-dir,chmod") {
		t.Errorf("planned a chmod of the named socket's directory: %s", out)
	}
	if !strings.Contains(out, "invariants/runtime-dir,fail") || !strings.Contains(out, "fix invariants/runtime-dir: chmod 0700 "+named+"\n") {
		t.Errorf("the named socket's directory is not in the left list with a plain chmod: %s", out)
	}
	if fi, _ := os.Stat(named); fi.Mode().Perm() != 0o755 {
		t.Errorf("%s changed to %04o", named, fi.Mode().Perm())
	}
}

func runCapture(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out, errb strings.Builder
	code := runPreflight(args, &out, &errb)
	return code, out.String() + errb.String()
}
