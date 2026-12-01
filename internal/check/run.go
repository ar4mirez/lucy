package check

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// Outcomes of a stage.
const (
	Pass    = "pass"
	Fail    = "fail"    // it exited non-zero
	Timeout = "timeout" // it ran past its timeout and was killed
	Error   = "error"   // it could not be started
)

// Result is one stage's result on one tree.
type Result struct {
	Stage       string        `json:"stage"`
	Enforcement string        `json:"enforcement"`
	Tree        string        `json:"tree"`   // the work tree's hash
	Config      string        `json:"config"` // the stage's config hash
	Key         string        `json:"key"`    // the cache key: tree and config
	Outcome     string        `json:"outcome"`
	Exit        int           `json:"exit"`           // the exit status; -1 when it did not exit on its own
	Tail        string        `json:"tail,omitempty"` // a failure's last output lines, capped
	Duration    time.Duration `json:"duration_ns"`
	Cached      bool          `json:"-"` // reused from an earlier run of the same stage on the same tree
}

// Failed reports whether the result fails the check: a hard stage that did not pass.
func (r Result) Failed() bool { return r.Enforcement == Hard && r.Outcome != Pass }

// Output caps: a failure shows at most TailLines lines and TailBytes bytes of its output's end.
const (
	TailLines = 40
	TailBytes = 4096
	keepBytes = 64 << 10 // what is kept of a stage's output while it runs
)

// Cache reuses and keeps results by key. Only a pass or a fail is kept: a timeout or an error may
// not happen again on the same tree.
type Cache interface {
	Lookup(ctx context.Context, keys []string) (map[string]Result, error)
	Record(ctx context.Context, results []Result) error
}

// Runner runs a Runway's checks in a work tree.
type Runner struct {
	Cache Cache // nil: nothing is reused or kept
	// Env is the environment each stage gets; Scrubbed(os.Environ()) when nil.
	Env []string
}

// Run hashes the work tree at dir, then runs each stage in order, reusing a result kept for the
// same tree and stage config. It returns every stage's result; the check passes when no hard stage
// failed. Every stage runs, so one run shows every failure.
func (r *Runner) Run(ctx context.Context, dir string, c Config) ([]Result, error) {
	tree, err := TreeHash(ctx, dir)
	if err != nil {
		return nil, err
	}
	keys := make([]string, len(c.Stages))
	for i, s := range c.Stages {
		keys[i] = s.Key(tree)
	}
	cached := map[string]Result{}
	if r.Cache != nil {
		if cached, err = r.Cache.Lookup(ctx, keys); err != nil {
			return nil, err
		}
	}
	env := r.Env
	if env == nil {
		env = Scrubbed(os.Environ())
	}
	out := make([]Result, 0, len(c.Stages))
	var fresh []Result
	for i, s := range c.Stages {
		if res, ok := cached[keys[i]]; ok && (res.Outcome == Pass || res.Outcome == Fail) {
			res.Cached = true
			out = append(out, res)
			continue
		}
		res := runStage(ctx, dir, env, s)
		res.Tree, res.Config, res.Key = tree, s.ConfigHash(), keys[i]
		out = append(out, res)
		if res.Outcome == Pass || res.Outcome == Fail {
			fresh = append(fresh, res)
		}
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
	}
	if r.Cache != nil && len(fresh) > 0 {
		if err := r.Cache.Record(ctx, fresh); err != nil {
			return out, err
		}
	}
	return out, nil
}

// Passed reports whether no hard stage failed.
func Passed(rs []Result) bool {
	for _, r := range rs {
		if r.Failed() {
			return false
		}
	}
	return true
}

func runStage(ctx context.Context, dir string, env []string, s Stage) Result {
	res := Result{Stage: s.Name, Enforcement: s.Enforcement, Exit: -1}
	sctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	buf := &tailBuffer{max: keepBytes}
	cmd := exec.CommandContext(sctx, s.Run[0], s.Run[1:]...) // #nosec G204 -- the owner's configured check, an argv array, never a shell string
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, buf, buf
	ownProcessGroup(cmd)
	cmd.Cancel = func() error { return killProcessGroup(cmd) }
	cmd.WaitDelay = 5 * time.Second
	start := time.Now()
	err := cmd.Run()
	res.Duration = time.Since(start)
	var exit *exec.ExitError
	switch {
	case err == nil:
		res.Outcome, res.Exit = Pass, 0
		return res
	case sctx.Err() != nil && ctx.Err() == nil:
		res.Outcome = Timeout
		fmt.Fprintf(buf, "\nlucy check: %s ran past its timeout of %s and was stopped\n", s.Name, s.Timeout)
	case errors.As(err, &exit):
		res.Outcome, res.Exit = Fail, exit.ExitCode()
	default:
		res.Outcome = Error
		fmt.Fprintf(buf, "\nlucy check: %s could not be run: %v\n", s.Name, err)
	}
	res.Tail = Tail(buf.Bytes())
	return res
}

