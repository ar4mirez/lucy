package daemon

import (
	"context"
	"fmt"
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

// MaxBenchRun is the most replays one bench.run queues across all cases and configurations.
const MaxBenchRun = 50

type benchJob struct {
	caseData      bench.Case
	configuration bench.Configuration
}

type benchJobKey struct {
	org, id       string
	configuration bench.Configuration
}

func (j benchJob) key() benchJobKey {
	return benchJobKey{j.caseData.Org, j.caseData.ID, j.configuration}
}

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
	queue     []benchJob
	replaying benchJobKey // kept until its replay is recorded
	afterRead func()      // in tests, called once Run has read the cases and their replays
	wg        sync.WaitGroup
}

// Run queues the due replays of the selected cases, using one limit across all
// configurations. A case and configuration already queued or under replay is not queued again.
func (b *benches) Run(ctx context.Context, org, class string, limit int, retryFailed bool, configs []bench.Configuration) (queued, waiting int, err error) {
	if err := bench.ValidateConfigurations(configs); err != nil {
		return 0, 0, err
	}
	if limit <= 0 || limit > MaxBenchRun {
		limit = MaxBenchRun
	}
	if len(configs) > limit {
		return 0, 0, fmt.Errorf("%w: limit must fit at least one replay per configuration", bench.ErrRefused)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	cases, err := bench.List(ctx, b.store, org)
	if err != nil {
		return 0, 0, err
	}
	var replays map[string]bench.Replayed
	var comparisons bench.ComparisonResults
	if len(configs) == 0 {
		replays, err = bench.Replays(ctx, b.store, org)
	} else {
		comparisons, err = bench.Comparisons(ctx, b.store, org)
	}
	if err != nil {
		return 0, 0, err
	}
	if b.afterRead != nil {
		b.afterRead()
	}
	queuedAlready := map[benchJobKey]bool{b.replaying: true}
	for _, job := range b.queue {
		queuedAlready[job.key()] = true
	}
	var jobs []benchJob
	matched := false
	reviewers := b.reviews.configSnapshot()
	for _, c := range cases {
		if class != "" && c.Class != class {
			continue
		}
		matched = true
		id := c.Org + "/" + c.ID
		if len(configs) == 0 {
			job := benchJob{caseData: c}
			r, ok := replays[id]
			if len(jobs) < limit && !queuedAlready[job.key()] && bench.Due(c, r, ok, retryFailed) {
				jobs = append(jobs, job)
			}
			continue
		}
		var group []benchJob
		for _, config := range configs {
			resolved, err := benchReviewer(reviewers, c, config)
			if err != nil {
				return 0, 0, fmt.Errorf("%w: %s", bench.ErrRefused, err)
			}
			job := benchJob{caseData: c, configuration: config}
			r, ok := comparisons[config][id]
			if !queuedAlready[job.key()] && bench.Due(c, r.Replayed, ok && r.Model == resolved.Model, retryFailed) {
				group = append(group, job)
			}
		}
		if len(jobs)+len(group) <= limit {
			jobs = append(jobs, group...)
		}
	}
	if !matched && len(configs) > 0 {
		return 0, 0, fmt.Errorf("%w: comparison selects no imported cases", bench.ErrRefused)
	}
	b.queue = append(b.queue, jobs...)
	queued = len(jobs)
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
		b.replaying = benchJobKey{}
		if len(b.queue) == 0 || b.ctx.Err() != nil {
			b.running, b.queue = false, nil
			b.mu.Unlock()
			return
		}
		job := b.queue[0]
		b.queue, b.replaying = b.queue[1:], job.key()
		b.mu.Unlock()
		r := b.replay(b.ctx, job)
		if b.ctx.Err() != nil {
			continue // the daemon is stopping: nothing about this case is recorded
		}
		var result eventstore.Payload = r.Replayed
		if r.Configuration != (bench.Configuration{}) {
			result = r
		}
		c := job.caseData
		if _, err := b.store.Append(b.ctx, bench.Stream(c.Org), eventstore.AnyVersion, "daemon", result); err != nil {
			b.log.Warn("a benchmark replay was not recorded", "org", c.Org, "case", c.ID, "err", err)
		}
	}
}

// replay replays one case: the review with the Runway's reviewer (the docs check among it) and the
// public-text lint of its commit messages, on lucy's bare clone at the case's commits. A replay
// that cannot run is a failed replay, which makes the case not comparable: transient when a later
// run may replay it (a spent budget, an unavailable gateway or model, a clone not ready yet),
// deterministic otherwise.
func (b *benches) replay(ctx context.Context, job benchJob) bench.Compared {
	c := job.caseData
	r := bench.Compared{Replayed: bench.Replayed{Case: c.ID, Digest: bench.ReplayDigest(c), Engine: bench.Engine},
		Configuration: job.configuration}
	fail := func(kind, why string) bench.Compared {
		r.Failure, r.Error = kind, capWhy(why)
		return r
	}
	cfg, err := benchReviewer(b.reviews.configSnapshot(), c, job.configuration)
	if err != nil {
		return fail(bench.Deterministic, err.Error())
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
	run := "bench/" + c.ID
	if key := job.configuration.Key(); key != "" {
		run += "/" + key
	}
	done, err := b.reviews.reviewer.Review(ctx, cfg, run, c.Head, pack, ImplementerFamily)
	if err != nil {
		return fail(bench.Deterministic, "the review was not recorded: "+err.Error())
	}
	r.CostTokens = done.Tokens
	if done.Error != "" {
		kind := bench.Deterministic
		if done.Failure == review.FailBudget || done.Failure == review.FailUnavailable {
			kind = bench.Transient
		}
		return fail(kind, "the review could not run: "+done.Error)
	}
	if _, seq, ok, err := review.LatestSeq(ctx, b.store, c.Org, run, c.Head); err == nil && ok {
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

// benchReviewer inherits the case Runway's route, budget, security lens, context cap and
// docs check. A different family must have an unambiguous model in an admitted reviewer
// binding for the same org and route.
func benchReviewer(configs map[string]review.Config, c bench.Case, variant bench.Configuration) (review.Config, error) {
	cfg, ok := configs[c.Org+"/"+c.Runway]
	if !ok {
		if variant == (bench.Configuration{}) {
			return review.Config{}, fmt.Errorf("the Runway has no lucy-review binding")
		}
		return review.Config{}, fmt.Errorf("Runway %s/%s has no lucy-review binding", c.Org, c.Runway)
	}
	if variant == (bench.Configuration{}) || cfg.Family == variant.ModelFamily {
		return cfg, nil
	}
	var model string
	for _, other := range configs {
		if other.Org != cfg.Org || other.Route != cfg.Route || other.Family != variant.ModelFamily {
			continue
		}
		if model != "" && model != other.Model {
			return review.Config{}, fmt.Errorf("configuration %q names an ambiguous model family on the reviewer route for %s/%s", variant.Name, c.Org, c.Runway)
		}
		model = other.Model
	}
	if model == "" {
		return review.Config{}, fmt.Errorf("configuration %q names a model family that the reviewer route for %s/%s does not serve", variant.Name, c.Org, c.Runway)
	}
	cfg.Model, cfg.Family = model, variant.ModelFamily
	return cfg, nil
}
