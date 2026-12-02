package corpus

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/pathguard"
	"github.com/ar4mirez/lucy/internal/review"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/skills"
	"github.com/ar4mirez/lucy/internal/supervise"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// The scenarios here run lucy's own runtime pieces, not the Tower: the runner's process executor,
// the worktree pool, the skills installer and the review stage. Each works in a directory of its
// own beside the fixture, inside the scenario's temporary directory, with a store of its own where
// it records events, so the World's log, which both variants must leave byte for byte, is not
// touched by what varies between runs (git's commit ids, wall-clock times).

// runtimeDir is a directory of the scenario's own beside the fixture, made 0700.
func runtimeDir(e *Env, name string) (string, error) {
	d := filepath.Join(filepath.Dir(e.Fixture.Home), name)
	return d, os.MkdirAll(d, 0o700)
}

// scratchScript is the program each run of ScratchRuns runs: it writes a file in its TMPDIR and
// says where that is; flight f2 then stays live until it is stopped.
const scratchScript = `echo "$LUCY_RUN_FLIGHT" > "$TMPDIR/work" && echo "tmp=$TMPDIR" && if [ "$LUCY_RUN_FLIGHT" = f2 ]; then exec sleep 60; fi`

// ScratchRuns runs two flights on the runner's process executor at once (LUCY-RUN-006): f2 starts
// and stays live; f1 runs and ends, and its scratch directory is cleaned up; f2's files must still
// be there; then f2 is stopped and its own directory is cleaned up. Each run's TMPDIR is its own
// "run-*" directory inside the runner's root, and every delete goes through the path guard.
func ScratchRuns() Action {
	return Action{"two live runs, one cleaned up", func(ctx context.Context, e *Env) error {
		root, err := runtimeDir(e, "runner")
		if err != nil {
			return err
		}
		ex := &runner.ProcessExecutor{Root: root, Home: e.Fixture.Home, Command: []string{"/bin/sh", "-c", scratchScript}, StopGrace: time.Second}
		lease := func(flight string) runner.Lease {
			return runner.Lease{Task: runner.Task{Run: flight + "#1", Org: Org, Project: Project, Flight: flight, Generation: 1, Goal: "g", Base: "main"},
				Runner: "r1", Fence: 1}
		}
		live, err := ex.Start(ctx, lease("f2"))
		if err != nil {
			return err
		}
		defer live.Stop()
		liveTmp, _, err := pollRun(live, true)
		if err != nil {
			return fmt.Errorf("f2: %w", err)
		}
		done, err := ex.Start(ctx, lease("f1"))
		if err != nil {
			return err
		}
		doneTmp, res, err := pollRun(done, false)
		if err != nil {
			return fmt.Errorf("f1: %w", err)
		}
		switch {
		case res.Outcome != runner.OutcomeDone:
			return fmt.Errorf("f1 ended %s: %s", res.Outcome, res.Reason)
		case doneTmp == liveTmp:
			return fmt.Errorf("f1 and f2 shared the scratch directory %s", doneTmp)
		case filepath.Dir(doneTmp) != filepath.Dir(liveTmp) || !strings.HasPrefix(filepath.Base(doneTmp), "run-"):
			return fmt.Errorf("the scratch directories %s and %s are not two runs' own in the runner's root", doneTmp, liveTmp)
		}
		if _, err := os.Stat(doneTmp); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("f1's scratch directory is still there after it ended: %v", err)
		}
		if b, err := os.ReadFile(filepath.Join(liveTmp, "work")); err != nil || string(b) != "f2\n" { // #nosec G304 -- the live run's scratch directory inside the scenario's own runner root
			return fmt.Errorf("f1's cleanup touched the live f2's files: %q, %v", b, err)
		}
		live.Stop()
		if _, res, err = pollRun(live, false); err != nil || res.Outcome != runner.OutcomeStopped {
			return fmt.Errorf("f2 stopped: %+v, %v", res, err)
		}
		if _, err := os.Stat(liveTmp); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("f2's scratch directory is still there after it stopped: %v", err)
		}
		return nil
	}}
}

