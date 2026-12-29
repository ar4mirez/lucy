package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"sync"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
	"github.com/ar4mirez/lucy/internal/review"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/server"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/tower"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// ImplementerFamily is the model family of the Pilots' harness (Claude Code): a review by the same
// family is allowed and recorded as same-family (LUCY-VAL-003).
const ImplementerFamily = "anthropic"

// fullSHA is a full git object id, SHA-1 or SHA-256.
var fullSHA = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// reviews runs the daemon's reviews of runs' commits, one at a time per commit, in the background:
// a model call outlasts an API call (LUCY-VAL-003, LUCY-SEC-008).
type reviews struct {
	ctx        context.Context // the daemon's: its end stops every review
	reviewer   *review.Reviewer
	worktrees  *worktree.Source
	flightSpec func(flight string) (tower.Status, bool)
	log        *slog.Logger

	mu      sync.Mutex
	configs map[string]review.Config
	running map[string]bool // org/run/commit
	wg      sync.WaitGroup
}

func (r *reviews) set(rs []spec.Resource) {
	by, errs := review.Bindings(rs)
	for _, err := range errs {
		r.log.Warn("lucy-review binding refused: its Runway has no reviewer, and its work waits for the owner", "error", err)
	}
	r.mu.Lock()
	r.configs = by
	r.mu.Unlock()
}

func (r *reviews) config(org, runway string) (review.Config, bool) {
	c, ok := r.configSnapshot()[org+"/"+runway]
	return c, ok
}

// configSnapshot returns the immutable map from the last config load.
func (r *reviews) configSnapshot() map[string]review.Config {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.configs
}

