package gitsock

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The test binary is also the ext:: transport's command: `<test binary> relay <socket> <service>`.
func TestMain(m *testing.M) {
	if len(os.Args) == 4 && os.Args[1] == "relay" {
		if err := Relay(os.Args[2], os.Args[3], os.Stdin, os.Stdout); err != nil {
			os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func run(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(gitEnv(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@localhost", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@localhost")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func must(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := run(t, dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return out
}

func commit(t *testing.T, dir, name, msg string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(msg+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	must(t, dir, "add", "-A")
	must(t, dir, "commit", "--quiet", "-m", msg)
	return must(t, dir, "rev-parse", "HEAD")
}

// A container Pilot's git over the run's socket (D16): it clones the run's base and nothing else,
// fetches no other commit, and its push lands in the quarantine on the run's branch only, never in
// the real repository; any other service, ref or a delete is refused.
func TestTheGitSocketServesTheBaseAndQuarantinesPushes(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	ctx := context.Background()
	base := t.TempDir()
	src := filepath.Join(base, "src")
	must(t, base, "init", "--quiet", "--initial-branch=main", src)
	baseCommit := commit(t, src, "a.txt", "the base")
	later := commit(t, src, "b.txt", "a later commit on main")
	must(t, src, "checkout", "--quiet", "-b", "other")
	secret := commit(t, src, "secret.txt", "another branch")
	must(t, src, "checkout", "--quiet", "main")

	r, err := Prepare(ctx, filepath.Join(base, "run"), src, baseCommit, "lucy/f1-1")
	if err != nil {
		t.Fatal(err)
	}
	sockDir, err := os.MkdirTemp("", "gs") // short: a Unix socket's path is limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) }) // a temp dir this test made
	sock := filepath.Join(sockDir, "run.git")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { _ = Serve(sctx, l, r) }()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	url := "ext::" + exe + " relay " + sock + " %S"
	ext := []string{"-c", "protocol.ext.allow=always"}

	work := filepath.Join(base, "work")
	must(t, base, append(ext, "clone", "--quiet", url, work)...)
	if got := must(t, work, "rev-parse", "HEAD"); got != baseCommit {
		t.Fatalf("the clone is at %s, want the base %s", got, baseCommit)
	}
	for _, c := range []string{later, secret} {
		if _, err := run(t, work, "cat-file", "-e", c+"^{commit}"); err == nil {
			t.Errorf("the clone holds %s, which is not the base's history", c)
		}
		if out, err := run(t, work, append(ext, "fetch", "--quiet", "origin", c)...); err == nil {
			t.Errorf("fetching %s was served: %s", c, out)
		}
	}
	if refs := must(t, work, append(ext, "ls-remote", "--refs", "origin")...); strings.Count(refs, "\n") != 0 || !strings.HasSuffix(refs, "refs/heads/lucy/f1-1") {
		t.Fatalf("the remote advertises %q, want the run's branch alone", refs)
	}

	work2 := commit(t, work, "c.txt", "the Pilot's work")
	must(t, work, append(ext, "push", "--quiet", "origin", "HEAD:refs/heads/lucy/f1-1")...)
	if got, err := r.Pushed(ctx); err != nil || got != work2 {
		t.Fatalf("the quarantine holds %q (%v), want the Pilot's commit %s", got, err, work2)
	}
	if _, err := run(t, src, "cat-file", "-e", work2+"^{commit}"); err == nil {
		t.Fatal("the Pilot's commit reached the real repository")
	}
	for name, args := range map[string][]string{
		"another branch": {"push", "origin", "HEAD:refs/heads/main"},
		"a tag":          {"push", "origin", "HEAD:refs/tags/v1"},
		"a delete":       {"push", "origin", ":refs/heads/lucy/f1-1"},
	} {
		if out, err := run(t, work, append(ext, args...)...); err == nil {
			t.Errorf("%s was accepted: %s", name, out)
		}
	}
	if got, _ := r.Pushed(ctx); got != work2 {
		t.Fatalf("the run's branch moved to %s after refused pushes", got)
	}
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("git-upload-archive\n")); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 200)
	n, _ := c.Read(b)
	if !strings.Contains(string(b[:n]), "only git-upload-pack and git-receive-pack are served") {
		t.Fatalf("another service: %q", b[:n])
	}
	if err := Relay(sock, "git-upload-archive", strings.NewReader(""), new(strings.Builder)); err == nil {
		t.Fatal("the relay asked for another service")
	}
}

func TestPrepareRefusesBadInput(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct{ base, branch string }{
		{"abc", "lucy/f1-1"},
		{strings.Repeat("a", 40), "../x"},
		{strings.Repeat("a", 40), "-x"},
		{strings.Repeat("a", 40), "a b"},
	} {
		if _, err := Prepare(ctx, t.TempDir(), t.TempDir(), c.base, c.branch); err == nil {
			t.Errorf("%+v was prepared", c)
		}
	}
}
