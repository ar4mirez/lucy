package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/ar4mirez/lucy/internal/eventstore"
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
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.configs[org+"/"+runway]
	return c, ok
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
	goal := ri.Goal
	if ri.FullReview && ri.Validation() && known && st.Goal != "" {
		goal = st.Goal
	}
	input := review.RunInput{Base: slot.BaseSHA, Previous: slot.Refresh, Reuse: (ri.Refresh != "" || ri.Validation()) && !ri.FullReview}
	if known {
		input.Spec = review.SpecDigest(goal, st.Acceptance, st.SpecRevision)
	}
	pack, err := r.buildPack(cfg, ri, slot, dir, commit, goal, st, input.Spec, known)
	if err == nil && input.Reuse {
		input.Tree, err = gitOut(r.ctx, dir, "rev-parse", "--verify", "--end-of-options", commit+"^{tree}")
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

func (r *reviews) buildPack(cfg review.Config, ri runner.RunInfo, slot worktree.SlotInfo, dir, commit, goal string, st tower.Status, specDigest string, known bool) (review.Pack, error) {
	pack := review.Pack{Mode: review.Full}
	acceptance := st.Acceptance
	if !known {
		acceptance = ""
	}
	if known && st.Goal == ri.Goal && ri.Refresh != "" && !ri.Validation() && !ri.FullReview &&
		slot.Refresh == ri.Head && fullSHA.MatchString(slot.Refresh) {
		narrow, err := r.reviewedHead(ri, specDigest, st.SpecRevision)
		if err != nil {
			return pack, err
		}
		if narrow {
			// If the refresh cannot be shown safely and whole, review the full PR.
			pack, _ = review.BuildRefreshPack(r.ctx, dir, slot.Refresh, slot.BaseSHA, commit, goal, acceptance, cfg.SecurityPaths, cfg.ContextBytes)
		}
	}
	if pack.Mode != review.Refresh {
		full, err := review.BuildPack(r.ctx, dir, slot.BaseSHA, commit, goal, acceptance, cfg.SecurityPaths, cfg.ContextBytes)
		if err != nil {
			return review.Pack{Mode: review.Full}, err
		}
		pack = full
	}
	if cfg.Docs != nil {
		changed := pack.DocsChanges()
		if touched := cfg.Docs.Touched(changed); len(touched) > 0 {
			docs, err := review.BuildDocsPack(r.ctx, dir, slot.BaseSHA, commit, touched, changed, cfg.ContextBytes)
			if err != nil {
				return pack, err
			}
			pack.Docs = &docs
		}
	}
	return pack, nil
}

func (r *reviews) reviewedHead(ri runner.RunInfo, specDigest string, revision int64) (bool, error) {
	store := r.reviewer.Store
	pushed, err := runner.PushedRefreshHead(r.ctx, store, ri)
	if err != nil || !pushed {
		return false, err
	}
	c, ok, err := review.LatestForHead(r.ctx, store, ri.Org, ri.Project, ri.Flight, ri.Head, ri.Generation)
	if err != nil || !ok || !c.Passed() {
		return false, err
	}
	if c.Spec != "" {
		return c.Spec == specDigest, nil
	}
	// Before reviews recorded spec digests, the dispatch supplied the acceptance for the
	// lifetime of a Flight that was never respecified. The queued run records its goal.
	if c.Mode != "" || revision != 0 {
		return false, nil
	}
	previous, err := runner.ReadRun(r.ctx, store, c.Run)
	return err == nil && strings.TrimSpace(previous.Goal) != "" && previous.Goal == ri.Goal, err
}

func (r *reviews) wait() { r.wg.Wait() }

// errInvalidReview is a review request the daemon refuses.
var errInvalidReview = server.ReviewRefusal