// Status is what review.status answers: the latest review of the commit, or that one is running,
// or neither.
func (r *reviews) Status(ctx context.Context, ri runner.RunInfo, commit string) (state string, c review.Completed, err error) {
	c, done, err := review.Latest(ctx, r.reviewer.Store, ri.Org, ri.Run, commit)
	if err != nil {
		return "", review.Completed{}, err
	}
	if done {
		return "done", c, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running[ri.Org+"/"+ri.Run+"/"+commit] {
		return "running", review.Completed{}, nil
	}
	return "none", review.Completed{}, nil
}

// Request starts the review of ri's commit unless it has one or one is running, and returns the
// review's state. A Runway without a reviewer is refused: the push gate holds its work.
func (r *reviews) Request(ctx context.Context, ri runner.RunInfo, commit string) (string, review.Completed, error) {
	if !fullSHA.MatchString(commit) {
		return "", review.Completed{}, fmt.Errorf("%w: the commit is not a full object id", errInvalidReview)
	}
	cfg, ok := r.config(ri.Org, ri.Project)
	if !ok {
		return "", review.Completed{}, fmt.Errorf("%w: the Runway has no lucy-review binding", errInvalidReview)
	}
	if state, c, err := r.Status(ctx, ri, commit); err != nil || state != "none" {
		return state, c, err
	}
	slot, _, ok := r.worktrees.Slot(ctx, ri.Org, ri.Project, ri.Run)
	if !ok {
		return "", review.Completed{}, fmt.Errorf("%w: the run holds no worktree checkout", errInvalidReview)
	}
	dir, err := filepath.EvalSymlinks(slot.Path)
	if err != nil {
		return "", review.Completed{}, err
	}
	head, err := gitOut(ctx, dir, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil || head != commit {
		return "", review.Completed{}, fmt.Errorf("%w: the commit is not the run's worktree HEAD", errInvalidReview)
	}
	key := ri.Org + "/" + ri.Run + "/" + commit
	r.mu.Lock()
	if r.running == nil {
		r.running = map[string]bool{}
	}
	if r.running[key] {
		r.mu.Unlock()
		return "running", review.Completed{}, nil
	}
	// A review may have completed between Status and taking the lock.
	if c, done, err := review.Latest(ctx, r.reviewer.Store, ri.Org, ri.Run, commit); done || err != nil {
		r.mu.Unlock()
		return "done", c, err
	}
	r.running[key] = true
	r.mu.Unlock()
	var st tower.Status
	var known bool
	if r.flightSpec != nil {
		st, known = r.flightSpec(ri.Flight)
		known = known && st.Org == ri.Org && st.Project == ri.Project
	}
	r.wg.Go(func() {
		defer func() {
			r.mu.Lock()
			delete(r.running, key)
			r.mu.Unlock()
		}()
		if err := r.runReview(cfg, ri, slot, dir, commit, st, known); err != nil {
			r.log.Warn("a review was not recorded", "run", ri.Run, "err", err)
		}
	})
	return "running", review.Completed{}, nil
}

func (r *reviews) runReview(cfg review.Config, ri runner.RunInfo, slot worktree.SlotInfo, dir, commit string, st tower.Status, known bool) error {
	goal, acceptance := ri.Goal, ""
	input := review.RunInput{Base: slot.BaseSHA, Previous: slot.Refresh, Requested: ri.FullReview,
		Reuse: !ri.FullReview && (ri.Policy.CheckLevel == resourcepolicy.Light ||
			ri.Policy.CheckLevel == "" && (ri.Refresh != "" || ri.Validation()))}
	if known {
		acceptance = st.Acceptance
		// A Pilot respecified while it works keeps the goal it started with, so its review is no
		// evidence about the Flight's current spec. A validation run has no goal of its own.
		if st.Goal != "" && (ri.Validation() || ri.QueuedSeq > st.SpecRevision) {
			goal = st.Goal
			input.Spec = review.SpecDigest(goal, acceptance, st.SpecRevision)
		}
	}
	pack := review.Pack{Mode: review.Full}
	var err error
	if input.Tree, err = gitOut(r.ctx, dir, "rev-parse", "--verify", "--end-of-options", commit+"^{tree}"); err == nil {
		pack, err = r.buildPack(cfg, ri, slot, dir, commit, goal, acceptance, input)
	}
	if err != nil {
		c := review.Completed{Run: ri.Run, Commit: commit, Model: cfg.Model, Family: cfg.Family, Mode: pack.Mode,
			Spec: input.Spec, Error: "the context could not be built: " + err.Error()}
		_, err := r.reviewer.Store.Append(r.ctx, review.Stream(ri.Org), eventstore.AnyVersion, "daemon", c)
		return err
	}
	_, err = r.reviewer.ReviewRun(r.ctx, cfg, ri.Run, commit, pack, ImplementerFamily, input)
	return err
}

// buildPack is the full pull request's pack, or for a refresh of a head whose review passed, the
// refresh's. A verdict on the full pull request with this same code stands for the refresh too.
func (r *reviews) buildPack(cfg review.Config, ri runner.RunInfo, slot worktree.SlotInfo, dir, commit, goal, acceptance string, input review.RunInput) (review.Pack, error) {
	full, err := review.BuildPack(r.ctx, dir, slot.BaseSHA, commit, goal, acceptance, cfg.SecurityPaths, cfg.ContextBytes)
	if err != nil {
		return review.Pack{Mode: review.Full}, err
	}
	if cfg.Docs != nil {
		if touched := cfg.Docs.Touched(full.Changed); len(touched) > 0 {
			docs, err := review.BuildDocsPack(r.ctx, dir, slot.BaseSHA, commit, touched, full.Changed, cfg.ContextBytes)
			if err != nil {
				return full, err
			}
			full.Docs = &docs
		}
	}
	if input.Spec == "" || ri.Refresh == "" || !input.Reuse || slot.Refresh != ri.Head || !fullSHA.MatchString(slot.Refresh) {
		return full, nil
	}
	if passed, err := r.reviewedHead(ri, input.Spec); err != nil || !passed {
		return full, err
	}
	if recorded, err := r.reviewer.Recorded(r.ctx, cfg, full, ImplementerFamily, input); err != nil || recorded {
		return full, err
	}
	pack, err := review.BuildRefreshPack(r.ctx, dir, slot.Refresh, slot.BaseSHA, commit, goal, acceptance, cfg.SecurityPaths, cfg.ContextBytes)
	if err != nil {
		return full, nil // the refresh cannot be shown safely and whole
	}
	if cfg.Docs != nil {
		if pack.Docs, err = review.BuildRefreshDocsPack(r.ctx, dir, commit, cfg.Docs, pack, cfg.ContextBytes); err != nil {
			return pack, err
		}
	}
	return pack, nil
}

// reviewedHead reports whether the latest review of the refresh's starting head for this Flight
// passed under the goal and acceptance specDigest identifies.
func (r *reviews) reviewedHead(ri runner.RunInfo, specDigest string) (bool, error) {
	c, ok, err := review.LatestForHead(r.ctx, r.reviewer.Store, ri.Org, ri.Project, ri.Flight, ri.Head, ri.Generation)
	return ok && c.Passed() && c.Spec == specDigest, err
}

func (r *reviews) wait() { r.wg.Wait() }

// errInvalidReview is a review request the daemon refuses.
var errInvalidReview = server.ReviewRefusal
