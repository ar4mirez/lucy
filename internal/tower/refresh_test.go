package tower_test

import (
	"context"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/sim"
	"github.com/ar4mirez/lucy/internal/tower"
)

// keptForge answers PullRequest from its first read until it is refreshed, as the daemon's does
// between polls. closed makes the host report the pull request closed without a merge.
type keptForge struct {
	*sim.Forge
	kept   *tower.PullRequest
	closed bool
}

func (f *keptForge) PullRequest(ctx context.Context, repo string, number int) (tower.PullRequest, error) {
	if f.kept == nil {
		pr, err := f.Forge.PullRequest(ctx, repo, number)
		if err != nil {
			return pr, err
		}
		pr.Closed, f.kept = f.closed, &pr
	}
	return *f.kept, nil
}

func (f *keptForge) Refresh(string, int) { f.kept = nil }

// hold adopts a pull request with passing checks as a holder flight of a Tower on a keptForge,
// and returns the Tower and the pull request's number.
func hold(t *testing.T, w *sim.World, f *keptForge, posture policy.Posture) (*tower.Tower, int) {
	t.Helper()
	ctx := context.Background()
	tw, err := tower.New(ctx, tower.Config{Store: w.Store, Runtime: w.Runtime, Forge: f, Clock: w.Clock, Takeover: w.Takeovers})
	if err != nil {
		t.Fatal(err)
	}
	pr := w.Forge.OpenPRBy("acme/web", "dependabot[bot]", "dependabot/go/x", "main", []sim.Check{sim.Passing("ci", time.Minute)}, w.Clock.True())
	if err := tw.Adopt(ctx, tower.Spec{ID: "hold", Org: "acme", Project: "web", Posture: posture}, pr, []string{"dependabot[bot]"}); err != nil {
		t.Fatal(err)
	}
	w.Clock.Advance(2 * time.Minute)
	f.kept = nil
	return tw, pr
}

// A merge is decided on a fresh read: facts that moved since the kept one are recorded instead,
// and decided on the next step (LUCY-POL-002).
func TestAMergeIsNotDecidedOnAKeptRead(t *testing.T) {
	ctx := context.Background()
	w := world(t)
	f := &keptForge{Forge: w.Forge}
	tw, pr := hold(t, w, f, policy.PostureOwner)
	if err := tw.Step(ctx); err != nil {
		t.Fatal(err)
	}
	st, _ := tw.Flight("hold")
	if st.State != tower.StateHolding {
		t.Fatalf("state %s, want holding", st.State)
	}
	head, err := w.Forge.Push("acme/web", pr)
	if err != nil {
		t.Fatal(err)
	}
	if err := tw.Approve(ctx, "hold", policy.ByOwner); err != nil {
		t.Fatal(err)
	}
	before, err := w.Decisions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tw.Step(ctx); err != nil {
		t.Fatal(err)
	}
	st, _ = tw.Flight("hold")
	after, err := w.Decisions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Observed.HeadSHA != head || len(after) != len(before) || len(w.Forge.Merges()) != 0 {
		t.Fatalf("head %s, want %s; %d new decisions, want none", st.Observed.HeadSHA, head, len(after)-len(before))
	}
}

// A pull request closed without a merge is not merged, whatever its checks say.
func TestAClosedPullRequestIsNotMerged(t *testing.T) {
	ctx := context.Background()
	w := world(t)
	f := &keptForge{Forge: w.Forge}
	tw, _ := hold(t, w, f, policy.PostureGreen)
	f.closed = true
	if err := tw.Step(ctx); err != nil {
		t.Fatal(err)
	}
	decisions, err := w.Decisions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := tw.Flight("hold"); !st.Observed.Closed || st.State != tower.StateReview || len(decisions) != 0 || len(w.Forge.Merges()) != 0 {
		t.Fatalf("a closed pull request: %+v, %d decisions", st, len(decisions))
	}
}
