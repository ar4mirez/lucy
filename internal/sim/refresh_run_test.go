package sim_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/decision"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
	. "github.com/ar4mirez/lucy/internal/sim"
	"github.com/ar4mirez/lucy/internal/tower"
)

// The oracle is issues 283 and 284: a Pilot flight's pull request that falls behind its base, or
// conflicts with it, is brought up to date by a new run of the flight, and a hold no approval
// clears is refused, listed as waiting on lucy and recovered by a run, with merge.proof unchanged.

func run(t *testing.T, w *World, opts RunOptions) {
	t.Helper()
	if err := w.Run(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
}

func state(t *testing.T, w *World) tower.Status {
	t.Helper()
	st, ok := w.Tower.Flight("f1")
	if !ok {
		t.Fatal("no flight f1")
	}
	return st
}

func wantState(t *testing.T, w *World, want tower.State) {
	t.Helper()
	if st := state(t, w); st.State != want {
		t.Fatalf("flight f1 is %s (%q, %q), want %s", st.State, st.Reason, st.Why, want)
	}
}

// refreshWorld is a World with the decision catalog, and flight f1 flown until it holds for the
// owner's approval of its pull request.
func refreshWorld(t *testing.T, seed uint64, steps ...[]Step) (*World, string) {
	t.Helper()
	w, err := Open(context.Background(), t.TempDir(), seed, Options{Projectors: []eventstore.Projector{decision.Projector{}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() }) //nolint:errcheck // best effort in cleanup
	// A Pilot whose work lucy's push gate pushed, so lucy opened the pull request.
	if len(steps) == 0 {
		steps = [][]Step{{Work(10 * time.Minute), Pushed()}}
	}
	for _, s := range steps {
		w.Runtime.Script("f1", s...)
	}
	if err := w.Dispatch(context.Background(), tower.Spec{ID: "f1", Org: "acme", Project: "web", Goal: "fix the login page",
		Posture: policy.PostureOwner, Delivery: tower.DeliveryPullRequest, Acceptance: "the checks pass"}); err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{})
	wantState(t, w, tower.StateHolding)
	return w, head(t, w)
}

func head(t *testing.T, w *World) string {
	t.Helper()
	return pull(t, w).HeadSHA
}

func pull(t *testing.T, w *World) tower.PullRequest {
	t.Helper()
	pr, err := w.Forge.PullRequest(context.Background(), "acme/web", 1)
	if err != nil {
		t.Fatal(err)
	}
	return pr
}

func openDecisions(t *testing.T, w *World) []decision.Row {
	t.Helper()
	rows, err := decision.List(context.Background(), w.Store, false)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func approveAndMerge(t *testing.T, w *World) {
	t.Helper()
	if err := w.Tower.Approve(context.Background(), "f1", policy.ByOwner); err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{})
	wantState(t, w, tower.StateTakeoff)
}

func TestAPullRequestItsBaseMovedPastIsRefreshedByANewRun(t *testing.T) {
	for name, conflict := range map[string]bool{"behind": false, "conflicting": true} {
		t.Run(name, func(t *testing.T) {
			w, before := refreshWorld(t, 301)
			if _, err := w.Forge.MoveBase("acme/web", "main"); err != nil {
				t.Fatal(err)
			}
			if err := w.Forge.SetConflict("acme/web", 1, conflict); err != nil {
				t.Fatal(err)
			}
			if err := w.Restart(context.Background()); err != nil {
				t.Fatal(err)
			}
			run(t, w, RunOptions{})
			wantState(t, w, tower.StateHolding)
			pr := pull(t, w)
			if pr.HeadSHA == before || pr.Behind || pr.Conflict {
				t.Fatalf("the pull request is not up to date: %+v", pr)
			}
			if n := len(w.Runtime.Started); n != 2 {
				t.Fatalf("%d Pilot runs, want 2", n)
			}
			req := w.Runtime.Started[1]
			if req.Refresh != "lucy/f1-1" || req.Head != before || req.PR != 1 || req.Generation != 2 {
				t.Fatalf("the refresh run %+v", req)
			}
			if w.Forge.PullRequests("acme/web") != 1 {
				t.Fatal("the refresh opened another pull request")
			}
			if ds := openDecisions(t, w); len(ds) != 1 || ds[0].Kind != decision.KindMerge || ds[0].Waiting != "" {
				t.Fatalf("open decisions %+v", ds)
			}
			approveAndMerge(t, w)
		})
	}
}

func TestAPullRequestIsRefreshedOncePerHeadAndBase(t *testing.T) {
	// The second run's Pilot ends without pushing anything.
	w, before := refreshWorld(t, 302, []Step{Work(time.Minute), Pushed()}, []Step{GiveUp("the conflict is beyond it")},
		[]Step{Work(time.Minute), Pushed()})
	if _, err := w.Forge.MoveBase("acme/web", "main"); err != nil {
		t.Fatal(err)
	}
	if err := w.Forge.SetConflict("acme/web", 1, true); err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{})
	wantState(t, w, tower.StateAsking)
	for range 5 {
		w.Clock.Advance(time.Hour)
		run(t, w, RunOptions{})
	}
	if n := len(w.Runtime.Started); n != 2 {
		t.Fatalf("%d Pilot runs, want 2: the same head and base are refreshed once", n)
	}
	st := state(t, w)
	for _, want := range []string{"#1", "conflicts with", before[:12], "lucy cancel"} {
		if !strings.Contains(st.Question, want) {
			t.Fatalf("the question does not name %q: %s", want, st.Question)
		}
	}
	ds := openDecisions(t, w)
	if len(ds) != 1 || ds[0].Kind != decision.KindQuestion {
		t.Fatalf("open decisions %+v", ds)
	}
	if err := w.Tower.Answer(context.Background(), "f1", "keep both changelog entries"); err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{})
	wantState(t, w, tower.StateHolding)
	if n := len(w.Runtime.Started); n != 3 {
		t.Fatalf("%d Pilot runs, want 3", n)
	}
	if req := w.Runtime.Started[2]; req.Refresh != "lucy/f1-1" || !strings.Contains(req.Guidance, "keep both changelog entries") {
		t.Fatalf("the retry %+v", req)
	}
	approveAndMerge(t, w)
}

