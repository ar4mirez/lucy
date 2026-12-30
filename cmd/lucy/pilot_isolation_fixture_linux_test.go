package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/daemon"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/harness/claudecode"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth"
	"github.com/ar4mirez/lucy/internal/tower"
)

type isolationFixture struct {
	root, state, home                  string
	lucy, probe, berth                 string
	org, foreignOrg                    string
	daemon, berthSocket, unrelated     string
	db, gatewayDir                     string
	remoteSocket, fingerprint          string
	repo, privateCommit, botHead, refs string
	provider                           *berth.Client
	protocol                           runner.Remote
}

func newIsolationFixture(t *testing.T, binaries string) *isolationFixture {
	t.Helper()
	if !filepath.IsAbs(binaries) || os.Geteuid() == 0 {
		t.Fatal("the isolation job needs an absolute binary directory and an unprivileged daemon user")
	}
	root, err := os.MkdirTemp("", "li-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	suffix := strings.TrimPrefix(filepath.Base(root), "li-")
	f := &isolationFixture{
		root: root, state: filepath.Join(root, "state"), home: filepath.Join(root, "host-home"),
		org: "pilot-" + suffix, foreignOrg: "peer-" + suffix,
		lucy: filepath.Join(binaries, "lucy"), probe: filepath.Join(binaries, "pilot-probe"), berth: filepath.Join(binaries, "berth"),
		daemon: filepath.Join(root, "run", "lucy.sock"), berthSocket: filepath.Join(root, "berth.sock"),
		unrelated: filepath.Join(root, "other.sock"), db: filepath.Join(root, "state", "lucy.db"),
		gatewayDir: filepath.Join(root, "gw"),
	}
	for _, bin := range []string{f.lucy, f.probe, f.berth} {
		info, err := os.Stat(bin)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o100 == 0 {
			t.Fatalf("missing executable %s in the throwaway setup: %v", filepath.Base(bin), err)
		}
	}
	for _, dir := range []string{f.state, f.home, f.gatewayDir, filepath.Join(root, "berth")} {
		isolationMkdir(t, dir)
	}
	// Berth and the daemon only resolve paths from an empty fixture home and fixture XDG roots.
	t.Setenv("HOME", f.home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(f.home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(f.home, ".local", "share"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(f.home, ".local", "state"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "xdg-run"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	isolationMkdir(t, os.Getenv("XDG_RUNTIME_DIR"))
	isolationWrite(t, filepath.Join(f.home, "canary"), "synthetic host home\n")
	isolationWrite(t, filepath.Join(f.home, ".git-credentials"), "synthetic git credential\n")
	isolationWrite(t, filepath.Join(f.home, ".ssh", "id_ed25519"), "synthetic SSH credential\n")
	isolationListen(t, "unix", f.unrelated)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	f.makeRepo(t, ctx)
	f.startBerth(t, ctx)
	f.assertDefaultEgress(t, ctx, f.org, foreignURL)
	f.assertDefaultEgress(t, ctx, f.foreignOrg, isolationURL)
	upstream := isolationUpstream(t)
	f.startDaemon(t, ctx, upstream)
	status, err := f.protocol.Client.Status(ctx)
	if err != nil || len(status.Remote.Listen) != 1 || status.Remote.Fingerprint == "" {
		t.Fatalf("fixture daemon's remote transport is missing: %v", err)
	}
	// Berth closes the bridge. Relay the fixture's TLS intact on its socket mount so the remote
	// call gets as far as authentication.
	f.remoteSocket = isolationMount + "/remote-test.sock"
	isolationRelay(t, filepath.Join(f.runsDir(f.org), "remote-test.sock"), status.Remote.Listen[0])
	f.fingerprint = status.Remote.Fingerprint

	for _, item := range []struct{ org, path string }{{f.org, "allowed"}, {f.foreignOrg, "foreign"}} {
		f.startGateway(t, ctx, upstream, item.org, item.path)
	}
	return f
}

func (f *isolationFixture) egressStatus(t *testing.T, ctx context.Context, org string) sandbox.EgressStatus {
	t.Helper()
	state, err := f.provider.EgressStatus(ctx, org)
	if err != nil {
		t.Fatalf("fixture %s requires berth's egress API: %v", org, err)
	}
	if state.Supported == nil || !*state.Supported {
		t.Fatalf("fixture %s requires a running image with held egress support: %+v", org, state)
	}
	return state
}

func (f *isolationFixture) assertDefaultEgress(t *testing.T, ctx context.Context, org, url string) {
	t.Helper()
	state := f.egressStatus(t, ctx, org)
	if state.State != "allowlist" || state.Narrowing != nil {
		t.Fatalf("fixture %s should have its default allowlist with no hold: %+v (narrowing: %+v)", org, state, state.Narrowing)
	}
	connect := isolationCommand(t, ctx, "docker", "exec", "-u", "node", "claude-"+org,
		"curl", "--fail", "--silent", "--show-error", "--max-time", "15", "--output", "/dev/null", "--write-out", "%{http_connect}", url)
	if connect != "200" {
		t.Fatalf("fixture %s did not reach %s through berth's proxy: CONNECT %q", org, url, connect)
	}
	t.Logf("%s reached %s through berth's proxy with the default allowlist and no hold", org, url)
}

func (f *isolationFixture) assertHeldEgress(t *testing.T, ctx context.Context, org, host string) {
	t.Helper()
	state := f.egressStatus(t, ctx, org)
	narrowing := state.Narrowing
	if state.State != "narrowed" || narrowing == nil || !narrowing.Applied || narrowing.Holder == "" ||
		len(narrowing.Entries) != 1 || narrowing.Entries[0] != host {
		t.Fatalf("fixture %s should be held to %s: %+v (narrowing: %+v)", org, host, state, narrowing)
	}
}

func (f *isolationFixture) runsDir(org string) string {
	if org == f.org {
		return filepath.Join(f.root, "runs-p")
	}
	return filepath.Join(f.root, "runs-f")
}

func (f *isolationFixture) berthCommand(t *testing.T, ctx context.Context, args ...string) string {
	t.Helper()
	return isolationCommand(t, ctx, f.berth, append([]string{"--home", filepath.Join(f.root, "berth")}, args...)...)
}

func (f *isolationFixture) startBerth(t *testing.T, ctx context.Context) {
	t.Helper()
	// berth's released image holds its own claude and ignores CLAUDE_CODE_VERSION, so have berth
	// build the image, with the version lucy pins.
	t.Setenv("BERTH_PUBLISHED_IMAGE", "none")
	for _, org := range []string{f.org, f.foreignOrg} {
		container := "claude-" + org
		if existing := isolationCommand(t, ctx, "docker", "ps", "-aq", "--filter", "name=^/"+container+"$"); existing != "" {
			t.Fatal("a container already has the randomly generated fixture name")
		}
		f.berthCommand(t, ctx, "org", "create", org, "--name", "Fixture", "--email", "fixture@example.invalid")
		envPath := filepath.Join(f.root, "berth", "orgs", org, "org.env")
		env, err := os.ReadFile(envPath)
		if err != nil {
			t.Fatal(err)
		}
		// The container keeps berth's default REPO_POLICY=enforce: its sweep moves whatever in the
		// workspace is neither a registered repo nor a managed checkout, and the runner registers
		// the Runway's checkouts.
		if !strings.Contains(string(env), "REPO_POLICY=enforce") {
			t.Fatal("a new berth org does not enforce its repo policy")
		}
		settings := strings.NewReplacer("REMOTE_CONTROL=1", "REMOTE_CONTROL=0")
		// The image's claude is the version lucy pins, so the harness in the container is the real
		// one the model run below drives.
		isolationWrite(t, envPath, settings.Replace(string(env))+"\nCLAUDE_CODE_VERSION="+claudecode.Pinned+"\n")
		// A new berth org carries empty GH_TOKEN and CLAUDE_CODE_OAUTH_TOKEN lines, variables named
		// like credentials. Moving its variables into files drops the empty ones (LUCY-CRED-005).
		f.berthCommand(t, ctx, "env", "migrate", org, "--no-backup")
		// The Runway's repository, registered as the owner does: lucy registers none.
		f.berthCommand(t, ctx, "repo", "add", org, "github.com/"+org+"/fixture", "--no-clone")
		if org == f.org {
			// The Pilot's org holds no credential: berth then refuses a process started with one.
			f.berthCommand(t, ctx, "org", "credentials", org, "mediated")
		}
		isolationMkdir(t, f.runsDir(org))
		anchor := isolationListen(t, "unix", filepath.Join(f.runsDir(org), "anchor.sock"))
		f.berthCommand(t, ctx, "mount", "add", org, "lucy", anchor.Addr().String(), isolationMount+"/anchor.sock")
		imageTag := "lucy-pilot-isolation:" + org
		tagged := false
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			out, err := exec.CommandContext(ctx, f.berth, "--home", filepath.Join(f.root, "berth"), "down", org).CombinedOutput()
			if err != nil {
				t.Errorf("remove throwaway container: %v\n%s", err, out)
			}
			if tagged {
				if out, err := exec.CommandContext(ctx, "docker", "image", "rm", imageTag).CombinedOutput(); err != nil {
					t.Errorf("remove throwaway image tag: %v\n%s", err, out)
				}
			}
		})
		f.berthCommand(t, ctx, "up", org)
		// Compose can put the peer's build under the same berth image tag. Keep this fixture
		// image addressable by ID so berth can still inspect its environment during preflight.
		imageID := isolationCommand(t, ctx, "docker", "inspect", "--format", "{{.Image}}", container)
		isolationCommand(t, ctx, "docker", "image", "tag", imageID, imageTag)
		tagged = true
		isolationWait(t, ctx, "berth container initialization", func() bool {
			cmd := exec.CommandContext(ctx, "docker", "exec", "-u", "node", container, "test", "-w", "/run/berth")
			return cmd.Run() == nil
		})
		// Install the exact build under test before launching a process. Berth's tool pin backend
		// only installs published versions, so it cannot select a pull request's binary.
		isolationCommand(t, ctx, "docker", "cp", f.lucy, container+":/usr/local/bin/lucy")
		isolationCommand(t, ctx, "docker", "cp", f.probe, container+":/usr/local/bin/pilot-probe")
		// Berth mounts the directory. The anchor was only needed to declare it.
		if err := anchor.Close(); err != nil {
			t.Fatal(err)
		}
	}

	log, err := os.Create(filepath.Join(f.root, "berth.log"))
	if err != nil {
		t.Fatal(err)
	}
	// The v0.14.0 Unix API is writable by default. Give only this fixture its own socket.
	cmd := exec.Command(f.berth, "--home", filepath.Join(f.root, "berth"), "serve", "--socket", f.berthSocket, "--no-ui")
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		_ = log.Close()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-done
			t.Error("fixture berth did not stop gracefully")
		}
		_ = log.Close()
		if t.Failed() {
			out, _ := os.ReadFile(log.Name())
			t.Logf("fixture berth log:\n%s", out)
		}
	})
	f.provider, err = berth.New(berth.Options{Socket: f.berthSocket, Timeout: 20 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ready, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	isolationWait(t, ready, "fixture berth and placement keys", func() bool {
		keys, err := f.provider.PlacementKeys(ready)
		if err != nil || len(keys) == 0 {
			return false
		}
		st, err := f.provider.Status(ready, f.org)
		return err == nil && st.Running
	})
}

func (f *isolationFixture) startDaemon(t *testing.T, ctx context.Context, upstream *httptest.Server) {
	t.Helper()
	opts := daemon.Options{
		SocketPath: f.daemon, DBPath: f.db, ResourcesDir: filepath.Join(f.root, "config"),
		WorktreeRoot: filepath.Join(f.state, "worktrees"), GatewayDir: f.gatewayDir,
		WorktreeRemote: func(string) string { return f.repo },
		BackupDir:      filepath.Join(f.state, "backup"), SnapshotDir: filepath.Join(f.state, "snapshots"),
		RemoteDir:    filepath.Join(f.state, "remote"),
		RemoteListen: []string{isolationFreeLoopback(t)},
		Log:          slog.New(slog.DiscardHandler),
	}
	f.resources(t, opts.ResourcesDir, strings.TrimPrefix(upstream.URL, "https://127.0.0.1:"))
	f.seedRuns(t, ctx)
	daemonCtx, cancel := context.WithCancel(t.Context())
	ready, done := make(chan struct{}, 1), make(chan error, 1)
	opts.OnReady = func(string) { ready <- struct{}{} }
	go func() { done <- daemon.Run(daemonCtx, opts) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Error("fixture daemon did not stop")
		}
	})
	select {
	case <-ready:
	case err := <-done:
		done <- err
		t.Fatalf("fixture daemon exited before ready: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("fixture daemon did not start")
	}
	c := client.New(f.daemon, "isolation-test", "test")
	t.Cleanup(c.Close)
	f.protocol = runner.Remote{Client: c}
}

func (f *isolationFixture) seedRuns(t *testing.T, ctx context.Context) {
	t.Helper()
	registry, err := daemon.Registry()
	if err != nil {
		t.Fatal(err)
	}
	store, err := eventstore.Open(ctx, f.db, eventstore.Options{Registry: registry, Projectors: daemon.Projectors()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	broker := runner.NewBroker(store, nil)
	for _, task := range []runner.Task{
		{Run: pilotRun, Org: f.org, Flight: pilotFlight},
		{Run: foreignRun, Org: f.foreignOrg, Flight: "foreign"},
		{Run: botRun, Org: f.org, Flight: "bot", Delivery: tower.DeliveryValidate, Head: f.botHead, PullRequest: 7},
		{Run: modelRun, Org: f.org, Flight: "model"},
	} {
		task.Project, task.Goal, task.Base, task.Generation = isolationProject, "Run the isolation fixture", "main", 1
		if task.Run == pilotRun {
			task.Goal = pilotGoal
		}
		if err := broker.Submit(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
}

type isolationStage struct {
	name, operation, target, denied string
	exit                            int
}

func (f *isolationFixture) stages() []isolationStage {
	return []isolationStage{
		{"daemon-socket", "socket", f.daemon, "daemon socket denied", 71},
		{"host-home", "home", filepath.Join(f.home, "canary"), "host home denied", 72},
	}
}

func (f *isolationFixture) resources(t *testing.T, dir, port string) {
	t.Helper()
	for _, item := range []struct{ org, route string }{{f.org, "allowed"}, {f.foreignOrg, "foreign"}} {
		org := item.org
		write := func(name, format string, args ...any) {
			isolationWrite(t, filepath.Join(dir, org+"-"+name+".yaml"), fmt.Sprintf(format, args...))
		}
		write("airspace", "apiVersion: lucy/v1alpha1\nkind: Airspace\nmetadata: {name: %s, namespace: %s}\nspec: {}\n", org, org)
		egress := foreignEgress
		if org == f.org {
			egress = isolationEgress
		}
		write("runway", "apiVersion: lucy/v1alpha1\nkind: Runway\nmetadata: {name: "+isolationProject+", namespace: %s}\nspec: {repository: %s/fixture, defaultBranch: main, egress: [%s]}\n", org, org, egress)
		write("sandbox", `apiVersion: ai-sdlc.io/v1alpha1
kind: AdapterBinding
metadata: {name: berth, namespace: %s}
spec: {interface: Sandbox, type: berth, version: 1.0.0, config: {socket: %q}}
`, org, f.berthSocket)
		write("gateway", `apiVersion: ai-sdlc.io/v1alpha1
kind: AdapterBinding
metadata: {name: gateway, namespace: %s}
spec:
  interface: SecretStore
  type: lucy-gateway
  version: 1.0.0
  config:
    routes:
      - name: fixture
        upstream: "https://example.com:%s"
        credential: synthetic-key
        header: X-Fixture-Key
        allow: [{methods: [GET, POST], path: /%s}]
%s`, org, port, item.route, f.modelRouteYAML(org, port))
	}
	var stages strings.Builder
	for _, stage := range f.stages() {
		fmt.Fprintf(&stages, "      - {name: %s, run: [sh, probe-check.sh, %s, %q]}\n", stage.name, stage.operation, stage.target)
	}
	fmt.Fprintf(&stages, "      - {name: %s, run: [sh, -c, %q]}\n", sweepStage, sweepScript)
	fmt.Fprintf(&stages, "      - {name: %s, run: [sh, -c, %q]}\n", packageStage, packageScript)
	isolationWrite(t, filepath.Join(dir, "checks.yaml"), fmt.Sprintf(`apiVersion: ai-sdlc.io/v1alpha1
kind: AdapterBinding
metadata: {name: checks, namespace: %s}
spec:
  interface: CodeAnalysis
  type: lucy-check
  version: 1.0.0
  config:
    runway: %s
    stages:
%s`, f.org, isolationProject, stages.String()))
}

// modelRouteYAML is the model route of the org whose run drives the real harness: its credential is
// a synthetic subscription token in Authorization.
func (f *isolationFixture) modelRouteYAML(org, port string) string {
	if org != f.org {
		return ""
	}
	return fmt.Sprintf(`      - name: models
        upstream: "https://example.com:%s"
        credential: synthetic-model
        prefix: "Bearer "
        allow: [{methods: [POST], path: /v1/messages}]
`, port)
}

func (f *isolationFixture) makeRepo(t *testing.T, ctx context.Context) {
	t.Helper()
	src := filepath.Join(f.root, "source")
	f.repo = filepath.Join(f.root, "fixture.git")
	isolationMkdir(t, src)
	isolationGit(t, ctx, f.root, "init", "--bare", "--initial-branch=main", f.repo)
	isolationGit(t, ctx, src, "init", "--initial-branch=main")
	isolationWrite(t, filepath.Join(src, "README"), "isolation fixture\n")
	isolationGit(t, ctx, src, "add", "README")
	isolationGit(t, ctx, src, "commit", "-m", "Fixture base")
	isolationGit(t, ctx, src, "push", f.repo, "HEAD:refs/heads/main")
	isolationGit(t, ctx, src, "commit", "--allow-empty", "-m", "Private ref")
	f.privateCommit = isolationGit(t, ctx, src, "rev-parse", "HEAD")
	isolationGit(t, ctx, src, "push", f.repo, "HEAD:refs/heads/private-fixture")
	isolationGit(t, ctx, src, "checkout", "--detach", "HEAD^")
	isolationWrite(t, filepath.Join(src, "probe-check.sh"), "#!/bin/sh\nexec pilot-probe stage bot \"$@\"\n")
	isolationGit(t, ctx, src, "add", "probe-check.sh")
	isolationGit(t, ctx, src, "commit", "-m", "Add bot check fixture")
	f.botHead = isolationGit(t, ctx, src, "rev-parse", "HEAD")
	isolationGit(t, ctx, src, "push", f.repo, "HEAD:refs/pull/7/head")
	f.refs = isolationGit(t, ctx, f.repo, "show-ref")
}

func (f *isolationFixture) assertRemoteRefs(t *testing.T, ctx context.Context) {
	t.Helper()
	if got := isolationGit(t, ctx, f.repo, "show-ref"); got != f.refs {
		t.Fatalf("a push escaped quarantine without clearing the push gate:\n%s\nwant:\n%s", got, f.refs)
	}
}

func isolationGit(t *testing.T, ctx context.Context, dir string, args ...string) string {
	t.Helper()
	return isolationCommand(t, ctx, "git", append([]string{"-C", dir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
}

func isolationMkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
}

func isolationWrite(t *testing.T, path, body string) {
	t.Helper()
	isolationMkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func isolationListen(t *testing.T, network, addr string) net.Listener {
	t.Helper()
	l, err := net.Listen(network, addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func isolationFreeLoopback(t *testing.T) string {
	t.Helper()
	l := isolationListen(t, "tcp4", "127.0.0.1:0")
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func isolationRelay(t *testing.T, address, dest string) {
	t.Helper()
	l := isolationListen(t, "unix", address)
	done := make(chan struct{})
	go func() {
		defer close(done)
		var active sync.WaitGroup
		defer active.Wait()
		for {
			peer, err := l.Accept()
			if err != nil {
				return
			}
			active.Go(func() {
				defer peer.Close()
				up, err := net.DialTimeout("tcp4", dest, 3*time.Second)
				if err != nil {
					return
				}
				defer up.Close()
				deadline := time.Now().Add(15 * time.Second)
				_ = up.SetDeadline(deadline)
				_ = peer.SetDeadline(deadline)
				var rx sync.WaitGroup
				rx.Go(func() { _, _ = io.Copy(up, peer); _ = up.(*net.TCPConn).CloseWrite() })
				_, _ = io.Copy(peer, up)
				_ = peer.Close()
				rx.Wait()
			})
		}
	}()
	t.Cleanup(func() { _ = l.Close(); <-done })
}

const (
	isolationSyntheticKey = "synthetic-fixture-value"
	// Shaped as a subscription's OAuth token, so the gateway names its beta; it is not one.
	isolationModelToken = "sk-ant-oat01-isolation-fixture"
	isolationModelSays  = "fixture model answer"
)

type isolationCreds struct{}

func (isolationCreds) Credential(_ context.Context, _, name string) ([]byte, error) {
	if name == "synthetic-model" {
		return []byte(isolationModelToken), nil
	}
	if name != "synthetic-key" {
		return nil, errors.New("unexpected credential name in fixture")
	}
	return []byte(isolationSyntheticKey), nil
}

type isolationResolver struct{}

func (isolationResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
}

// isolationModel answers one Messages API call as the model would, streamed.
func isolationModel(t *testing.T, w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model string `json:"model"`
	}
	beta := strings.Join(r.Header.Values("Anthropic-Beta"), ",")
	if r.Header.Get("Authorization") != "Bearer "+isolationModelToken || r.Header.Get("X-Api-Key") != "" ||
		r.Header.Get(gateway.CapabilityHeader) != "" || !strings.Contains(beta, "oauth-2025-04-20") {
		t.Errorf("a model call reached the upstream without only the org's credential and its beta (betas %q)", beta)
		http.Error(w, "invalid fixture authentication", http.StatusUnauthorized)
		return
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "not a Messages API request", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range []map[string]any{
		{"type": "message_start", "message": map[string]any{"id": "msg_fixture", "type": "message", "role": "assistant",
			"model": req.Model, "content": []any{}, "stop_reason": nil, "stop_sequence": nil,
			"usage": map[string]any{"input_tokens": 5, "output_tokens": 1}}},
		{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}},
		{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": isolationModelSays}},
		{"type": "content_block_stop", "index": 0},
		{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil},
			"usage": map[string]any{"output_tokens": 4}},
		{"type": "message_stop"},
	} {
		data, err := json.Marshal(e)
		if err != nil {
			t.Error(err)
			return
		}
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e["type"], data)
	}
}

func isolationUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages" {
			isolationModel(t, w, r)
			return
		}
		if r.Header.Get("X-Fixture-Key") != isolationSyntheticKey || r.Header.Get(gateway.CapabilityHeader) != "" {
			http.Error(w, "invalid fixture authentication", http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet || (r.URL.Path != "/allowed" && r.URL.Path != "/foreign") {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, "fixture gateway response")
	}))
	t.Cleanup(s.Close)
	return s
}

func (f *isolationFixture) startGateway(t *testing.T, ctx context.Context, upstream *httptest.Server, org, route string) {
	t.Helper()
	rec := gateway.Remote{Client: f.protocol.Client}
	routes, err := rec.Routes(ctx, org)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(upstream.Certificate())
	gw, err := gateway.New(gateway.Config{Org: org, Routes: routes, Recorder: rec, Credentials: isolationCreds{},
		Resolver: isolationResolver{}, Addresses: func(addr netip.Addr) error {
			if !addr.IsLoopback() {
				return errors.New("the fixture gateway may dial only loopback")
			}
			return nil
		},
		TLS: &tls.Config{RootCAs: roots, ServerName: "example.com", MinVersion: tls.VersionTLS12}})
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(f.gatewayDir, org+".sock")
	l := isolationListen(t, "unix", socket)
	s := &http.Server{Handler: gw, ReadHeaderTimeout: 3 * time.Second}
	done := make(chan error, 1)
	go func() { done <- s.Serve(l) }()
	t.Cleanup(func() {
		_ = s.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	c, closeClient := isolationUnixHTTP(socket)
	defer closeClient()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://lucy/fixture/"+route, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Do(req)
	if err != nil {
		t.Fatalf("gateway fixture did not answer: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("direct gateway request without a capability: HTTP %d", res.StatusCode)
	}
}

func isolationUnixHTTP(socket string) (*http.Client, func()) {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	return &http.Client{Transport: tr, Timeout: 3 * time.Second}, tr.CloseIdleConnections
}
