package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/review"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/sim"
	"github.com/ar4mirez/lucy/internal/tower"
	"github.com/ar4mirez/lucy/internal/worktree"
)

const (
	noReviewFindings = `{"findings":[]}`
	refreshBlocker   = `{"findings":[{"severity":"blocker","file":"conflict.txt","line":1,"title":"Invalid resolution","detail":"The integration dropped the incoming base rules and the prior PR behavior."}]}`
)

type refreshReviewFixture struct {
	*testing.T
	reviews *reviews
	model   *fakeReviewModel
	cfg     review.Config
	status  tower.Status
	run     runner.RunInfo
	slot    worktree.SlotInfo
	dir     string
	oldBase string
	commit  string
}

func newRefreshReviewFixture(t *testing.T) refreshReviewFixture {
	t.Helper()
	ctx := context.Background()
	clock := sim.NewClock(sim.Epoch)
	reg, err := Registry()
	if err != nil {
		t.Fatal(err)
	}
	store, err := eventstore.Open(ctx, filepath.Join(t.TempDir(), "lucy", "lucy.db"),
		eventstore.Options{Registry: reg, Projectors: Projectors(), Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	model := &fakeReviewModel{reply: noReviewFindings}
	srv := httptest.NewServer(model)
	t.Cleanup(srv.Close)
	revs := &reviews{ctx: ctx, reviewer: &review.Reviewer{Store: store, Now: clock.Now,
		Issuer:    &capability.Issuer{Store: store, Leases: runner.NewBroker(store, nil)},
		Transport: func(string) http.RoundTripper { return toServer{srv.URL} }}}

	f := refreshReviewFixture{T: t, reviews: revs, model: model, dir: t.TempDir(),
		cfg:    review.Config{Org: "acme", Runway: "web", Model: "review-test", Family: "openai", Route: "models", DailyTokens: 20000, ContextBytes: 20000},
		status: tower.Status{Org: "acme", Project: "web", Goal: "implement sign-in", Acceptance: "the prior sign-in requirement passes"}}
	f.git("init", "--quiet", "--initial-branch=main")
	f.oldBase = f.addCommit("conflict.txt", "initial behavior\n", "initial base")
	f.git("checkout", "--quiet", "-b", "pr")
	f.addCommit("auth.go", "package auth\n// previously reviewed PR context\n", "implement sign-in")
	head := f.addCommit("conflict.txt", "previous PR behavior\n", "flight rules")
	f.git("checkout", "--quiet", "main")
	f.addCommit("base-only.txt", "independent base change\n", "advance unrelated base")
	base := f.addCommit("conflict.txt", "incoming base rules\n", "base rules")
	f.git("checkout", "--quiet", "pr")

	// Record a bad two-parent merge without depending on Git's conflict-marker formatting.
	f.addCommit("conflict.txt", "incorrect conflict resolution\n", "candidate resolution")
	f.write("merge-extra.txt", "slipped into the merge\n")
	f.git("add", "merge-extra.txt")
	tree := f.git("write-tree")
	merge := f.git("commit-tree", tree, "-p", head, "-p", base, "-m", "merge main")
	f.git("reset", "--hard", merge)
	f.commit = f.addCommit("fix.txt", "follow-up fix\n", "fix after merge")

	f.run = runner.RunInfo{Task: runner.Task{Run: "f1#2", Org: "acme", Project: "web", Flight: "f1", Generation: 2,
		Goal: f.status.Goal, Head: head, Refresh: "lucy/f1-1", PullRequest: 1, Base: "main"}, QueuedSeq: 10}
	f.slot = worktree.SlotInfo{Path: f.dir, BaseSHA: base, Refresh: head}
	return f
}

func (f refreshReviewFixture) git(args ...string) string {
	f.Helper()
	return gitRun(f.T, f.dir, args...)
}

func (f refreshReviewFixture) write(path, body string) {
	f.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, path), []byte(body), 0o600); err != nil {
		f.Fatal(err)
	}
}