func TestAHeadPushedOutsideLucyThatConflictsIsPutToTheOwner(t *testing.T) {
	w, _ := refreshWorld(t, 303)
	outside, err := w.Forge.Push("acme/web", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Forge.MoveBase("acme/web", "main"); err != nil {
		t.Fatal(err)
	}
	if err := w.Forge.SetConflict("acme/web", 1, true); err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{})
	wantState(t, w, tower.StateAsking)
	if n := len(w.Runtime.Started); n != 1 {
		t.Fatalf("lucy merged the base into an outside head on its own: %d runs", n)
	}
	if q := state(t, w).Question; !strings.Contains(q, "pushed outside lucy") || !strings.Contains(q, "lucy refresh f1") {
		t.Fatalf("the question %s", q)
	}
	_, action, err := w.Tower.Refresh(context.Background(), "f1")
	if err != nil || action != tower.RefreshStarted {
		t.Fatalf("refresh: %q, %v", action, err)
	}
	run(t, w, RunOptions{})
	wantState(t, w, tower.StateHolding)
	if req := w.Runtime.Started[1]; req.Head != outside {
		t.Fatalf("the refresh run %+v", req)
	}
	approveAndMerge(t, w)
}

// The egress-232-r2 case: an operator merged the base into the branch outside lucy, so the head is
// up to date and no lucy proof names it.
func TestAHoldOnlyAProofClearsIsNotApprovableAndARefreshProvesTheHead(t *testing.T) {
	w, _ := refreshWorld(t, 304)
	outside, err := w.Forge.Push("acme/web", 1)
	if err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{For: 24 * time.Hour})
	wantState(t, w, tower.StateHolding)
	held := func() decision.Row {
		t.Helper()
		ds := openDecisions(t, w)
		if len(ds) != 1 || ds[0].Kind != decision.KindMerge || !strings.Contains(ds[0].Waiting, "no lucy proof") {
			t.Fatalf("open decisions %+v", ds)
		}
		if opts := ds[0].Options(); len(opts) != 1 || opts[0].ID != "refresh" || !strings.Contains(opts[0].Description, "lucy refresh f1") {
			t.Fatalf("options %+v", opts)
		}
		return ds[0]
	}
	first := held()
	before, err := w.Decisions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // the approve loop of issue 284: each approval used to open the same hold again
		err := w.Tower.Approve(context.Background(), "f1", policy.ByOwner)
		if !errors.Is(err, tower.ErrProofOnly) {
			t.Fatalf("approve: %v", err)
		}
		for _, want := range []string{"proof-verified and blocked-paths", "a commit lucy pushed or proved", "lucy refresh f1"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("the refusal does not say %q: %v", want, err)
			}
		}
		run(t, w, RunOptions{})
	}
	after, err := w.Decisions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) || held().Seq != first.Seq {
		t.Fatalf("a refused approval decided the merge again: %d decisions, then %d", len(before), len(after))
	}
	_, action, err := w.Tower.Refresh(context.Background(), "f1")
	if err != nil || action != tower.ReproveStarted {
		t.Fatalf("refresh: %q, %v", action, err)
	}
	if _, _, err := w.Tower.Refresh(context.Background(), "f1"); !errors.Is(err, tower.ErrNoRefresh) {
		t.Fatalf("a second refresh while proving: %v", err)
	}
	run(t, w, RunOptions{})
	wantState(t, w, tower.StateHolding)
	if n := len(w.Runtime.Validations); n != 1 || w.Runtime.Validations[0].Head != outside || len(w.Runtime.Started) != 1 {
		t.Fatalf("runs: %+v and %+v", w.Runtime.Validations, w.Runtime.Started)
	}
	if ds := openDecisions(t, w); len(ds) != 1 || ds[0].Waiting != "" {
		t.Fatalf("open decisions %+v", ds)
	}
	if _, _, err := w.Tower.Refresh(context.Background(), "f1"); !errors.Is(err, tower.ErrNoRefresh) {
		t.Fatalf("a refresh with nothing to do: %v", err)
	}
	approveAndMerge(t, w)
}

