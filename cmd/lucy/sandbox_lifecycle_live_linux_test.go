package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/daemon"
	"github.com/ar4mirez/lucy/internal/preflight"
	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth"
)

// TestSandboxLifecycleLive drives lucy's daemon, through its API, to start, restart and stop a
// throwaway org's container on a real berth, and checks the idle stop's two rules against it
// (LUCY-SBX-001, LUCY-SBX-003). Nothing in it is the owner's: it makes its own berth home in a
// scratch directory, its own socket and a randomly named org, refuses an org whose container
// already exists, and removes the container when it ends. It needs Docker, so it is skipped
// unless LUCY_SANDBOX_LIFECYCLE_DIR names a directory holding the `berth` binary under test (CI's
// pilot-isolation job sets it; see docs/runbooks/sandbox-live.md). Never run it against a berth
// home, socket or org that is not made here.
func TestSandboxLifecycleLive(t *testing.T) {
	dir := os.Getenv("LUCY_SANDBOX_LIFECYCLE_DIR")
	if dir == "" {
		t.Skip("requires the throwaway berth setup of docs/runbooks/sandbox-live.md")
	}
	berthBin := filepath.Join(dir, "berth")
	if !filepath.IsAbs(dir) || os.Geteuid() == 0 {
		t.Fatal("the live lifecycle test needs an absolute binary directory and an unprivileged user")
	}
	if info, err := os.Stat(berthBin); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("missing executable berth in the throwaway setup: %v", err)
	}
	root, err := os.MkdirTemp("", "ls-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	org := "live-" + strings.TrimPrefix(filepath.Base(root), "ls-")
	home, berthHome, sock := filepath.Join(root, "host-home"), filepath.Join(root, "berth"), filepath.Join(root, "berth.sock")
	for _, d := range []string{home, berthHome, filepath.Join(root, "state"), filepath.Join(root, "run"), filepath.Join(root, "xdg-run")} {
		isolationMkdir(t, d)
	}
	// Berth and the daemon resolve every path from this empty home, never the user's.
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "xdg-run"))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	berthCmd := func(args ...string) string {
		t.Helper()
		return isolationCommand(t, ctx, berthBin, append([]string{"--home", berthHome}, args...)...)
	}

	container := "claude-" + org
	if existing := isolationCommand(t, ctx, "docker", "ps", "-aq", "--filter", "name=^/"+container+"$"); existing != "" {
		t.Fatal("a container already has the randomly generated name of the throwaway org")
	}
	berthCmd("org", "create", org, "--name", "Fixture", "--email", "fixture@example.invalid")
	t.Cleanup(func() { // whatever state the test ends in, the throwaway container goes
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if out, err := exec.CommandContext(ctx, berthBin, "--home", berthHome, "down", org).CombinedOutput(); err != nil {
			t.Logf("remove the throwaway container: %v\n%s", err, out)
		}
	})
	envPath := filepath.Join(berthHome, "orgs", org, "org.env")
	env, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	isolationWrite(t, envPath, strings.NewReplacer("REMOTE_CONTROL=1", "REMOTE_CONTROL=0", "REPO_POLICY=enforce", "REPO_POLICY=warn").Replace(string(env)))

	serve := exec.Command(berthBin, "--home", berthHome, "serve", "--socket", sock, "--no-ui")
	log, err := os.Create(filepath.Join(root, "berth.log"))
	if err != nil {
		t.Fatal(err)
	}
	serve.Stdout, serve.Stderr = log, log
	if err := serve.Start(); err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- serve.Wait() }()
	t.Cleanup(func() {
		_ = serve.Process.Signal(os.Interrupt)
		select {
		case <-served:
		case <-time.After(10 * time.Second):
			_ = serve.Process.Kill()
			<-served
		}
		_ = log.Close()
		if t.Failed() {
			out, _ := os.ReadFile(log.Name())
			t.Logf("throwaway berth log:\n%s", out)
		}
	})
	provider, err := berth.New(berth.Options{Socket: sock, Timeout: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	isolationWait(t, ctx, "the throwaway berth", func() bool { _, err := provider.Status(ctx, org); return err == nil })

	// lucy's daemon, with a Sandbox binding for the throwaway org alone. It looks for idle
	// containers every second and counts a container idle after ten with no work.
	resources := filepath.Join(root, "config")
	isolationWrite(t, filepath.Join(resources, "sandbox.yaml"), fmt.Sprintf(`apiVersion: ai-sdlc.io/v1alpha1
kind: AdapterBinding
metadata: {name: berth, namespace: %s}
spec: {interface: Sandbox, type: berth, version: 1.0.0, config: {socket: %q}}
`, org, sock))
	opts := daemon.Options{
		SocketPath: filepath.Join(root, "run", "lucy.sock"), DBPath: filepath.Join(root, "state", "lucy.db"),
		SnapshotDir: filepath.Join(root, "state", "snapshots"), BackupDir: filepath.Join(root, "state", "backup"),
		ResourcesDir: resources, GatewayDir: filepath.Join(root, "gw"), WorktreeRoot: filepath.Join(root, "state", "worktrees"),
		IdleEvery: time.Second, IdleAfter: 10 * time.Second, Log: slog.New(slog.DiscardHandler),
	}
	daemonCtx, stopDaemon := context.WithCancel(t.Context())
	ready, done := make(chan struct{}, 1), make(chan error, 1)
	opts.OnReady = func(string) { ready <- struct{}{} }
	go func() { done <- daemon.Run(daemonCtx, opts) }()
	t.Cleanup(func() {
		stopDaemon()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Error("the daemon did not stop")
		}
	})
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("the daemon exited before it was ready: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("the daemon did not start")
	}
	c := client.New(opts.SocketPath, "sandbox-live-test", "test")
	t.Cleanup(c.Close)

	// The runner opens berth from the same binding, with no socket named: it sees the container
	// the daemon starts (LUCY-SBX-002).
	runnerSide, err := openContainerProvider(resources, org, "")
	if err != nil {
		t.Fatal(err)
	}

	request := func(op string) api.RequestResult {
		t.Helper()
		res, err := c.SandboxRequest(ctx, api.RequestParams{Org: org, Op: op})
		if err != nil || !res.Acted || res.Outcome != "cleared" || res.Error != "" {
			t.Fatalf("%s: %+v, %v", op, res, err)
		}
		return res
	}
	state := func() (sandbox.Status, bool) {
		t.Helper()
		st, err := provider.Status(ctx, org)
		if err != nil {
			t.Fatal(err)
		}
		exists := isolationCommand(t, ctx, "docker", "ps", "-aq", "--filter", "name=^/"+container+"$") != ""
		return st, exists
	}
	if st, exists := state(); st.Running || exists {
		t.Fatalf("the throwaway org starts out running or with a container: %+v, %v", st, exists)
	}

	// up, restart and down, each through the guard and each seen in berth and in Docker.
	request("up")
	first, exists := state()
	if !first.Running || !exists || first.StartedAt == "" {
		t.Fatalf("after up: %+v, container %v", first, exists)
	}
	started, err := time.Parse(time.RFC3339, first.StartedAt)
	if err != nil {
		t.Fatalf("berth's start time %q: %v", first.StartedAt, err)
	}
	// What the container holds, as `lucy preflight --check` reads it: a real berth's answer is one
	// the client takes, and every berth org's credential mounts are findings.
	held, err := provider.Inspect(ctx, org)
	if err != nil || !held.Inspected || len(held.Environment) == 0 || len(held.Mounts) == 0 {
		t.Fatalf("inspect of the running container: %+v, %v", held, err)
	}
	var out, errb bytes.Buffer
	if code := runPreflight([]string{"--check", "--json", "--resources", resources}, &out, &errb); code != 1 {
		t.Fatalf("preflight --check exited %d: %s %s", code, out.String(), errb.String())
	}
	var checks []preflight.Result
	if err := json.Unmarshal(out.Bytes(), &checks); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range checks {
		if r.Area == "containers" && r.ID == org {
			t.Logf("containers/%s %s: %s", r.ID, r.Status, r.Detail)
			found = r.Status == preflight.Fail && strings.Contains(r.Detail, "mount /home/node/.claude (credentials)")
		}
	}
	if !found {
		t.Fatalf("preflight did not fail on the org's credential mounts: %s", out.String())
	}
	time.Sleep(1100 * time.Millisecond) // the restart's start time is a later second
	if st, err := runnerSide.Status(ctx, org); err != nil || !st.Running || st.StartedAt != first.StartedAt {
		t.Fatalf("the runner's provider, opened from the binding, sees %+v, %v; berth reports %+v", st, err, first)
	}
	request("restart")
	second, exists := state()
	if restarted, err := time.Parse(time.RFC3339, second.StartedAt); !second.Running || !exists || err != nil || !restarted.After(started) {
		t.Fatalf("after restart: %+v, container %v, first started %s", second, exists, first.StartedAt)
	}
	request("down")
	if st, exists := state(); st.Running || exists {
		t.Fatalf("after down: %+v, container %v", st, exists)
	}

	// The idle stop: a container lucy started, with no work for ten seconds, is stopped by the
	// daemon on its own, as the daemon's guarded down.
	request("up")
	isolationWait(t, ctx, "the idle container to be stopped", func() bool { st, _ := state(); return !st.Running })

	// A restart outside lucy: berth's own API restarts the container lucy started, which lucy did
	// not record, so it is no longer one lucy may stop. It is still running well after the idle time.
	// Berth reports the start to the second, so the restart waits out the second lucy's up ended in.
	request("up")
	time.Sleep(2 * time.Second)
	if err := provider.Do(ctx, org, sandbox.OpRestart); err != nil {
		t.Fatal(err)
	}
	time.Sleep(25 * time.Second)
	if st, exists := state(); !st.Running || !exists {
		t.Fatalf("a container restarted outside lucy was stopped: %+v, container %v", st, exists)
	}
}
