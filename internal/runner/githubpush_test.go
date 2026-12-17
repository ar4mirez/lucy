package runner

import (
	"context"
	"crypto/rand"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/gitpush"
)

func servePushFixture(t *testing.T, executor *ProcessExecutor, p *fakePusher, bare string) {
	t.Helper()
	// A Unix socket's path is at most about 100 bytes, and lucy check gives its tests a long TMPDIR.
	parent := ""
	if len(os.TempDir()) > 40 {
		parent = "/tmp"
	}
	dir, err := os.MkdirTemp(parent, "pushgw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("XDG_RUNTIME_DIR", dir)
	ln, err := net.Listen("unix", filepath.Join(dir, "acme.sock"))
	if err != nil {
		t.Fatal(err)
	}
	executor.GatewayDir = dir
	p.push = &api.PushTransport{Repository: "fixture/repository", Route: "push", OldSHA: strings.Repeat("0", 40),
		Capability: "fixture-push-" + rand.Text()}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.EscapedPath() != "/push"+gitpush.Path(p.push.Repository) ||
			r.Header.Get(capabilityHeader) != p.push.Capability || r.Header.Get("Authorization") != "" {
			http.Error(w, "refused", http.StatusForbidden)
			return
		}
		cmd := exec.CommandContext(r.Context(), "git", "receive-pack", "--stateless-rpc", bare)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		cmd.Stdin = r.Body
		out, err := cmd.Output()
		if err != nil {
			t.Errorf("receive-pack: %v", err)
			http.Error(w, "receive-pack failed", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", gitpush.ResultType)
		_, _ = w.Write(out)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
}

func TestGitHubPushStreamsALargePackAndIgnoresCheckoutConfig(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	work := t.TempDir()
	bare := filepath.Join(t.TempDir(), "remote.git")
	gitIn(t, work, "init", "--quiet", "--object-format=sha1")
	gitIn(t, work, "init", "--quiet", "--bare", "--object-format=sha1", bare)
	gitIn(t, work, "commit", "--quiet", "--allow-empty", "-m", "old")
	ref := "refs/heads/lucy/run"
	old := gitIn(t, work, "rev-parse", "HEAD")
	gitIn(t, work, "push", "--quiet", bare, "HEAD:"+ref)
	b := make([]byte, 2<<20) // larger than Git's default HTTP POST buffer, even after compression
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "payload"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, work, "add", "payload")
	gitIn(t, work, "commit", "--quiet", "-m", "new")
	head := gitIn(t, work, "rev-parse", "HEAD")
	gitIn(t, work, "config", "push.gpgSign", "true")
	gitIn(t, work, "config", "gpg.program", "invalid-signing-program")
	gitIn(t, work, "config", "remote.origin.pushurl", "ext::invalid-push-program")
	gitIn(t, work, "config", "core.fsmonitor", "invalid-fsmonitor")
	p := &fakePusher{}
	executor := &ProcessExecutor{}
	servePushFixture(t, executor, p, bare)
	p.push.OldSHA = old
	pe := &processExecution{ctx: context.Background(), dir: t.TempDir(), work: work, pushGateway: filepath.Join(executor.GatewayDir, "acme.sock")}
	if err := pe.pushGitHub(PushDecision{Commit: head, Push: p.push}, ref); err != nil {
		t.Fatal(err)
	}
	if tip := gitIn(t, bare, "rev-parse", ref); tip != head {
		t.Fatalf("tip %s, want %s", tip, head)
	}
}