func (f refreshReviewFixture) addCommit(path, body, message string) string {
	f.Helper()
	f.write(path, body)
	f.git("add", path)
	f.git("commit", "--quiet", "-m", message)
	return f.git("rev-parse", "HEAD")
}

func (f refreshReviewFixture) recordPriorPush(outcome string) {
	f.Helper()
	ctx, store := f.reviews.ctx, f.reviews.reviewer.Store
	const prior = "f1#1"
	stream := runner.Stream(f.run.Org, prior)
	if err := runner.NewBroker(store, nil).Submit(ctx, runner.Task{Run: prior, Org: f.run.Org, Project: f.run.Project,
		Flight: f.run.Flight, Generation: 1, Goal: f.status.Goal, Base: f.run.Base}); err != nil {
		f.Fatal(err)
	}
	events, err := store.Append(ctx, stream, 1, "daemon",
		runner.Leased{Runner: "acme-host-1", Placement: runner.PlacementHost, ExpiresAt: sim.Epoch.AddDate(0, 0, 1)})
	if err != nil {
		f.Fatal(err)
	}
	fence := events[0].Seq
	if outcome != "missing" {
		c := review.Completed{Run: prior, Commit: f.run.Head, Model: f.cfg.Model, Family: f.cfg.Family, Mode: review.Full,
			Spec: review.SpecDigest(f.status.Goal, f.status.Acceptance, f.status.SpecRevision)}
		switch outcome {
		case "blocked":
			c.Blockers = 1
		case "failed":
			c.Error = "review unavailable"
		case "no digest":
			c.Mode, c.Spec = "", ""
		}
		if _, err := store.Append(ctx, review.Stream(f.run.Org), eventstore.AnyVersion, "daemon", c); err != nil {
			f.Fatal(err)
		}
	}
	if _, err := store.Append(ctx, stream, 2, "daemon",
		runner.PushCleared{Fence: fence, Commit: f.run.Head, Branch: f.run.Refresh, DecisionSeq: fence},
		runner.Finished{Fence: fence, Outcome: runner.OutcomeDone, Pushed: true}); err != nil {
		f.Fatal(err)
	}
}

func (f refreshReviewFixture) review() (review.Completed, int64) {
	f.Helper()
	if err := f.reviews.runReview(f.cfg, f.run, f.slot, f.dir, f.commit, f.status, true); err != nil {
		f.Fatal(err)
	}
	c, seq, ok, err := review.LatestSeq(f.reviews.ctx, f.reviews.reviewer.Store, f.run.Org, f.run.Run, f.commit)
	if !ok || err != nil {
		f.Fatalf("review missing: %+v, %v", c, err)
	}
	return c, seq
}

// submit queues task as the Tower does and returns the run as the daemon's review reads it.
func (f refreshReviewFixture) submit(task runner.Task) runner.RunInfo {
	f.Helper()
	broker := runner.NewBroker(f.reviews.reviewer.Store, nil)
	if err := broker.Submit(f.reviews.ctx, task); err != nil {
		f.Fatal(err)
	}
	ri, err := broker.Run(f.reviews.ctx, task.Run)
	if err != nil {
		f.Fatal(err)
	}
	return ri
}

// reviewHead reviews the refresh's starting head as ri, recording the verdict the daemon would.
func (f refreshReviewFixture) reviewHead(ri runner.RunInfo) review.Completed {
	f.Helper()
	f.run, f.commit = ri, f.slot.Refresh
	f.slot.BaseSHA, f.slot.Refresh = f.oldBase, ""
	c, _ := f.review()
	return c
}

func (f refreshReviewFixture) reply(text string) {
	f.model.mu.Lock()
	defer f.model.mu.Unlock()
	f.model.reply = text
}

func (f refreshReviewFixture) calls() int {
	f.model.mu.Lock()
	defer f.model.mu.Unlock()
	return f.model.calls
}

func (f refreshReviewFixture) prompt() (system, user string) {
	f.Helper()
	f.model.mu.Lock()
	defer f.model.mu.Unlock()
	var p struct {
		System   string
		Messages []struct{ Content string }
	}
	if err := json.Unmarshal([]byte(f.model.last), &p); err != nil || len(p.Messages) != 1 {
		f.Fatalf("review prompt: %+v, %v", p, err)
	}
	return p.System, p.Messages[0].Content
}

