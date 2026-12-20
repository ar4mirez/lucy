// Package gitsock serves a container Pilot's git over its run's Unix socket (D16). The Pilot's
// checkout is made in its org's container from this socket, never from the real repository. It
// fetches the run's base only, and its push lands in a quarantine, never in the real repository: a
// pushed commit becomes the run's branch only when lucy's push gate clears it, from the host.
//
// Each connection asks for one service on its first line, as git's ext:: transport names it:
// git-upload-pack serves the run's export repository, which holds the base commit and nothing
// else; git-receive-pack writes into the run's quarantine repository, and only to the run's own
// branch, never deleting. Every other service is refused. In the container, git reaches the socket
// through `lucy git-relay`, the ext:: transport's command. A socket whose Repos has no quarantine
// (PrepareExport, for a contained run's check) serves fetch only and refuses every push.
package gitsock

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The services a connection may ask for.
const (
	UploadPack  = "git-upload-pack"
	ReceivePack = "git-receive-pack"
)

// requestTimeout bounds how long a connection may take to name its service.
const requestTimeout = 10 * time.Second

// Repos are a run's repositories on the host: two from Prepare, the export alone from PrepareExport.
type Repos struct {
	Export     string // bare: refs/heads/<Branch> at the base commit, and only its history
	Quarantine string // bare: receives the Pilot's pushes; its objects borrow Export's; "" serves fetch only
	Branch     string // the run's branch: the one ref a push may write
}

var branchName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)

// Prepare makes a run's repositories under dir, a directory of its own: Export holds src's base
// commit as refs/heads/<branch> and nothing else; Quarantine is empty, borrows Export's objects, and
// accepts a push only to refs/heads/<branch>, checking every object it receives and refusing a
// delete.
// Every push stays the pack it was received as, never unpacked into loose objects, so its size on
// disk is the pack's, which receive.maxInputSize bounds, plus the bases --fix-thin appends from
// Export, which Export's size bounds. No gc runs there, so no git outlives the push it served.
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
	r, err := PrepareExport(ctx, dir, src, base, branch)
	if err != nil {
		return Repos{}, err
	}
	r.Quarantine = filepath.Join(dir, "quarantine.git")
	if _, err := git(ctx, dir, "init", "--quiet", "--bare", r.Quarantine); err != nil {
		return Repos{}, err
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
		{"receive.denyDeleteCurrent", "true"}, {"receive.unpackLimit", "1"}, {"transfer.unpackLimit", "1"},
		{"gc.auto", "0"}, {"receive.autogc", "false"}} {
		if _, err := git(ctx, r.Quarantine, "config", kv[0], kv[1]); err != nil {
			return Repos{}, err
		}
	}
	return r, nil
}

