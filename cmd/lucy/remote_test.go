package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/testenv"
)

// The oracle is pairing as decided (LUCY-VIEW-006): the owner offers a one-time code with lucy
// devices pair; the device pins the printed fingerprint and pairs with lucy remote add, keeping its
// credential in a 0600 file under its config directory and never printing it; lucy --remote then
// calls as that device, with its scopes only; lucy devices ls shows it with its pairing time and
// last use; revoking it ends its access at once.
func TestPairAndUseARemoteDaemon(t *testing.T) {
	testenv.Isolate(t)
	dir := shortTempDir(t)
	sock := filepath.Join(dir, "run", "lucy.sock")
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	_ = free.Close() // the daemon listens here next
	cfg := filepath.Join(dir, "config", "lucy", "config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte("[remote]\nlisten = \""+addr+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	signalContext = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	t.Cleanup(func() {
		cancel()
		signalContext = defaultSignalContext
	})
	var daemonErr bytes.Buffer
	go run([]string{"daemon", "--socket", sock, "--db", filepath.Join(dir, "data", "lucy.db")}, &bytes.Buffer{}, &daemonErr)
	deadline := time.Now().Add(10 * time.Second)
	for {
		if code, out, _ := lucy("status", "--socket", sock); code == 0 && strings.Contains(out, "remote: "+addr) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon not up with its remote transport in 10s: %s", daemonErr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	code, out, errOut := lucy("devices", "pair", "--socket", sock, "--name", "phone")
	if code != 0 {
		t.Fatalf("devices pair: %d %s", code, errOut)
	}
	pairCode := regexp.MustCompile(`(?m)^code: (\S+)$`).FindStringSubmatch(out)
	fp := regexp.MustCompile(`(?m)^fingerprint: (sha256:[0-9a-f]{64})$`).FindStringSubmatch(out)
	if pairCode == nil || fp == nil || !strings.Contains(out, "scopes: attach-view decide read\n") {
		t.Fatalf("devices pair printed:\n%s", out)
	}
	// The device: pins the fingerprint, pairs, keeps the credential 0600 and never prints it.
	code, out, errOut = lucy("remote", "add", "home", "https://"+addr, "--fingerprint", fp[1], "--code", pairCode[1])
	if code != 0 || !strings.Contains(out, "paired: home as device dev-") || strings.Contains(out+errOut, "lucy_dev_") {
		t.Fatalf("remote add: %d %q %q", code, out, errOut)
	}
	saved := filepath.Join(dir, "config", "lucy", "remotes", "home.json")
	if fi, err := os.Stat(saved); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the saved remote %v %v", fi, err)
	}
	if code, out, _ := lucy("remote", "ls"); code != 0 || !strings.Contains(out, "home,https://"+addr) || strings.Contains(out, "lucy_dev_") {
		t.Fatalf("remote ls: %q", out)
	}
	// As the device: it reads, and holds no admin.
	if code, out, errOut := lucy("--remote", "home", "questions"); code != 0 {
		t.Fatalf("--remote questions: %d %q %q", code, out, errOut)
	}
	code, out, errOut = lucy("--remote", "home", "status")
	if code != 0 || !strings.Contains(out, "daemon: running\n") || !strings.Contains(out, "remote: home (https://"+addr+")\n") ||
		!strings.Contains(out, "caller: https/device/") || !strings.Contains(out, "remote_fingerprint: "+fp[1]+"\n") ||
		strings.Contains(out, "socket: ") || strings.Contains(out, "you: ") {
		t.Fatalf("--remote status: %d %q %q", code, out, errOut)
	}
	if code, _, errOut := lucy("--remote", "home", "devices", "ls"); code == 0 || !strings.Contains(errOut, "forbidden") {
		t.Fatalf("a device listed devices: %d %q", code, errOut)
	}
	code, out, _ = lucy("devices", "ls", "--socket", sock)
	m := regexp.MustCompile(`(?m)^  (dev-[0-9a-f]{16}),phone,attach-view decide read,false,\S+,(\S+)$`).FindStringSubmatch(out)
	if code != 0 || m == nil || m[2] == "never" {
		t.Fatalf("devices ls:\n%s", out)
	}
	// Revoked, the device's next call is refused.
	if code, out, errOut := lucy("devices", "revoke", "--socket", sock, m[1]); code != 0 || !strings.Contains(out, "revoked: "+m[1]) {
		t.Fatalf("revoke: %q %q", out, errOut)
	}
	if code, _, _ := lucy("--remote", "home", "questions"); code == 0 {
		t.Fatal("a revoked device still called")
	}
	if code, _, _ := lucy("--remote", "home", "status"); code == 0 {
		t.Fatal("a revoked device still read status")
	}
	// A wrong fingerprint never sends a code.
	code, out, _ = lucy("devices", "pair", "--socket", sock, "--name", "laptop")
	pairCode = regexp.MustCompile(`(?m)^code: (\S+)$`).FindStringSubmatch(out)
	if code != 0 || pairCode == nil {
		t.Fatalf("a second offer: %s", out)
	}
	if code, _, errOut := lucy("remote", "add", "other", "https://"+addr, "--fingerprint", "sha256:"+strings.Repeat("2", 64), "--code", pairCode[1]); code == 0 || !strings.Contains(errOut, "pinned") {
		t.Fatalf("a mispinned pairing: %d %q", code, errOut)
	}
	if code, _, _ := lucy("remote", "add", "laptop", "https://"+addr, "--fingerprint", fp[1], "--code", pairCode[1]); code != 0 {
		t.Fatal("the code the mispinned attempt never sent did not pair")
	}
}

// lucy --remote refuses a command that acts on this machine rather than through the daemon's API,
// before it reads or writes anything: the user meant the remote daemon, not this one.
func TestRemoteRefusesLocalCommands(t *testing.T) {
	dir := shortTempDir(t)
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(dir, "run"))
	for _, tc := range []struct {
		args []string
		name string
	}{
		{[]string{"runner", "drain"}, "runner"},
		{[]string{"config", "validate"}, "config"},
		{[]string{"daemon"}, "daemon"},
		{[]string{"daemon", "stop"}, "daemon"},
		{[]string{"remote", "ls"}, "remote"},
		{[]string{"vault", "ls", "--org", "acme"}, "vault"},
		{[]string{"gateway", "--org", "acme"}, "gateway"},
		{[]string{"check", "acme/rw"}, "check"},
		{[]string{"replay", "acme/f1#1"}, "replay"},
		{[]string{"version"}, "version"},
		{[]string{"--version"}, "--version"},
		{[]string{"no-such-command"}, "no-such-command"},
		{nil, "help"},
	} {
		code, out, errOut := lucy(append([]string{"--remote", "x"}, tc.args...)...)
		if code != 2 || out != "" || !strings.Contains(errOut, "error: lucy "+tc.name+" runs on this machine") || !strings.Contains(errOut, "help: ") {
			t.Fatalf("lucy --remote x %v: %d %q %q", tc.args, code, out, errOut)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("a refused command touched %s: %v %v", dir, entries, err)
	}
	// A command that only calls the daemon's API reaches the dial, which looks for the named
	// remote, here one never added.
	if code, _, errOut := lucy("--remote", "x", "questions"); code == 0 || strings.Contains(errOut, "runs on this machine") || !strings.Contains(errOut, `no remote "x"`) {
		t.Fatalf("questions through --remote: %d %q", code, errOut)
	}
}