func TestRefreshReviewsTheIntegrationOfAnAlreadyReviewedHead(t *testing.T) {
	f := newRefreshReviewFixture(t)
	f.recordPriorPush("passed")
	f.reply(refreshBlocker)
	c, _ := f.review()
	system, user := f.prompt()
	if c.Mode != review.Refresh || !c.Security || c.Blockers != 1 {
		t.Fatalf("want a security-lensed refresh review with the model's blocker, got %+v", c)
	}
	for _, want := range []string{"acceptance test are context", "Do not re-evaluate", "Only report defects introduced", "security-sensitive paths"} {
		if !strings.Contains(system, want) {
			t.Errorf("system prompt lacks %q", want)
		}
	}
	for _, want := range []string{f.status.Acceptance, "-previous PR behavior", "-incoming base rules",
		"+incorrect conflict resolution", "+slipped into the merge", "+follow-up fix", "previously reviewed PR context"} {
		if !strings.Contains(user, want) {
			t.Errorf("review did not see %q", want)
		}
	}
	for _, section := range strings.Split(user, "\n\n=== ") {
		content, _, _ := strings.Cut(section, "\n=== end of ")
		if strings.Contains(content, "refresh result against") && strings.Contains(content, "+independent base change") {
			t.Fatal("an unchanged base addition was presented as a refresh edit")
		}
	}
	if !strings.Contains(user, "incoming base changes for context") {
		t.Fatal("base edits should be visible as context for clashes with the previous PR")
	}
}

func TestRefreshUsesFullReviewWithoutAnUnchangedPassedHead(t *testing.T) {
	for _, tc := range []struct {
		name, prior string
		change      func(*refreshReviewFixture)
	}{
		{name: "no record", prior: "missing"},
		{name: "failed", prior: "failed"},
		{name: "blocked", prior: "blocked"},
		{name: "passed without a spec digest", prior: "no digest"},
		{name: "outside push", prior: "passed", change: func(f *refreshReviewFixture) {
			f.run.Head, f.slot.Refresh = f.oldBase, f.oldBase
		}},
		{name: "respecified back to original wording", prior: "passed", change: func(f *refreshReviewFixture) {
			f.status.SpecRevision++
		}},
		{name: "new acceptance", prior: "passed", change: func(f *refreshReviewFixture) {
			f.status.Acceptance = "a different requirement"
			f.status.SpecRevision++
		}},
		{name: "validation of an unproven head", prior: "passed", change: func(f *refreshReviewFixture) {
			f.run.Delivery, f.run.Refresh, f.slot.Refresh = tower.DeliveryValidate, "", ""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRefreshReviewFixture(t)
			f.recordPriorPush(tc.prior)
			if tc.change != nil {
				tc.change(&f)
			}
			c, _ := f.review()
			system, user := f.prompt()
			if !c.Passed() || c.Mode != review.Full || !strings.Contains(system, "Judge the change against") ||
				!strings.Contains(user, f.status.Acceptance) {
				t.Fatalf("expected full review of the current acceptance: %+v, %s", c, system)
			}
		})
	}
}