// Tail is the end of a stage's output as a failure shows it: valid UTF-8, at most TailLines lines
// and TailBytes bytes, starting on a line.
func Tail(b []byte) string {
	t := strings.ToValidUTF8(strings.TrimRight(string(b), "\n"), "\uFFFD")
	if len(t) > TailBytes {
		t = t[len(t)-TailBytes:]
		for len(t) > 0 && !utf8.RuneStart(t[0]) {
			t = t[1:]
		}
		if i := strings.IndexByte(t, '\n'); i >= 0 {
			t = t[i+1:]
		}
	}
	lines := strings.Split(t, "\n")
	if len(lines) > TailLines {
		lines = lines[len(lines)-TailLines:]
	}
	return strings.Join(lines, "\n")
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	max int
	b   []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = append(t.b[:0], t.b[len(t.b)-t.max:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) Bytes() []byte { return t.b }

// keptEnv are the only variables a stage gets from its caller's environment: where programs are
// and the locale. Nothing that can carry a credential or reach lucy is kept: no tokens, no
// gateway socket, no SSH agent, no cloud or forge configuration.
var keptEnv = []string{"PATH", "HOME", "USER", "LOGNAME", "LANG", "LC_ALL", "LC_CTYPE", "TERM", "TZ", "TMPDIR"}

// Scrubbed keeps from env only the variables in keptEnv.
func Scrubbed(env []string) []string {
	var out []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		for _, keep := range keptEnv {
			if k == keep {
				out = append(out, kv)
			}
		}
	}
	return out
}

// TreeHash is the git tree hash of the work tree at dir as it stands, tracked and untracked files
// alike, ignored ones left out (a tracked file is kept even when an ignore pattern matches it). It
// is computed through a throwaway index, seeded from the work tree's own index (or from HEAD when it
// has none), so that index is left as it is. The copy keeps the index's mtime, so git rehashes a
// file changed in the same tick the index was written, and loses the assume-unchanged and
// skip-worktree flags of the files the work tree has, so those are hashed as they stand.
func TreeHash(ctx context.Context, dir string) (string, error) {
	f, err := os.CreateTemp("", "lucy-check-index-")
	if err != nil {
		return "", err
	}
	index := f.Name()
	_ = f.Close()
	_ = os.Remove(index) // git wants to create the index itself
	defer func() { _ = os.Remove(index) }()
	run := func(env []string, stdin string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...) // #nosec G204 -- fixed git subcommands
		cmd.Env = append(Scrubbed(os.Environ()), env...)
		cmd.Stdin = strings.NewReader(stdin)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("check: git %s in %s: %v: %s", args[0], dir, err, strings.TrimSpace(stderr.String()))
		}
		return strings.TrimSpace(string(out)), nil
	}
	withIndex := func(stdin string, args ...string) (string, error) {
		return run([]string{"GIT_INDEX_FILE=" + index, "GIT_OPTIONAL_LOCKS=0"}, stdin, args...)
	}
	git := func(args ...string) (string, error) { return withIndex("", args...) }
	own, err := run(nil, "", "rev-parse", "--git-path", "index")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(own) {
		own = filepath.Join(dir, own)
	}
	switch b, err := os.ReadFile(own); { // #nosec G304 -- the work tree's own index, where git names it
	case err == nil:
		if err := os.WriteFile(index, b, 0o600); err != nil {
			return "", err
		}
		fi, err := os.Stat(own)
		if err != nil {
			return "", err
		}
		if err := os.Chtimes(index, fi.ModTime(), fi.ModTime()); err != nil {
			return "", err
		}
		list, err := git("ls-files", "-v", "-z")
		if err != nil {
			return "", err
		}
		var flagged []string
		for _, e := range strings.Split(list, "\x00") {
			tag, path, ok := strings.Cut(e, " ")
			if !ok || len(tag) != 1 || (tag != "S" && strings.ToUpper(tag) == tag) {
				continue
			}
			if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(path))); err == nil {
				flagged = append(flagged, path+"\x00")
			}
		}
		for _, flag := range []string{"--no-assume-unchanged", "--no-skip-worktree"} {
			if len(flagged) == 0 {
				break
			}
			if _, err := withIndex(strings.Join(flagged, ""), "update-index", flag, "-z", "--stdin"); err != nil {
				return "", err
			}
		}
	case !errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("check: read the index of %s: %w", dir, err)
	default:
		if _, err := git("rev-parse", "--verify", "--quiet", "HEAD^{tree}"); err == nil {
			if _, err := git("read-tree", "HEAD"); err != nil {
				return "", err
			}
		}
	}
	if _, err := git("add", "-A", "--", "."); err != nil {
		return "", err
	}
	return git("write-tree")
}
