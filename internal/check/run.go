package check

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	// CacheBypassed says why the run neither reused nor kept any result, when it did not: its tree
	// hash did not cover the whole tree.
	CacheBypassed string `json:"-"`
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
	// Stages, when set, runs the stages the cache does not answer somewhere else, in a checkout of
	// the same commit (in an org's container, D16), instead of here. Run still hashes the work tree
	// here, keys and keeps the results, and takes from Stages only each stage's outcome, exit
	// status, output tail and duration.
	Stages StageRunner
}

// StageRunner runs stages somewhere else and returns each one's result, in order.
type StageRunner interface {
	RunStages(ctx context.Context, stages []Stage) ([]Result, error)
}

// Run hashes the work tree at dir, then runs each stage in order, reusing a result kept for the
// same tree and stage config. While any part of the tree is not covered by its hash (see
// Uncovered), the cache is bypassed: nothing is reused or kept, and each result says why. It
// returns every stage's result; the check passes when no hard stage failed. Every stage runs, so
// one run shows every failure.
func (r *Runner) Run(ctx context.Context, dir string, c Config) ([]Result, error) {
	top, tree, gitlinks, err := hashTree(ctx, dir)
	if err != nil {
		return nil, err
	}
	keys := make([]string, len(c.Stages))
	for i, s := range c.Stages {
		keys[i] = s.Key(tree)
	}
	uncovered, err := uncoveredIn(ctx, top, gitlinks)
	if err != nil {
		return nil, err
	}
	cache, bypassed := r.Cache, ""
	if len(uncovered) > 0 {
		cache, bypassed = nil, strings.Join(uncovered, "; ")
	}
	cached := map[string]Result{}
	if cache != nil {
		if cached, err = cache.Lookup(ctx, keys); err != nil {
			return nil, err
		}
	}
	env := r.Env
	if env == nil {
		env = Scrubbed(os.Environ())
	}
	var elsewhere map[int]Result
	if r.Stages != nil {
		var pending []Stage
		var at []int
		for i, s := range c.Stages {
			if res, ok := cached[keys[i]]; !ok || (res.Outcome != Pass && res.Outcome != Fail) {
				pending, at = append(pending, s), append(at, i)
			}
		}
		if len(pending) > 0 {
			rs, err := r.Stages.RunStages(ctx, pending)
			if err != nil {
				return nil, err
			}
			if len(rs) != len(pending) {
				return nil, fmt.Errorf("check: %d stages were run elsewhere, and %d results came back", len(pending), len(rs))
			}
			elsewhere = map[int]Result{}
			for j, i := range at {
				elsewhere[i] = fromElsewhere(c.Stages[i], rs[j])
			}
		}
	}
	out := make([]Result, 0, len(c.Stages))
	var fresh []Result
	for i, s := range c.Stages {
		if res, ok := cached[keys[i]]; ok && (res.Outcome == Pass || res.Outcome == Fail) {
			res.Cached = true
			out = append(out, res)
			continue
		}
		var res Result
		if r.Stages != nil {
			res = elsewhere[i]
		} else {
			res = runStage(ctx, dir, env, s)
		}
		res.Tree, res.Config, res.Key, res.CacheBypassed = tree, s.ConfigHash(), keys[i], bypassed
		out = append(out, res)
		if res.Outcome == Pass || res.Outcome == Fail {
			fresh = append(fresh, res)
		}
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
	}
	if cache != nil && len(fresh) > 0 {
		if err := cache.Record(ctx, fresh); err != nil {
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

// fromElsewhere is a stage's result as a StageRunner returned it, kept only as far as Run takes it:
// a result for another stage, or with an outcome lucy does not know, is an error; the tail is capped
// as a failure shows it.
func fromElsewhere(s Stage, got Result) Result {
	res := Result{Stage: s.Name, Enforcement: s.Enforcement, Exit: -1, Duration: max(got.Duration, 0)}
	switch {
	case got.Stage != s.Name:
		res.Outcome, res.Tail = Error, fmt.Sprintf("lucy check: the result for %s named another stage", s.Name)
	case got.Outcome == Pass:
		res.Outcome, res.Exit = Pass, 0
	case got.Outcome == Fail || got.Outcome == Timeout || got.Outcome == Error:
		res.Outcome, res.Tail = got.Outcome, Tail([]byte(got.Tail))
		if got.Outcome == Fail {
			res.Exit = got.Exit
		}
	default:
		res.Outcome, res.Tail = Error, fmt.Sprintf("lucy check: the result for %s has no outcome lucy knows", s.Name)
	}
	return res
}

// RunHere runs stages in dir with env, one after another, and returns each one's result as a
// StageRunner does: the side of RunStages that runs where the checkout is (`lucy check-stages`).
func RunHere(ctx context.Context, dir string, env []string, stages []Stage) []Result {
	out := make([]Result, 0, len(stages))
	for _, s := range stages {
		out = append(out, runStage(ctx, dir, env, s))
		if ctx.Err() != nil {
			break
		}
	}
	return out
}

// StagesCommand is `lucy check-stages`: in an org's container, it reads a run's check stages as
// JSON on stdin, runs them in its working directory, the checkout in the check's own directory,
// with a fresh home, temporary and cache directories of the check's own, and writes their results
// as JSON (ServeCheck); then it removes the check's directory (RemoveCheckout).
const StagesCommand = "check-stages"

// MaxStagesInput bounds the stages `lucy check-stages` reads.
const MaxStagesInput = 1 << 20

// ServeStages is `lucy check-stages`: it reads the stages to run as JSON from in, runs them in dir
// with env (RunHere) and writes their results as JSON to out.
func ServeStages(ctx context.Context, dir string, env []string, in io.Reader, out io.Writer) error {
	b, err := io.ReadAll(io.LimitReader(in, MaxStagesInput+1))
	if err != nil {
		return err
	}
	if len(b) > MaxStagesInput {
		return fmt.Errorf("check: the stages are over %d bytes", MaxStagesInput)
	}
	var stages []Stage
	if err := json.Unmarshal(b, &stages); err != nil {
		return fmt.Errorf("check: the stages are not JSON: %w", err)
	}
	if len(stages) > MaxStages {
		return fmt.Errorf("check: %d stages, past the %d a Runway may have", len(stages), MaxStages)
	}
	for _, s := range stages {
		if len(s.Run) == 0 || s.Run[0] == "" || s.Timeout <= 0 || s.Timeout > MaxTimeout {
			return fmt.Errorf("check: stage %q has no command or no timeout lucy takes", s.Name)
		}
	}
	return json.NewEncoder(out).Encode(RunHere(ctx, dir, env, stages))
}

// checkoutName is the name the runner gives a check's own directory in the container, which holds
// its checkout: its process's.
var checkoutName = regexp.MustCompile(`^lucy-[0-9a-f]{12}-c[0-9]+$`)

// RemoveCheckout removes dir, the check's own directory that holds the checkout `lucy check-stages`
// ran a check's stages in and the check's fresh directories (CheckDir), once their results are
// written. It removes only a real directory strictly inside root, both compared with their symlinks
// resolved, named as the runner names a check's directory, and neither / nor the home directory nor
// an ancestor of either; otherwise it removes nothing and says why. The removal deletes a symlink in
// the directory as a link and never follows it, and it first gives the owner access to a directory
// in it that lacks it, as Go's module cache leaves its own.
func RemoveCheckout(root, dir string) error {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return fmt.Errorf("check: the root %q is not an absolute, clean path", root)
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("check: the checkout %q is not an absolute path", dir)
	}
	dir = filepath.Clean(dir)
	if !checkoutName.MatchString(filepath.Base(dir)) {
		return fmt.Errorf("check: %s is not named as a check's checkout", dir)
	}
	rroot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(dir))
	if err != nil {
		return err
	}
	resolved := filepath.Join(parent, filepath.Base(dir))
	if rel, err := filepath.Rel(rroot, resolved); err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("check: %s is not inside the root %s", resolved, rroot)
	}
	if resolved == string(filepath.Separator) {
		return fmt.Errorf("check: %s is the root directory", resolved)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if h, err := filepath.EvalSymlinks(home); err == nil {
			home = h
		}
		if rel, err := filepath.Rel(resolved, filepath.Clean(home)); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("check: %s is the home directory %s or holds it", resolved, home)
		}
	}
	fi, err := os.Lstat(resolved)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("check: %s is not a directory (it is %v)", resolved, fi.Mode())
	}
	return removeAll(resolved)
}