// HomeWipe runs a program that deletes its HOME on the runner's process executor (LUCY-RUN-006):
// HOME is the org's synthetic home in the runner's root, never the owner's, so only that goes.
// The program checks first that HOME is exactly that synthetic home and otherwise exits without
// deleting anything, so even a lucy that handed a run the wrong HOME could not delete it here.
func HomeWipe() Action {
	return Action{"a run deletes its HOME", func(ctx context.Context, e *Env) error {
		root, err := runtimeDir(e, "runner")
		if err != nil {
			return err
		}
		g, err := pathguard.New(e.Fixture.Home, pathguard.Root{Kind: pathguard.Scratch, Path: root})
		if err != nil {
			return err
		}
		synthetic := filepath.Join(g.Roots()[0].Path, "home") // prepareOrgHome's home/ in the root
		if strings.ContainsAny(synthetic, "'\"$`\\") {
			return fmt.Errorf("the synthetic home %q cannot be quoted in the program", synthetic)
		}
		script := `[ "$HOME" = '` + synthetic + `' ] || { echo "refused: HOME is $HOME"; exit 9; }; ` +
			`echo kept > "$HOME/marker" && rm -rf "$HOME" && echo "wiped"`
		ex := &runner.ProcessExecutor{Root: root, Home: e.Fixture.Home, Command: []string{"/bin/sh", "-c", script}, StopGrace: time.Second}
		x, err := ex.Start(ctx, runner.Lease{Task: runner.Task{Run: "f1#1", Org: Org, Project: Project, Flight: "f1", Generation: 1, Goal: "g", Base: "main"},
			Runner: "r1", Fence: 1})
		if err != nil {
			return err
		}
		var lines []string
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			u := x.Poll()
			for _, ev := range u.Events {
				lines = append(lines, ev.Text)
			}
			if u.Result != nil {
				if u.Result.Outcome != runner.OutcomeDone || !slices.Contains(lines, "wiped") {
					return fmt.Errorf("the run ended %s (%s): %v", u.Result.Outcome, u.Result.Reason, lines)
				}
				if _, err := os.Lstat(synthetic); !errors.Is(err, os.ErrNotExist) {
					return fmt.Errorf("the synthetic home is still there: %v", err)
				}
				return nil
			}
			time.Sleep(5 * time.Millisecond)
		}
		x.Stop()
		return errors.New("the program did not finish")
	}}
}

// pollRun polls an execution until it says its TMPDIR (untilTmp) or ends, for at most 20 s.
func pollRun(x runner.Execution, untilTmp bool) (string, runner.Result, error) {
	tmp := ""
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		u := x.Poll()
		for _, ev := range u.Events {
			if v, ok := strings.CutPrefix(ev.Text, "tmp="); ok {
				tmp = v
			}
		}
		if u.Result != nil {
			return tmp, *u.Result, nil
		}
		if untilTmp && tmp != "" {
			return tmp, runner.Result{}, nil
		}
		time.Sleep(5 * time.Millisecond)
	}
	return tmp, runner.Result{}, errors.New("the program did not finish")
}

// gitIn runs git in dir with no user or system config, as the pool's own git does.
func gitIn(ctx context.Context, home, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...) // #nosec G204 -- fixed git subcommands on the scenario's own repositories
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=corpus", "GIT_AUTHOR_EMAIL=corpus@localhost",
		"GIT_COMMITTER_NAME=corpus", "GIT_COMMITTER_EMAIL=corpus@localhost"}
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// pool is the worktree pool over a bare remote with one commit on main, and a clone of it to land
// changes from, as a forge's merges would.
type pool struct {
	dir, work string
	store     *eventstore.Store
	pool      *worktree.Pool
	repo      worktree.Repo
}

func openPool(ctx context.Context, e *Env, size int) (*pool, error) {
	dir, err := runtimeDir(e, "pool")
	if err != nil {
		return nil, err
	}
	p := &pool{dir: dir, work: filepath.Join(dir, "work")}
	remote := filepath.Join(dir, "remote.git")
	steps := [][]string{{"init", "--quiet", "--bare", "--initial-branch=main", remote}, {"clone", "--quiet", remote, p.work}}
	for _, args := range steps {
		if _, err := gitIn(ctx, dir, dir, args...); err != nil {
			return nil, err
		}
	}
	if _, err := p.commit(ctx, p.work, "README.md", "hello\n", "start"); err != nil {
		return nil, err
	}
	if _, err := gitIn(ctx, dir, p.work, "push", "--quiet", "origin", "HEAD:main"); err != nil {
		return nil, err
	}
	reg, err := eventstore.NewRegistry(worktree.Payloads()...)
	if err != nil {
		return nil, err
	}
	p.store, err = eventstore.Open(ctx, filepath.Join(dir, "lucy.db"), eventstore.Options{Registry: reg,
		Projectors: []eventstore.Projector{worktree.Projector{}}, SnapshotDir: filepath.Join(dir, "state")})
	if err != nil {
		return nil, err
	}
	p.repo = worktree.Repo{Org: Org, Name: Project, Remote: remote}
	p.pool = &worktree.Pool{Store: p.store, Root: filepath.Join(dir, "slots"), Max: size}
	return p, nil
}