// The run record caps its goal, so the spec a review is about comes from the Flight.
func TestRefreshOfAFlightWithALongGoalReviewsOnlyTheRefresh(t *testing.T) {
	const ending = "and keep the session across restarts"
	for _, reproved := range []bool{false, true} {
		t.Run(fmt.Sprintf("reproved=%t", reproved), func(t *testing.T) {
			f := newRefreshReviewFixture(t)
			f.status.Goal = strings.Repeat("sign-in detail ", 150) + ending
			f.recordPriorPush("missing")
			task := f.run.Task
			task.Goal = f.status.Goal
			var prior runner.RunInfo
			if reproved {
				validation := task
				validation.Goal, validation.Delivery, validation.Refresh = "validate the head of pull request #1", tower.DeliveryValidate, ""
				prior = f.submit(validation)
				task.Run, task.Generation = "f1#3", 3
			} else {
				var err error
				if prior, err = runner.NewBroker(f.reviews.reviewer.Store, nil).Run(f.reviews.ctx, "f1#1"); err != nil {
					t.Fatal(err)
				}
			}
			if c := f.reviewHead(prior); !c.Passed() || c.Mode != review.Full {
				t.Fatalf("the head's own review: %+v", c)
			}
			if _, user := f.prompt(); !strings.Contains(user, ending) {
				t.Error("the head was reviewed against part of the goal")
			}
			f.run = f.submit(task)
			c, _ := f.review()
			if _, user := f.prompt(); !c.Passed() || c.Mode != review.Refresh || !strings.Contains(user, ending) {
				t.Fatalf("want a refresh review with the whole goal as context, got %+v", c)
			}
		})
	}
}

// A Pilot keeps the goal it started with, so the review of what it pushes after a respecification
// does not show that the head meets the new goal.
func TestRefreshAfterARespecificationDuringTheRunUsesFullReview(t *testing.T) {
	f := newRefreshReviewFixture(t)
	f.recordPriorPush("missing")
	prior, err := runner.NewBroker(f.reviews.reviewer.Store, nil).Run(f.reviews.ctx, "f1#1")
	if err != nil {
		t.Fatal(err)
	}
	f.status.Goal, f.status.SpecRevision = "implement single sign-on", prior.QueuedSeq+1
	if c := f.reviewHead(prior); !c.Passed() {
		t.Fatalf("the head's own review: %+v", c)
	}
	if _, user := f.prompt(); !strings.Contains(user, prior.Goal) || strings.Contains(user, f.status.Goal) {
		t.Error("the run was not reviewed against the goal it started with")
	}
	f.run.Goal, f.run.QueuedSeq = f.status.Goal, f.status.SpecRevision+1
	c, _ := f.review()
	if _, user := f.prompt(); c.Mode != review.Full || !strings.Contains(user, f.status.Goal) {
		t.Fatalf("want a full review against the new goal, got %+v", c)
	}
}

func TestRefreshReusesCompletedBlockersForIdenticalCode(t *testing.T) {
	f := newRefreshReviewFixture(t)
	f.recordPriorPush("passed")
	f.reply(refreshBlocker)
	initial, seq := f.review()
	if initial.Mode != review.Refresh || initial.Blockers != 1 || initial.ReusedFrom != 0 {
		t.Fatalf("first review: %+v", initial)
	}

	// Rebuild the index from the log, then retry with a different commit ID for the same tree.
	store := f.reviews.reviewer.Store
	if err := store.Rebuild(f.reviews.ctx, (review.Projector{}).Name()); err != nil {
		t.Fatal(err)
	}
	f.run.Run, f.run.Generation = "f1#3", 3
	f.commit = f.git("commit-tree", f.commit+"^{tree}", "-p", f.run.Head, "-p", f.slot.BaseSHA, "-m", "retry")
	f.cfg.DailyTokens *= 2 // the owner raises the budget: the code and its reviewer are the same
	f.reply(noReviewFindings)
	cached, _ := f.review()
	if cached.Passed() || cached.ReusedFrom != seq || cached.Blockers != 1 || len(cached.Findings) != 1 ||
		cached.Findings[0] != initial.Findings[0] || f.calls() != 1 {
		t.Fatalf("retry should reuse the recorded blocker from %d, got %+v (%d calls)", seq, cached, f.calls())
	}

	f.run.Run, f.run.Generation, f.run.FullReview = "f1#4", 4, true
	fresh, _ := f.review()
	if fresh.Mode != review.Full || !fresh.Passed() || fresh.ReusedFrom != 0 || f.calls() != 2 {
		t.Fatalf("owner-requested full review should call the model again, got %+v (%d calls)", fresh, f.calls())
	}
	f.run.Run, f.run.Generation = "f1#5", 5
	fresh, _ = f.review()
	if fresh.Mode != review.Full || !fresh.Passed() || fresh.ReusedFrom != 0 || f.calls() != 3 {
		t.Fatalf("full review should bypass reuse even with a completed full result, got %+v (%d calls)", fresh, f.calls())
	}

	f.run.Run, f.run.Generation, f.run.FullReview = "f1#6", 6, false
	f.cfg.Model = "other-model"
	changed, _ := f.review()
	if changed.Mode != review.Refresh || !changed.Passed() || changed.ReusedFrom != 0 || f.calls() != 4 {
		t.Fatalf("a changed reviewer should produce a fresh verdict, got %+v (%d calls)", changed, f.calls())
	}
}

