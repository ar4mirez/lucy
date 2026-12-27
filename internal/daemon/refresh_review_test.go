package daemon

import (
	"context"
	"encoding/json"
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
		Goal: f.status.Goal, Head: head, Refresh: "lucy/f1-1", PullRequest: 1, Base: "main"}}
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
	events, err := store.Append(ctx, stream, eventstore.NoStream, "daemon",
		runner.Queued{Org: f.run.Org, Project: f.run.Project, Flight: f.run.Flight, Generation: 1, Goal: f.run.Goal, Base: f.run.Base},
		runner.Leased{Runner: "acme-host-1", Placement: runner.PlacementHost, ExpiresAt: sim.Epoch.AddDate(0, 0, 1)})
	if err != nil {
		f.Fatal(err)
	}
	fence := events[1].Seq
	if outcome != "missing" {
		c := review.Completed{Run: prior, Commit: f.run.Head, Model: f.cfg.Model, Family: f.cfg.Family, Mode: review.Full,
			Spec: review.SpecDigest(f.status.Goal, f.status.Acceptance, f.status.SpecRevision)}
		switch outcome {
		case "blocked":
			c.Blockers = 1
		case "failed":
			c.Error = "review unavailable"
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

// What the refresh changed is never shown in part: when it does not fit its share of the context,
// the full pull request is reviewed.
func TestRefreshTooLargeToShowWholeUsesFullReview(t *testing.T) {
	f := newRefreshReviewFixture(t)
	f.recordPriorPush("passed")
	f.commit = f.addCommit("large-fix.txt", strings.Repeat("a follow-up line\n", 500), "large fix")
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
