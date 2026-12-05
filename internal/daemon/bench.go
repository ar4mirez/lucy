package daemon

import (
	"context"
	"log/slog"
	"sync"

	"github.com/ar4mirez/lucy/internal/bench"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/publictext"
	"github.com/ar4mirez/lucy/internal/review"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// benchGoal is the fallback when a case has no goal of its own.
const benchGoal = "A past pull request, replayed for lucy's validation benchmark: review the change as it is."

// MaxBenchRun is the most cases one bench.run replays.
const MaxBenchRun = 50

// benches replays the validation benchmark's cases through lucy's own pipeline (LUCY-VAL-008), one
// at a time, in the background: a model call outlasts an API call. A replay reads only lucy's own
// bare clone of the Runway's repository: it never fetches, pushes, opens a pull request or touches
// a working copy.
type benches struct {
	ctx       context.Context // the daemon's: its end stops every replay
	store     *eventstore.Store
	worktrees *worktree.Source
	reviews   *reviews
	public    func(org string) publictext.Org
	log       *slog.Logger

	mu        sync.Mutex
	running   bool
	queue     []bench.Case
	replaying string // the case under replay, "org/case", until its replay is recorded
	afterRead func() // in tests, called once Run has read the cases and their replays
	wg        sync.WaitGroup
}

// Run queues, for replay, up to limit of the cases (of org and class, when set) that this engine has
// not replayed in their current contents, or whose replay failed transiently (or at all, when
// retryFailed), and starts replaying them unless a run is going on. A case queued or under replay
// is not queued again. It returns how many it queued and how many are still waiting, the queued
// ones included.
func (b *benches) Run(ctx context.Context, org, class string, limit int, retryFailed bool) (queued, waiting int, err error) {
	if limit <= 0 || limit > MaxBenchRun {
		limit = MaxBenchRun
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	cases, err := bench.List(ctx, b.store, org)
	if err != nil {
		return 0, 0, err
	}
	replays, err := bench.Replays(ctx, b.store, org)
	if err != nil {
		return 0, 0, err
	}
	if b.afterRead != nil {
		b.afterRead()
	}
	queuedAlready := map[string]bool{b.replaying: true}
	for _, c := range b.queue {
		queuedAlready[c.Org+"/"+c.ID] = true
	}
	for _, c := range cases {
		r, ok := replays[c.Org+"/"+c.ID]
		if class != "" && c.Class != class || !bench.Due(c, r, ok, retryFailed) || queuedAlready[c.Org+"/"+c.ID] || queued == limit {
			continue
		}
		b.queue = append(b.queue, c)
		queued++
	}
	waiting = len(b.queue)
	if !b.running && len(b.queue) > 0 {
		b.running = true
		b.wg.Go(b.drain)
	}
	return queued, waiting, nil
}

// Busy reports whether a run is replaying cases, and how many wait.
func (b *benches) Busy() (bool, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.running, len(b.queue)
}

func (b *benches) drain() {
	for {
		b.mu.Lock()
		b.replaying = ""
		if len(b.queue) == 0 || b.ctx.Err() != nil {
			b.running, b.queue = false, nil
			b.mu.Unlock()
			return
		}
		c := b.queue[0]
		b.queue, b.replaying = b.queue[1:], c.Org+"/"+c.ID
		b.mu.Unlock()
		r := b.replay(b.ctx, c)
		if b.ctx.Err() != nil {
			continue // the daemon is stopping: nothing about this case is recorded
		}
		if _, err := b.store.Append(b.ctx, bench.Stream(c.Org), eventstore.AnyVersion, "daemon", r); err != nil {
			b.log.Warn("a benchmark replay was not recorded", "org", c.Org, "case", c.ID, "err", err)
		}
	}
}

// replay replays one case: the review with the Runway's reviewer (the docs check among it) and the
// public-text lint of its commit messages, on lucy's bare clone at the case's commits. A replay
// that cannot run is a failed replay, which makes the case not comparable: transient when a later
// run may replay it (a spent budget, an unavailable gateway or model, a clone not ready yet),
// deterministic otherwise.
func (b *benches) replay(ctx context.Context, c bench.Case) bench.Replayed {
	r := bench.Replayed{Case: c.ID, Digest: bench.ReplayDigest(c), Engine: bench.Engine}
	fail := func(kind, why string) bench.Replayed {
		r.Failure, r.Error = kind, capWhy(why)
		return r
	}
	cfg, ok := b.reviews.config(c.Org, c.Runway)
	if !ok {
		return fail(bench.Deterministic, "the Runway has no lucy-review binding")
	}
	r.Model, r.SameFamily = cfg.Model, cfg.Family == ImplementerFamily
	dir, ok := b.worktrees.GitDir(c.Org, c.Runway)
	if !ok {
		return fail(bench.Transient, "the Runway has no clone of its repository")
	}
	for _, commit := range []string{c.Base, c.Head} {
		if err := benchCommits(b.worktrees)(ctx, c.Org, c.Runway, commit); err != nil {
			return fail(bench.Deterministic, err.Error())
		}
	}
	goal := c.Goal
	if goal == "" {
		goal = benchGoal
	}
	pack, err := review.BuildPack(ctx, dir, c.Base, c.Head, goal, c.Acceptance, cfg.SecurityPaths, cfg.ContextBytes)
	if err == nil && cfg.Docs != nil {
		if touched := cfg.Docs.Touched(pack.Changed); len(touched) > 0 {
			var dp review.DocsPack
			if dp, err = review.BuildDocsPack(ctx, dir, c.Base, c.Head, touched, pack.Changed, cfg.ContextBytes); err == nil {
				pack.Docs = &dp
			}
		}
	}
	if err != nil {
		return fail(bench.Deterministic, "the context could not be built: "+err.Error())
	}
	done, err := b.reviews.reviewer.Review(ctx, cfg, "bench/"+c.ID, c.Head, pack, ImplementerFamily)
	if err != nil {
		return fail(bench.Deterministic, "the review was not recorded: "+err.Error())
	}
	if done.Error != "" {
		kind := bench.Deterministic
		if done.Failure == review.FailBudget || done.Failure == review.FailUnavailable {
			kind = bench.Transient
		}
		return fail(kind, "the review could not run: "+done.Error)
	}
	if _, seq, ok, err := review.LatestSeq(ctx, b.store, c.Org, "bench/"+c.ID, c.Head); err == nil && ok {
		r.ReviewSeq = seq
	}
	for _, f := range done.Findings {
		r.Findings = append(r.Findings, bench.Finding{Severity: f.Severity, File: f.File, Line: f.Line, Title: f.Title})
	}
	var org publictext.Org
	if b.public != nil {
		org = b.public(c.Org)
	}
	lint, err := lintCommits(ctx, dir, c.Base, c.Head, org)
	if err != nil {
		return fail(bench.Deterministic, "the commit messages could not be read")
	}
	for _, f := range lint {
		r.PublicText = append(r.PublicText, f.String())
	}
	return r
}

func (b *benches) wait() { b.wg.Wait() }