func TestRefreshRetriesAFailedReview(t *testing.T) {
	f := newRefreshReviewFixture(t)
	f.recordPriorPush("passed")
	f.reply("invalid model response")
	failed, _ := f.review()
	if failed.Error == "" {
		t.Fatal("invalid replies should fail review")
	}
	f.run.Run, f.run.Generation = "f1#3", 3
	f.reply(noReviewFindings)
	retried, _ := f.review()
	if !retried.Passed() || retried.ReusedFrom != 0 || f.calls() != 3 {
		t.Fatalf("failure was reused: %+v (%d calls)", retried, f.calls())
	}
}

// Both runs use full mode because the starting head has no review. The owner's flag must still
// bypass the previous result even though the candidate and mode match.
func TestOwnerFullReviewBypassesAnIdenticalFullVerdict(t *testing.T) {
	f := newRefreshReviewFixture(t)
	f.recordPriorPush("missing")
	f.reply(refreshBlocker)
	prior, _ := f.review()
	if prior.Mode != review.Full || prior.Blockers != 1 {
		t.Fatalf("prior full verdict: %+v", prior)
	}
	f.run.Run, f.run.Generation, f.run.FullReview = "f1#3", 3, true
	f.reply(noReviewFindings)
	fresh, _ := f.review()
	if fresh.Mode != review.Full || !fresh.Passed() || fresh.ReusedFrom != 0 || f.calls() != 2 {
		t.Fatalf("fresh full review should bypass the matching blocker, got %+v (%d calls)", fresh, f.calls())
	}
}

func TestRefreshUsesTheLatestReviewOfTheStartingHead(t *testing.T) {
	f := newRefreshReviewFixture(t)
	f.recordPriorPush("passed")
	ctx, store := f.reviews.ctx, f.reviews.reviewer.Store
	if err := runner.NewBroker(store, nil).Submit(ctx, runner.Task{Run: f.run.Run, Org: f.run.Org,
		Project: f.run.Project, Flight: f.run.Flight, Generation: f.run.Generation, Goal: f.run.Goal, Base: f.run.Base,
		Delivery: tower.DeliveryValidate, Head: f.run.Head, PullRequest: f.run.PullRequest, FullReview: true}); err != nil {
		t.Fatal(err)
	}
	latest := review.Completed{Run: f.run.Run, Commit: f.run.Head, Mode: review.Full, Blockers: 1,
		Spec: review.SpecDigest(f.status.Goal, f.status.Acceptance, f.status.SpecRevision)}
	if _, err := store.Append(ctx, review.Stream(f.run.Org), eventstore.AnyVersion, "daemon", latest); err != nil {
		t.Fatal(err)
	}
	f.run.Run, f.run.Generation = "f1#3", 3
	full, _ := f.review()
	if full.Mode != review.Full {
		t.Fatalf("a later blocked review of the previously passed head requires full scope: %+v", full)
	}
}

// What the refresh changed is never shown in part: when it does not fit the context cap, the full
// pull request is reviewed.
func TestRefreshTooLargeToShowWholeUsesFullReview(t *testing.T) {
	f := newRefreshReviewFixture(t)
	f.recordPriorPush("passed")
	f.commit = f.addCommit("large-fix.txt", strings.Repeat("a follow-up line\n", 1500), "large fix")
	c, _ := f.review()
	if c.Mode != review.Full || !c.Passed() {
		t.Fatalf("a refresh that does not fit whole should get a full review: %+v", c)
	}
	f.run.Run, f.run.Generation = "f1#3", 3
	f.cfg.ContextBytes = 100_000
	c, _ = f.review()
	if c.Mode != review.Refresh || !c.Passed() {
		t.Fatalf("the same refresh should be reviewed as one once it fits: %+v", c)
	}
}