// PrepareExport makes only the export repository under dir, a directory of its own: commit as
// refs/heads/<branch> and nothing else, with HEAD on it. Its Repos has no Quarantine, so a socket
// serving it serves fetch only: a push is refused.
func PrepareExport(ctx context.Context, dir, src, commit, branch string) (Repos, error) {
	if !branchName.MatchString(branch) || strings.Contains(branch, "..") {
		return Repos{}, fmt.Errorf("gitsock: %q is not a branch name", branch)
	}
	if !fullCommit(commit) {
		return Repos{}, fmt.Errorf("gitsock: %q is not a full commit id", commit)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Repos{}, err
	}
	r := Repos{Export: filepath.Join(dir, "export.git"), Branch: branch}
	if _, err := git(ctx, dir, "init", "--quiet", "--bare", r.Export); err != nil {
		return Repos{}, err
	}
	// Only the commit and its history: fetched by its id into the one ref, nothing else.
	if _, err := git(ctx, r.Export, "fetch", "--quiet", "--no-tags", "--", src, commit+":refs/heads/"+branch); err != nil {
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
	return r, nil
}

// ExportAlso adds commit, with its history, to the export as refs/heads/<branch>, so a checkout
// cloned from it holds that commit too.
func (r Repos) ExportAlso(ctx context.Context, src, commit, branch string) error {
	if !branchName.MatchString(branch) || strings.Contains(branch, "..") || branch == r.Branch {
		return fmt.Errorf("gitsock: %q is not another branch name", branch)
	}
	if !fullCommit(commit) {
		return fmt.Errorf("gitsock: %q is not a full commit id", commit)
	}
	_, err := git(ctx, r.Export, "fetch", "--quiet", "--no-tags", "--", src, commit+":refs/heads/"+branch)
	return err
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

// The bounds on what a run's Pilot can make the host store or run through its socket.
const (
	MaxPush       = 256 << 20        // bytes in one push's pack: a larger push is refused
	MaxQuarantine = 1 << 30          // bytes in the quarantine's own objects, across pushes
	MaxConns      = 4                // connections served at once: another is refused
	MaxService    = 10 * time.Minute // one served git process: it is killed after that
	MaxGitMemory  = 2 << 30          // bytes of address space for one served git (RLIMIT_AS)
)

// The bounds on the files a push brings since the run's base, which CheckSizes holds it to.
const (
	MaxBlob = 100 << 20 // bytes in any one file
	MaxTree = 1 << 30   // bytes in all its files
)

// LimitCommand is lucy's hidden subcommand that runs a served git under its memory bound:
// `lucy git-limit <bytes> -- git <args...>`.
const LimitCommand = "git-limit"

// boundedGitConfig keeps a bounded git's own reservations well under its bound: few threads, each
// with its own malloc arena, and small pack windows.
var boundedGitConfig = []string{"-c", "pack.threads=2", "-c", "core.packedGitWindowSize=64m", "-c", "core.packedGitLimit=512m"}

// waitDelay bounds how long a served git's I/O may outlast it.
const waitDelay = 5 * time.Second

// Options are Serve's: OnRefuse, when set, is called with every refusal, the service named ("" when
// none was read yet) and why. Lucy is the lucy executable that runs each served git under its
// memory bound (LimitCommand); "" is this process's own.
type Options struct {
	OnRefuse func(service, why string)
	Lucy     string
	lim      limits // zero fields are the Max constants and this host; tests set others
}

type limits struct {
	push, quarantine, memory int64
	conns                    int
	service                  time.Duration
	goos                     string
}

type server struct {
	r     Repos
	o     Options
	lim   limits
	slots chan struct{}
	push  sync.Mutex // one receive-pack at a time, so each sees the quarantine's room left
}

// Serve serves the run's git on l until ctx ends or l is closed: one service per connection, at
// most MaxConns at once. It returns once every connection it took has ended.
func Serve(ctx context.Context, l net.Listener, r Repos, o Options) error {
	lim := o.lim
	if lim.push == 0 {
		lim.push = MaxPush
	}
	if lim.quarantine == 0 {
		lim.quarantine = MaxQuarantine
	}
	if lim.conns == 0 {
		lim.conns = MaxConns
	}
	if lim.service == 0 {
		lim.service = MaxService
	}
	if lim.memory == 0 {
		lim.memory = MaxGitMemory
	}
	if lim.goos == "" {
		lim.goos = runtime.GOOS
	}
	if o.Lucy == "" {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		o.Lucy = exe
	}
	s := &server{r: r, o: o, lim: lim, slots: make(chan struct{}, lim.conns)}
	var wg sync.WaitGroup
	defer wg.Wait()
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
		select {
		case s.slots <- struct{}{}:
			wg.Go(func() {
				defer func() { <-s.slots }()
				s.serveConn(ctx, c)
			})
		default:
			wg.Go(func() {
				defer c.Close()
				s.refuse(c, "", fmt.Sprintf("at most %d connections are served at once", lim.conns))
			})
		}
	}
}

// refuse tells the connection why it is refused, and records it.
func (s *server) refuse(c net.Conn, service, why string) {
	_ = c.SetWriteDeadline(time.Now().Add(requestTimeout))
	_, _ = fmt.Fprintf(c, "lucy: %s\n", why)
	s.refused(service, why)
}

func (s *server) refused(service, why string) {
	if s.o.OnRefuse != nil {
		s.o.OnRefuse(service, why)
	}
}

func (s *server) serveConn(ctx context.Context, c net.Conn) {
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	_ = c.SetReadDeadline(time.Now().Add(requestTimeout))
	br := bufio.NewReader(c)
	line, err := br.ReadSlice('\n') // at most the reader's buffer
	_ = c.SetReadDeadline(time.Time{})
	if err != nil {
		return
	}
	service := strings.TrimSpace(string(line))
	var args []string
	switch service {
	case UploadPack:
		args = []string{"upload-pack", "--strict", "--timeout=300", s.r.Export}
	case ReceivePack:
		if s.r.Quarantine == "" {
			s.refuse(c, service, "this socket serves fetch only")
			return
		}
		if !memoryBounded(s.lim.goos) {
			s.refuse(c, service, "the memory bound cannot be enforced on this host")
			return
		}
		s.push.Lock()
		defer s.push.Unlock()
		used, err := dirSize(filepath.Join(s.r.Quarantine, "objects"))
		if err != nil {
			s.refuse(c, service, "the quarantine cannot be measured")
			return
		}
		if used >= s.lim.quarantine {
			s.refuse(c, service, fmt.Sprintf("the quarantine is full: %d of %d bytes", used, s.lim.quarantine))
			return
		}
		args = []string{"-c", "receive.maxInputSize=" + strconv.FormatInt(min(s.lim.push, s.lim.quarantine-used), 10),
			"receive-pack", s.r.Quarantine}
	default:
		s.refuse(c, service, fmt.Sprintf("only %s and %s are served", UploadPack, ReceivePack))
		return
	}
	rest, _ := br.Peek(br.Buffered())
	sctx, cancel := context.WithTimeout(ctx, s.lim.service)
	defer cancel()
	stopService := context.AfterFunc(sctx, func() { _ = c.Close() })
	defer stopService()
	name := "git"
	if memoryBounded(s.lim.goos) {
		name, args = s.o.Lucy, append(append([]string{LimitCommand, strconv.FormatInt(s.lim.memory, 10), "--", "git"}, boundedGitConfig...), args...)
	}
	cmd := exec.CommandContext(sctx, name, args...) // #nosec G204 -- fixed git services on the run's own repositories, through lucy's own memory-bound helper
	cmd.Stdout = c
	cmd.Env = append(gitEnv(), "GIT_PROTOCOL=")
	cmd.WaitDelay = waitDelay
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return
	}
	if err := cmd.Start(); err != nil {
		return
	}
	go func() { // not Wait's: it ends when git's stdin or the connection closes
		_, _ = io.Copy(stdin, io.MultiReader(bytes.NewReader(rest), c))
		_ = stdin.Close()
	}()
	_ = cmd.Wait()
	if ctx.Err() == nil && errors.Is(sctx.Err(), context.DeadlineExceeded) {
		s.refused(service, fmt.Sprintf("ended after %s", s.lim.service))
	}
}