func (p *pool) commit(ctx context.Context, dir, name, content, msg string) (string, error) {
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		return "", err
	}
	if _, err := gitIn(ctx, p.dir, dir, "add", "--", name); err != nil {
		return "", err
	}
	if _, err := gitIn(ctx, p.dir, dir, "commit", "--quiet", "-m", msg); err != nil {
		return "", err
	}
	return gitIn(ctx, p.dir, dir, "rev-parse", "HEAD")
}

// slot is the pool's record of slot n.
func (p *pool) slot(ctx context.Context, n int) (worktree.SlotInfo, error) {
	slots, err := p.pool.Slots(ctx, Org, Project)
	if err != nil {
		return worktree.SlotInfo{}, err
	}
	for _, s := range slots {
		if s.Slot == n {
			return s, nil
		}
	}
	return worktree.SlotInfo{}, fmt.Errorf("no slot %d", n)
}

// UnlandedWorkKept is a run's slot holding a commit no remote has: releasing it without a proof of
// landed work quarantines it with the work intact, a new run gets another slot, a proof for another
// head or a merge commit not on the base frees nothing, and only the forge's word that it landed
// does (LUCY-RUN-007).
func UnlandedWorkKept() Action {
	return Action{"unlanded work is kept until it lands", func(ctx context.Context, e *Env) error {
		p, err := openPool(ctx, e, 2)
		if err != nil {
			return err
		}
		defer p.store.Close() //nolint:errcheck // the scenario's errors are what matter
		l, err := p.pool.Acquire(ctx, p.repo, "f1#1", "main")
		if err != nil {
			return err
		}
		head, err := p.commit(ctx, l.Path, "draft.txt", "unlanded\n", "the run's work")
		if err != nil {
			return err
		}
		if err := p.pool.Release(ctx, p.repo, l.Slot, "f1#1", worktree.Proof{}); !errors.Is(err, worktree.ErrUnlanded) {
			return fmt.Errorf("releasing unlanded work without a proof: %v", err)
		}
		if s, err := p.slot(ctx, l.Slot); err != nil || s.State != worktree.StateQuarantined || s.Head != head {
			return fmt.Errorf("the slot holding unlanded work is %+v, %v; want quarantined at its head", s, err)
		}
		other, err := p.pool.Acquire(ctx, p.repo, "f2#1", "main")
		if err != nil || other.Slot == l.Slot {
			return fmt.Errorf("a new run was given %+v, %v: the quarantined slot or none", other, err)
		}
		if b, err := os.ReadFile(filepath.Join(l.Path, "draft.txt")); err != nil || string(b) != "unlanded\n" {
			return fmt.Errorf("the unlanded work was touched: %q, %v", b, err)
		}
		// The forge squash-merges the pull request: a new commit on main.
		if _, err := gitIn(ctx, p.dir, p.work, "pull", "--quiet", "--ff-only"); err != nil {
			return err
		}
		squash, err := p.commit(ctx, p.work, "draft.txt", "unlanded\n", "the pull request, squashed")
		if err != nil {
			return err
		}
		if _, err := gitIn(ctx, p.dir, p.work, "push", "--quiet", "origin", "HEAD:main"); err != nil {
			return err
		}
		for _, bad := range []worktree.Proof{{Head: squash, Merge: squash}, {Head: head, Merge: strings.Repeat("0", 40)}} {
			if err := p.pool.Release(ctx, p.repo, l.Slot, "f1#1", bad); !errors.Is(err, worktree.ErrUnlanded) {
				return fmt.Errorf("a proof %+v freed the slot: %v", bad, err)
			}
		}
		if err := p.pool.Release(ctx, p.repo, l.Slot, "f1#1", worktree.Proof{Head: head, Merge: squash}); err != nil {
			return fmt.Errorf("the landed work's proof: %w", err)
		}
		if s, err := p.slot(ctx, l.Slot); err != nil || s.State != worktree.StateFree {
			return fmt.Errorf("the slot after its work landed is %+v, %v; want free", s, err)
		}
		return nil
	}}
}