// The refresh's own changes take the context they need, and the diffs shown for context are trimmed.
func TestRefreshChangesTakeRoomBeforeTheContext(t *testing.T) {
	f := newRefreshReviewFixture(t)
	f.recordPriorPush("passed")
	f.git("checkout", "--quiet", "main")
	f.slot.BaseSHA = f.addCommit("large-base.txt", strings.Repeat("a base line\n", 2000), "large base change")
	f.git("checkout", "--quiet", "pr")
	f.git("merge", "--quiet", "--no-edit", "main")
	fix := strings.Repeat("a follow-up line\n", 350)
	if len(fix) <= f.cfg.ContextBytes/4 {
		t.Fatal("the fix should be over a quarter of the context cap")
	}
	f.commit = f.addCommit("large-fix.txt", fix, "large fix")
	c, _ := f.review()
	_, user := f.prompt()
	if c.Mode != review.Refresh || !c.Passed() || len(user) > f.cfg.ContextBytes {
		t.Fatalf("want a refresh review within the cap, got %d bytes, %+v", len(user), c)
	}
	if got := strings.Count(user, "+a follow-up line\n"); got != 700 {
		t.Errorf("want both comparisons to hold all 350 lines of the fix, got %d lines", got)
	}
	if !strings.Contains(user, "omitted: part or all of the diff of large-base.txt in the incoming base changes for context (the context cap was reached)") {
		t.Error("the trimmed context diff is not named")
	}
}

func TestValidationReusesTheVerdictOfTheSameHead(t *testing.T) {
	f := newRefreshReviewFixture(t)
	f.run.Delivery, f.run.Refresh, f.slot.Refresh = tower.DeliveryValidate, "", ""
	f.run.Goal = "validate the head of pull request #1"
	f.reply(refreshBlocker)
	initial, seq := f.review()
	f.run.Run, f.run.Generation = "f1#3", 3
	f.reply(noReviewFindings)
	again, _ := f.review()
	if initial.Mode != review.Full || again.Passed() || again.ReusedFrom != seq || f.calls() != 1 {
		t.Fatalf("a second validation of the head should reuse %d, got %+v (%d calls)", seq, again, f.calls())
	}
	f.run.Run, f.run.Generation, f.run.FullReview = "f1#4", 4, true
	fresh, _ := f.review()
	if !fresh.Passed() || fresh.ReusedFrom != 0 || f.calls() != 2 {
		t.Fatalf("a requested full review should run again, got %+v (%d calls)", fresh, f.calls())
	}
}

// A head pushed outside lucy counts as reviewed once lucy's own validation of it passed.
func TestRefreshOfAnOutsideHeadLucyReviewedIsNarrow(t *testing.T) {
	f := newRefreshReviewFixture(t)
	refresh := f.run
	refresh.Run, refresh.Generation = "f1#3", 3
	validation := f.run.Task
	validation.Goal, validation.Delivery, validation.Refresh = "validate the head of pull request #1", tower.DeliveryValidate, ""
	if c := f.reviewHead(f.submit(validation)); !c.Passed() || c.Mode != review.Full {
		t.Fatalf("the outside head's own review: %+v", c)
	}
	f.run = refresh
	if c, _ := f.review(); !c.Passed() || c.Mode != review.Refresh {
		t.Fatalf("want a refresh review, got %+v", c)
	}
}

