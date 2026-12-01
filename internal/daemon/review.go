package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"sync"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/review"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/server"
	"github.com/ar4mirez/lucy/internal/spec"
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
	acceptance func(flight string) string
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
	r.running[key] = true
	r.mu.Unlock()
	acceptance := ""
	if r.acceptance != nil {
		acceptance = r.acceptance(ri.Flight)
	}
	r.wg.Go(func() {
		defer func() {
			r.mu.Lock()
			delete(r.running, key)
			r.mu.Unlock()
		}()
		pack, err := review.BuildPack(r.ctx, dir, slot.BaseSHA, commit, ri.Goal, acceptance, cfg.SecurityPaths, cfg.ContextBytes)
		if err == nil && cfg.Docs != nil {
			if touched := cfg.Docs.Touched(pack.Changed); len(touched) > 0 {
				var dp review.DocsPack
				if dp, err = review.BuildDocsPack(r.ctx, dir, slot.BaseSHA, commit, touched, pack.Changed, cfg.ContextBytes); err == nil {
					pack.Docs = &dp
				}
			}
		}
		if err != nil {
			c := review.Completed{Run: ri.Run, Commit: commit, Model: cfg.Model, Family: cfg.Family, Error: "the context could not be built: " + err.Error()}
			if _, aerr := r.reviewer.Store.Append(r.ctx, review.Stream(ri.Org), eventstore.AnyVersion, "daemon", c); aerr != nil {
				r.log.Warn("a failed review was not recorded", "run", ri.Run, "err", aerr)
			}
			return
		}
		if _, err := r.reviewer.Review(r.ctx, cfg, ri.Run, commit, pack, ImplementerFamily); err != nil {
			r.log.Warn("a review was not recorded", "run", ri.Run, "err", err)
		}
	})
	return "running", review.Completed{}, nil
}

func (r *reviews) wait() { r.wg.Wait() }

// errInvalidReview is a review request the daemon refuses.
var errInvalidReview = server.ReviewRefusal