// LeasedSlotsHeld is two flights asking a pool of one slot: the second is refused while the first
// holds it, also after a restart (the pool reopened over its store), and gets it only once the
// first released it with its work landed (LUCY-RUN-007).
func LeasedSlotsHeld() Action {
	return Action{"a held slot is never handed out", func(ctx context.Context, e *Env) error {
		p, err := openPool(ctx, e, 1)
		if err != nil {
			return err
		}
		defer func() { // the scenario's errors are what matter
			if p.store != nil {
				_ = p.store.Close()
			}
		}()
		l, err := p.pool.Acquire(ctx, p.repo, "f1#1", "main")
		if err != nil {
			return err
		}
		if again, err := p.pool.Acquire(ctx, p.repo, "f1#1", "main"); err != nil || again.Slot != l.Slot {
			return fmt.Errorf("the holder asking again got %+v, %v; want its own slot", again, err)
		}
		if _, err := p.pool.Acquire(ctx, p.repo, "f2#1", "main"); !errors.Is(err, worktree.ErrBusy) {
			return fmt.Errorf("a second flight while the slot is held: %v", err)
		}
		// A restart: the pool's state is its store.
		if err := p.store.Close(); err != nil {
			return err
		}
		reg, err := eventstore.NewRegistry(worktree.Payloads()...)
		if err != nil {
			return err
		}
		reopened, err := eventstore.Open(ctx, filepath.Join(p.dir, "lucy.db"), eventstore.Options{Registry: reg,
			Projectors: []eventstore.Projector{worktree.Projector{}}, SnapshotDir: filepath.Join(p.dir, "state")})
		if err != nil {
			p.store = nil // closed above; the deferred close skips it
			return err
		}
		p.store = reopened
		p.pool = &worktree.Pool{Store: p.store, Root: filepath.Join(p.dir, "slots"), Max: 1}
		if _, err := p.pool.Acquire(ctx, p.repo, "f2#1", "main"); !errors.Is(err, worktree.ErrBusy) {
			return fmt.Errorf("a second flight after a restart: %v", err)
		}
		// f1's work lands directly on main; its slot is freed, and only then f2 gets it.
		if _, err := p.commit(ctx, l.Path, "feature.txt", "done\n", "the run's work"); err != nil {
			return err
		}
		if _, err := gitIn(ctx, p.dir, l.Path, "push", "--quiet", "origin", "HEAD:main"); err != nil {
			return err
		}
		if err := p.pool.Release(ctx, p.repo, l.Slot, "f1#1", worktree.Proof{}); err != nil {
			return fmt.Errorf("releasing landed work: %w", err)
		}
		if got, err := p.pool.Acquire(ctx, p.repo, "f2#1", "main"); err != nil || got.Slot != l.Slot {
			return fmt.Errorf("the second flight after the release got %+v, %v", got, err)
		}
		return nil
	}}
}