func TestRequestedFullVerdictReplacesTheRecordedOne(t *testing.T) {
	for _, tc := range []struct {
		name  string
		prior string // the starting head's review
		setup func(*refreshReviewFixture)
		mode  review.Mode // of the first plain review
	}{
		{name: "validation", prior: "missing", mode: review.Full, setup: func(f *refreshReviewFixture) {
			f.run.Delivery, f.run.Refresh, f.slot.Refresh = tower.DeliveryValidate, "", ""
		}},
		{name: "refresh in full", prior: "missing", mode: review.Full},
		{name: "narrow refresh", prior: "passed", mode: review.Refresh},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRefreshReviewFixture(t)
			f.recordPriorPush(tc.prior)
			if tc.setup != nil {
				tc.setup(&f)
			}
			next := func(full bool, reply string) (review.Completed, int64) {
				f.run.Generation++
				f.run.Run, f.run.FullReview = fmt.Sprintf("f1#%d", f.run.Generation), full
				f.reply(reply)
				return f.review()
			}
			if c, _ := next(false, noReviewFindings); !c.Passed() || c.Mode != tc.mode {
				t.Fatalf("first plain review: %+v", c)
			}
			blocked, seq := next(true, refreshBlocker)
			if blocked.Passed() || blocked.Mode != review.Full || blocked.ReusedFrom != 0 {
				t.Fatalf("requested review: %+v", blocked)
			}
			if c, _ := next(true, "invalid model response"); c.Error == "" {
				t.Fatalf("invalid replies should fail the review: %+v", c)
			}
			for _, replayed := range []bool{false, true} {
				if replayed {
					if err := f.reviews.reviewer.Store.Rebuild(f.reviews.ctx, (review.Projector{}).Name()); err != nil {
						t.Fatal(err)
					}
				}
				if c, _ := next(false, noReviewFindings); c.Passed() || c.Blockers != 1 || c.ReusedFrom != seq {
					t.Fatalf("replayed=%t: want the requested blocker from %d, got %+v", replayed, seq, c)
				}
			}
			_, seq = next(true, noReviewFindings)
			if c, _ := next(false, refreshBlocker); !c.Passed() || c.ReusedFrom != seq {
				t.Fatalf("want the newer requested pass from %d, got %+v", seq, c)
			}
		})
	}
}

func TestRefreshDocsCheckCoversOnlyWhatTheRefreshChanged(t *testing.T) {
	for _, tc := range []struct {
		name, prior, code, doc string
		keepBase               bool   // the candidate takes the base's own addition as it is
		want                   string // in the docs prompt; empty when the docs model is not asked
	}{
		{name: "surface of the reviewed PR", prior: "passed", code: "auth.go", doc: "guide.md"},
		{name: "surface the base changed", prior: "passed", code: "base-only.txt", doc: "guide.md", keepBase: true},
		{name: "resolved conflict in the code", prior: "passed", code: "conflict.txt", doc: "guide.md", want: "+incorrect conflict resolution"},
		{name: "follow-up edit of the document", prior: "passed", code: "auth.go", doc: "fix.txt", want: "+follow-up fix"},
		{name: "lost base change", prior: "passed", code: "base-only.txt", doc: "guide.md", want: "-independent base change"},
		{name: "full review", prior: "missing", code: "auth.go", doc: "guide.md", want: "+package auth"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRefreshReviewFixture(t)
			f.recordPriorPush(tc.prior)
			f.cfg.Docs = &review.Docs{Model: "docs-test", Surfaces: []review.Surface{
				{Name: "guide", Paths: []string{tc.code}, Docs: []string{tc.doc}, Enforcement: review.Hard}}}
			f.model.docsReply = fmt.Sprintf(`{"stale":[{"surface":"guide","doc":%q,"section":"Use","why":"It is wrong."}]}`, tc.doc)
			if tc.keepBase {
				f.commit = f.addCommit("base-only.txt", "independent base change\n", "keep the base's addition")
			}
			c, _ := f.review()
			if c.Error != "" || (c.Mode == review.Refresh) != (tc.prior == "passed") {
				t.Fatalf("review: %+v", c)
			}
			if asked := f.model.lastDocs != ""; asked != (tc.want != "") || c.Passed() == asked {
				t.Fatalf("docs model asked: %t, review: %+v", asked, c)
			}
			if !strings.Contains(f.model.lastDocs, tc.want) {
				t.Errorf("the docs check did not see %q: %s", tc.want, f.model.lastDocs)
			}
		})
	}
}