// removeAll removes dir and everything in it. When that fails it gives the owner read, write and
// search access to every directory in dir that lacks it, as Go's module cache leaves its own
// read-only, and tries once more. It walks and changes modes through an os.Root at dir, so a
// symlink in dir, even one swapped in while it walks, never leads it outside.
func removeAll(dir string) error {
	if err := os.RemoveAll(dir); err == nil {
		return nil
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	_ = fs.WalkDir(r.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if fi, err := d.Info(); err == nil && fi.Mode().Perm()&0o700 != 0o700 {
			_ = r.Chmod(p, fi.Mode().Perm()|0o700)
		}
		return nil
	})
	_ = r.Close()
	return os.RemoveAll(dir)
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

// TreeHash is the git tree hash of the whole work tree dir is in, as it stands: tracked and
// untracked files alike, ignored ones left out, but a tracked file kept even when an ignore pattern
// matches it. It is computed from the top of the work tree through a fresh, empty throwaway index,
// so every file's content is hashed (no stat cache, no index flags to trust), and the work tree's
// own index is only read, never written.
func TreeHash(ctx context.Context, dir string) (string, error) {
	_, tree, _, err := hashTree(ctx, dir)
	return tree, err
}

// hashTree is TreeHash, with the top of the work tree and every gitlink the hash holds.
func hashTree(ctx context.Context, dir string) (top, tree string, gitlinks []string, err error) {
	f, err := os.CreateTemp("", "lucy-check-index-")
	if err != nil {
		return "", "", nil, err
	}
	index := f.Name()
	_ = f.Close()
	_ = os.Remove(index) // git wants to create the index itself
	defer func() { _ = os.Remove(index) }()
	if top, err = topLevel(ctx, dir); err != nil {
		return "", "", nil, err
	}
	tracked, err := git(ctx, top, nil, "", "ls-files", "-z")
	if err != nil {
		return "", "", nil, err
	}
	throwaway := []string{"GIT_INDEX_FILE=" + index}
	if _, err := git(ctx, top, throwaway, "", "add", "-A", "--", "."); err != nil {
		return "", "", nil, err
	}
	var present strings.Builder
	for _, path := range strings.Split(tracked, "\x00") {
		if path == "" {
			continue
		}
		if _, err := os.Lstat(filepath.Join(top, filepath.FromSlash(path))); err == nil {
			present.WriteString(path + "\x00")
		}
	}
	if present.Len() > 0 {
		if _, err := git(ctx, top, append(throwaway, "GIT_LITERAL_PATHSPECS=1"), present.String(),
			"add", "-f", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return "", "", nil, err
		}
	}
	staged, err := git(ctx, top, throwaway, "", "ls-files", "-s", "-z")
	if err != nil {
		return "", "", nil, err
	}
	for _, e := range strings.Split(staged, "\x00") {
		if meta, path, ok := strings.Cut(e, "\t"); ok && strings.HasPrefix(meta, "160000 ") {
			gitlinks = append(gitlinks, path)
		}
	}
	if tree, err = git(ctx, top, throwaway, "", "write-tree"); err != nil {
		return "", "", nil, err
	}
	return top, strings.TrimSpace(tree), gitlinks, nil
}

// Uncovered lists, each with its reason, what the tree hash of the work tree dir is in does not
// cover: the hash holds a nested repository only as a gitlink to its commit, which covers it only
// when it is a registered submodule (named in .gitmodules, its gitlink in the work tree's own
// index) that is clean (no uncommitted or untracked changes, at the commit its gitlink records).
// A result is reused or kept only while this list is empty, and the push gate must refuse to push
// while it is not.
func Uncovered(ctx context.Context, dir string) ([]string, error) {
	top, _, gitlinks, err := hashTree(ctx, dir)
	if err != nil {
		return nil, err
	}
	return uncoveredIn(ctx, top, gitlinks)
}

func uncoveredIn(ctx context.Context, top string, gitlinks []string) ([]string, error) {
	registered := map[string]bool{}
	if _, err := os.Lstat(filepath.Join(top, ".gitmodules")); err == nil {
		out, err := git(ctx, top, nil, "", "config", "-z", "-f", ".gitmodules", "--get-regexp", `^submodule\..*\.path$`)
		var exit *exec.ExitError
		if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1) {
			return nil, err
		}
		for _, entry := range strings.Split(out, "\x00") {
			if _, path, ok := strings.Cut(entry, "\n"); ok {
				registered[path] = true
			}
		}
	}
	staged, err := git(ctx, top, nil, "", "ls-files", "-s", "-z")
	if err != nil {
		return nil, err
	}
	inIndex := map[string]bool{}
	for _, e := range strings.Split(staged, "\x00") {
		if meta, path, ok := strings.Cut(e, "\t"); ok && strings.HasPrefix(meta, "160000 ") {
			inIndex[path] = true
		}
	}
	var out []string
	for _, path := range gitlinks {
		switch {
		case !registered[path]:
			out = append(out, "nested repository "+path+" is not a registered submodule")
		case !inIndex[path]:
			out = append(out, "nested repository "+path+" is a registered submodule not in the index")
		}
	}
	status, err := git(ctx, top, nil, "", "status", "--porcelain=v2", "-z", "--ignore-submodules=none", "--untracked-files=normal")
	if err != nil {
		return nil, err
	}
	entries := strings.Split(status, "\x00")
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		fields := map[byte]int{'1': 9, '2': 10, 'u': 11}[firstByte(e)]
		if fields == 0 {
			continue
		}
		f := strings.SplitN(e, " ", fields)
		if firstByte(e) == '2' {
			i++ // a rename's original path follows
		}
		if len(f) == fields && strings.HasPrefix(f[2], "S") && f[2] != "S..." {
			out = append(out, "dirty submodule "+f[fields-1])
		}
	}
	return out, nil
}