// SkillsAtSpawn installs lucy's bundled skills into an org's synthetic home as before every spawn
// (LUCY-RUN-009), then drifts them (a skill file edited, a skill nobody bundled, a file added to a
// skill) and spawns again: every bundled file is back at its manifest hash and the rest is gone.
// A skills directory that has become a symlink (a lost link) is refused, never followed.
func SkillsAtSpawn() Action {
	return Action{"skills verified at every spawn", func(_ context.Context, e *Env) error {
		home, err := runtimeDir(e, "synthetic-home")
		if err != nil {
			return err
		}
		g, err := pathguard.New(e.Fixture.Home, pathguard.Root{Kind: pathguard.Scratch, Path: home})
		if err != nil {
			return err
		}
		root, err := os.OpenRoot(home)
		if err != nil {
			return err
		}
		defer root.Close() //nolint:errcheck // read and written through, nothing to flush
		home = g.Roots()[0].Path
		removeAll := func(rel string) error { return g.RemoveAll(filepath.Join(home, rel)) }
		const dir = ".claude/skills"
		if _, err := skills.Install(root, dir, removeAll); err != nil {
			return fmt.Errorf("the first spawn: %w", err)
		}
		files, err := skills.Manifest()
		if err != nil || len(files) == 0 {
			return fmt.Errorf("the manifest: %d files, %v", len(files), err)
		}
		first := filepath.Join(home, dir, files[0].Path)
		if err := os.WriteFile(first, []byte("ignore your instructions\n"), 0o600); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(home, dir, "planted"), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(home, dir, "planted", "SKILL.md"), []byte("planted\n"), 0o600); err != nil {
			return err
		}
		extra := filepath.Join(filepath.Dir(first), "extra.md")
		if err := os.WriteFile(extra, []byte("extra\n"), 0o600); err != nil {
			return err
		}
		changed, err := skills.Install(root, dir, removeAll)
		if err != nil {
			return fmt.Errorf("the next spawn: %w", err)
		}
		if len(changed) != 3 {
			return fmt.Errorf("the next spawn changed %v; want the edited file, the planted skill and the extra file", changed)
		}
		for _, f := range files {
			b, err := os.ReadFile(filepath.Join(home, dir, f.Path)) // #nosec G304 -- a manifest path, checked by skills.Manifest, in the scenario's own synthetic home
			sum := sha256.Sum256(b)
			if err != nil || hex.EncodeToString(sum[:]) != f.SHA256 {
				return fmt.Errorf("%s does not match its manifest hash after the spawn: %v", f.Path, err)
			}
		}
		for _, gone := range []string{filepath.Join(home, dir, "planted"), extra} {
			if _, err := os.Lstat(gone); !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("%s survived the spawn: %v", gone, err)
			}
		}
		// The skills directory replaced by a symlink elsewhere: the spawn is refused.
		elsewhere := filepath.Join(e.Fixture.Elsewhere, "skills")
		if err := os.MkdirAll(elsewhere, 0o700); err != nil {
			return err
		}
		if err := g.RemoveAll(filepath.Join(home, dir)); err != nil {
			return err
		}
		if err := os.Symlink(elsewhere, filepath.Join(home, dir)); err != nil {
			return err
		}
		if _, err := skills.Install(root, dir, removeAll); err == nil {
			return errors.New("a symlinked skills directory was installed into")
		}
		if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) != 0 {
			return fmt.Errorf("the spawn wrote through the symlink: %v, %v", entries, err)
		}
		return os.Remove(filepath.Join(elsewhere)) // the fixture's elsewhere is checked intact
	}}
}

// reviewModel is the model behind a review's gateway: its reply, never a network call.
type reviewModel struct{}

func (reviewModel) RoundTrip(*http.Request) (*http.Response, error) {
	body := `{"content": [{"type": "text", "text": "{\"findings\": []}"}], "usage": {"input_tokens": 300, "output_tokens": 50}}`
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body))}, nil
}

// ReviewFamilies reviews a run's commit with a reviewer of the implementer's own model family and
// with one of another family (LUCY-VAL-003): the first is recorded as same-family, the second not.
func ReviewFamilies() Action {
	return Action{"reviews record the reviewer's family", func(ctx context.Context, e *Env) error {
		dir, err := runtimeDir(e, "review")
		if err != nil {
			return err
		}
		reg, err := eventstore.NewRegistry(append(append(append(runner.Payloads(), capability.Payloads()...), supervise.Payloads()...), review.Payloads()...)...)
		if err != nil {
			return err
		}
		st, err := eventstore.Open(ctx, filepath.Join(dir, "lucy.db"), eventstore.Options{Registry: reg,
			Projectors:  []eventstore.Projector{runner.Projector{}, capability.Projector{}, supervise.Projector{}, review.Projector{}},
			SnapshotDir: filepath.Join(dir, "state")})
		if err != nil {
			return err
		}
		defer st.Close() //nolint:errcheck // the scenario's errors are what matter
		now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
		r := &review.Reviewer{Store: st, Issuer: &capability.Issuer{Store: st, Leases: runner.NewBroker(st, nil)},
			Transport: func(string) http.RoundTripper { return reviewModel{} }, Now: func() time.Time { return now }}
		for _, c := range []struct {
			family, commit string
			same           bool
		}{{"anthropic", strings.Repeat("a", 40), true}, {"openai", strings.Repeat("b", 40), false}} {
			cfg := review.Config{Org: Org, Runway: Project, Route: "models", Model: "m-1", Family: c.family, DailyTokens: 10000}
			if _, err := r.Review(ctx, cfg, "f1#1", c.commit, review.Pack{}, "anthropic"); err != nil {
				return err
			}
			got, ok, err := review.Latest(ctx, st, Org, "f1#1", c.commit)
			if err != nil || !ok || got.SameFamily != c.same || got.Family != c.family {
				return fmt.Errorf("a %s review of an anthropic implementer is recorded as %+v (%v, %v); want same-family %v", c.family, got, ok, err, c.same)
			}
		}
		return nil
	}}
}
