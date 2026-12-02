// Package gitsock serves a container Pilot's git over its run's Unix socket (D16). The Pilot's
// checkout is made in its org's container from this socket, never from the real repository. It
// fetches the run's base only, and its push lands in a quarantine, never in the real repository: a
// pushed commit becomes the run's branch only when lucy's push gate clears it, from the host.
//
// Each connection asks for one service on its first line, as git's ext:: transport names it:
// git-upload-pack serves the run's export repository, which holds the base commit and nothing
// else; git-receive-pack writes into the run's quarantine repository, and only to the run's own
// branch, never deleting. Every other service is refused. In the container, git reaches the socket
// through `lucy git-relay`, the ext:: transport's command.
package gitsock

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The services a connection may ask for.
const (
	UploadPack  = "git-upload-pack"
	ReceivePack = "git-receive-pack"
)

// requestTimeout bounds how long a connection may take to name its service.
const requestTimeout = 10 * time.Second

// Repos are a run's two repositories on the host.
type Repos struct {
	Export     string // bare: refs/heads/<Branch> at the base commit, and only its history
	Quarantine string // bare: receives the Pilot's pushes; its objects borrow Export's
	Branch     string // the run's branch: the one ref a push may write
}

var branchName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)

// Prepare makes a run's repositories under dir, a directory of its own: Export holds src's base
// commit as refs/heads/<branch> and nothing else; Quarantine is empty, borrows Export's objects, and
// accepts a push only to refs/heads/<branch>, checking every object it receives and refusing a
// delete.
func Prepare(ctx context.Context, dir, src, base, branch string) (Repos, error) {
	if !branchName.MatchString(branch) || strings.Contains(branch, "..") {
		return Repos{}, fmt.Errorf("gitsock: %q is not a branch name", branch)
	}
	if !fullCommit(base) {
		return Repos{}, fmt.Errorf("gitsock: the base %q is not a full commit id", base)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Repos{}, err
	}
	r := Repos{Export: filepath.Join(dir, "export.git"), Quarantine: filepath.Join(dir, "quarantine.git"), Branch: branch}
	for _, repo := range []string{r.Export, r.Quarantine} {
		if _, err := git(ctx, dir, "init", "--quiet", "--bare", repo); err != nil {
			return Repos{}, err
		}
	}
	// Only the base and its history: fetched by its id into the one ref, nothing else.
	if _, err := git(ctx, r.Export, "fetch", "--quiet", "--no-tags", "--", src, base+":refs/heads/"+branch); err != nil {
		return Repos{}, err
	}
	if _, err := git(ctx, r.Export, "symbolic-ref", "HEAD", "refs/heads/"+branch); err != nil {
		return Repos{}, err
	}
	for _, kv := range [][2]string{{"uploadpack.allowAnySHA1InWant", "false"}, {"uploadpack.allowReachableSHA1InWant", "false"},
		{"uploadpack.allowTipSHA1InWant", "false"}, {"uploadpack.allowFilter", "false"}} {
		if _, err := git(ctx, r.Export, "config", kv[0], kv[1]); err != nil {
			return Repos{}, err
		}
	}
	alt := filepath.Join(r.Quarantine, "objects", "info", "alternates")
	if err := os.WriteFile(alt, []byte(filepath.Join(r.Export, "objects")+"\n"), 0o600); err != nil {
		return Repos{}, err
	}
	hooks := filepath.Join(dir, "hooks")
	if err := os.MkdirAll(hooks, 0o700); err != nil {
		return Repos{}, err
	}
	// The pre-receive hook refuses every ref but the run's branch, and any delete. The script is
	// lucy's own, fixed but for the branch, which branchName allows only safe characters in.
	hook := "#!/bin/sh\nzero=0000000000000000000000000000000000000000\nwhile read old new ref; do\n" +
		"  [ \"$ref\" = 'refs/heads/" + branch + "' ] || { echo \"lucy: only refs/heads/" + branch + " may be pushed, not $ref\" >&2; exit 1; }\n" +
		"  case \"$new\" in *[!0]*) ;; *) echo 'lucy: nothing is deleted' >&2; exit 1;; esac\ndone\n"
	if err := os.WriteFile(filepath.Join(hooks, "pre-receive"), []byte(hook), 0o700); err != nil { // #nosec G306 -- a hook must be executable; it is lucy's own, in the run's directory
		return Repos{}, err
	}
	for _, kv := range [][2]string{{"core.hooksPath", hooks}, {"receive.fsckObjects", "true"}, {"receive.denyDeletes", "true"},
		{"receive.denyDeleteCurrent", "true"}} {
		if _, err := git(ctx, r.Quarantine, "config", kv[0], kv[1]); err != nil {
			return Repos{}, err
		}
	}
	return r, nil
}

// Pushed is the commit the Pilot last pushed to the run's branch in the quarantine, or "" when it
// pushed none.
func (r Repos) Pushed(ctx context.Context) (string, error) {
	out, err := git(ctx, r.Quarantine, "rev-parse", "--verify", "--quiet", "refs/heads/"+r.Branch+"^{commit}")
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 {
		return "", nil
	}
	return out, err
}

// Serve serves the run's git on l until ctx ends or l is closed: one service per connection.
func Serve(ctx context.Context, l net.Listener, r Repos) error {
	stop := context.AfterFunc(ctx, func() { _ = l.Close() })
	defer stop()
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go serveConn(ctx, c, r)
	}
}

func serveConn(ctx context.Context, c net.Conn, r Repos) {
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(requestTimeout))
	br := bufio.NewReader(io.LimitReader(c, 1<<20))
	line, err := br.ReadString('\n')
	_ = c.SetReadDeadline(time.Time{})
	if err != nil {
		return
	}
	var args []string
	switch strings.TrimSpace(line) {
	case UploadPack:
		args = []string{"upload-pack", "--strict", "--timeout=300", r.Export}
	case ReceivePack:
		args = []string{"receive-pack", r.Quarantine}
	default:
		_, _ = fmt.Fprintf(c, "lucy: only %s and %s are served\n", UploadPack, ReceivePack)
		return
	}
	cmd := exec.CommandContext(ctx, "git", args...) // #nosec G204 -- fixed git services on the run's own repositories
	cmd.Stdin, cmd.Stdout = br, c
	cmd.Env = append(gitEnv(), "GIT_PROTOCOL=")
	_ = cmd.Run()
}

// Relay is `lucy git-relay`: the ext:: transport's command in the container. It dials the run's
// git socket, asks for service, and relays stdin and stdout until both ends are done.
func Relay(socket, service string, stdin io.Reader, stdout io.Writer) error {
	if service != UploadPack && service != ReceivePack {
		return fmt.Errorf("gitsock: only %s and %s are served, not %q", UploadPack, ReceivePack, service)
	}
	c, err := net.DialTimeout("unix", socket, 10*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	if _, err := io.WriteString(c, service+"\n"); err != nil {
		return err
	}
	go func() {
		_, _ = io.Copy(c, stdin)
		if uc, ok := c.(*net.UnixConn); ok {
			_ = uc.CloseWrite()
		}
	}()
	_, err = io.Copy(stdout, c)
	return err
}

func fullCommit(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// gitEnv is the environment lucy runs git in: no user or system config, no prompt.
func gitEnv() []string {
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0"}
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...) // #nosec G204 -- fixed git subcommands on the run's own repositories
	cmd.Dir, cmd.Env = dir, gitEnv()
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(ee.Stderr)))
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