func TestARunThatCannotProveTheHeadLeavesItWaiting(t *testing.T) {
	w, _ := refreshWorld(t, 305)
	w.Runtime.RefuteValidation("f1")
	if _, err := w.Forge.Push("acme/web", 1); err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{For: 24 * time.Hour})
	if _, action, err := w.Tower.Refresh(context.Background(), "f1"); err != nil || action != tower.ReproveStarted {
		t.Fatalf("refresh: %q, %v", action, err)
	}
	run(t, w, RunOptions{})
	wantState(t, w, tower.StateHolding)
	ds := openDecisions(t, w)
	if len(ds) != 1 || !strings.Contains(ds[0].Waiting, "lucy check failed on the head") {
		t.Fatalf("open decisions %+v", ds)
	}
	if err := w.Tower.Approve(context.Background(), "f1", policy.ByOwner); !errors.Is(err, tower.ErrProofOnly) {
		t.Fatalf("approve: %v", err)
	}
}

func TestProofOnlyHold(t *testing.T) {
	const proof = "merge gates did not pass: proof-verified: no lucy proof of the head commit"
	for _, c := range []struct {
		rule, reason string
		want         bool
	}{
		{"merge.proof", proof, true},
		{"merge.proof", proof + "; blocked-paths: " + tower.WhyNoProvenDiff, true},
		{"merge.proof", proof + "; blocked-paths: the diff changes blocked paths: .github/workflows/ci.yml", false},
		{"merge.proof", "merge gates did not pass: blocked-paths: the diff changes blocked paths: x", false},
		{"merge.proof", "merge gates did not pass: proof-verified: " + tower.GatesUnavailable + ": the proof store is busy", false},
		{"merge.posture", proof, false},
	} {
		if got := tower.ProofOnlyHold(c.rule, c.reason); got != c.want {
			t.Errorf("ProofOnlyHold(%q, %q) = %v, want %v", c.rule, c.reason, got, c.want)
		}
	}
}

func TestOwnerFullReviewSurvivesARefreshRestart(t *testing.T) {
	ctx := context.Background()
	w, before := refreshWorld(t, 306, []Step{Pushed()}, []Step{Pushed()})
	if _, err := w.Forge.MoveBase("acme/web", "main"); err != nil {
		t.Fatal(err)
	}
	if _, action, err := w.Tower.RefreshWithReview(ctx, "f1", true); err != nil || action != tower.RefreshStarted {
		t.Fatalf("refresh: %q, %v", action, err)
	}
	if err := w.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{})
	if len(w.Runtime.Started) != 2 || !w.Runtime.Started[1].FullReview || w.Runtime.Started[1].Head != before {
		t.Fatalf("the owner's review request did not survive restart: %+v", w.Runtime.Started)
	}

	// An up-to-date, already proved head can also get a fresh review on the owner's word.
	upToDate := head(t, w)
	if _, action, err := w.Tower.RefreshWithReview(ctx, "f1", true); err != nil || action != tower.ReproveStarted {
		t.Fatalf("full review of an up-to-date head: %q, %v", action, err)
	}
	if len(w.Runtime.Validations) != 1 || !w.Runtime.Validations[0].FullReview || w.Runtime.Validations[0].Head != upToDate {
		t.Fatalf("the full review should check the current head: %+v", w.Runtime.Validations)
	}
}