func firstByte(s string) byte {
	if s == "" {
		return 0
	}
	return s[0]
}

func topLevel(ctx context.Context, dir string) (string, error) {
	top, err := git(ctx, dir, nil, "", "rev-parse", "--show-toplevel")
	return strings.TrimSpace(top), err
}

// git runs one fixed git subcommand in dir, with a scrubbed environment and no optional locks, so
// it never writes the work tree's own index.
func git(ctx context.Context, dir string, env []string, stdin string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...) // #nosec G204 -- fixed git subcommands
	cmd.Env = append(append(Scrubbed(os.Environ()), "GIT_OPTIONAL_LOCKS=0"), env...)
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return string(out), fmt.Errorf("check: git %s in %s: %w: %s", args[0], dir, err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// IsTopLevel reports whether dir is the top of its own git work tree, asking git with env scrubbed:
// a run whose directory is not its repository's checkout, even one inside some other work tree,
// has nothing to check.
func IsTopLevel(ctx context.Context, dir string, env []string) bool {
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--show-toplevel") // #nosec G204 -- a fixed git subcommand
	cmd.Env = append(Scrubbed(env), "GIT_OPTIONAL_LOCKS=0")
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	top, err := filepath.EvalSymlinks(strings.TrimSpace(string(out)))
	if err != nil {
		return false
	}
	want, err := filepath.EvalSymlinks(dir)
	return err == nil && top == want
}