// memoryBounded reports whether a served git's address space can be bounded on goos: macOS does
// not enforce RLIMIT_AS.
func memoryBounded(goos string) bool {
	return goos != "darwin"
}

// limitArgs parses LimitCommand's arguments: the bytes, then -- and git's command line.
func limitArgs(args []string) (uint64, []string, error) {
	if len(args) < 3 || args[1] != "--" || args[2] != "git" {
		return 0, nil, fmt.Errorf("gitsock: %s takes <bytes> -- git <args...>", LimitCommand)
	}
	n, err := strconv.ParseUint(args[0], 10, 64)
	if err != nil || n == 0 {
		return 0, nil, fmt.Errorf("gitsock: %q is not a number of bytes", args[0])
	}
	return n, args[3:], nil
}

// CheckSizes refuses commit, in repo, when any file it brings that base does not have, in any of
// its commits since base, is over maxBlob bytes, or all of them together are over maxTotal (MaxBlob
// and MaxTree), naming what is too big. It reads only the sizes git records, never a blob's
// contents.
func CheckSizes(ctx context.Context, repo, base, commit string, maxBlob, maxTotal int64) error {
	if !fullCommit(base) || !fullCommit(commit) {
		return fmt.Errorf("gitsock: %q and %q are not both full commit ids", base, commit)
	}
	objects, err := git(ctx, repo, "rev-list", "--objects", commit, "^"+base)
	if err != nil || objects == "" {
		return err
	}
	out, err := gitIn(ctx, repo, strings.NewReader(objects+"\n"), "cat-file", "--batch-check=%(objecttype) %(objectsize) %(rest)")
	if err != nil {
		return err
	}
	var total int64
	for _, line := range strings.Split(out, "\n") {
		kind, rest, _ := strings.Cut(line, " ")
		size, path, _ := strings.Cut(rest, " ")
		if kind != "blob" {
			continue
		}
		n, err := strconv.ParseInt(size, 10, 64)
		if err != nil {
			return fmt.Errorf("gitsock: the size of %q: %w", path, err)
		}
		if n > maxBlob {
			return fmt.Errorf("gitsock: %s is %d bytes, over the %d a file may hold", path, n, maxBlob)
		}
		if total += n; total > maxTotal {
			return fmt.Errorf("gitsock: the files pushed since the base are over the %d bytes they may hold together", maxTotal)
		}
	}
	return nil
}

// dirSize is the bytes in dir's regular files; a file gone while it is walked counts for nothing.
func dirSize(dir string) (int64, error) {
	var n int64
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		n += info.Size()
		return nil
	})
	return n, err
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
	return gitIn(ctx, dir, nil, args...)
}

// gitIn is git with stdin as its input.
func gitIn(ctx context.Context, dir string, stdin io.Reader, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...) // #nosec G204 -- fixed git subcommands on the run's own repositories
	cmd.Dir, cmd.Env, cmd.Stdin = dir, gitEnv(), stdin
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
