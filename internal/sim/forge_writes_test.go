package sim

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/tower"
)

func TestForgeRefusesWritesWithoutMatchingClearance(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t, 82)
	const repo, branch = "acme/web", "lucy/f1-1"
	pr := w.Forge.OpenPRBy(repo, "another[bot]", "deps", "main", nil, w.Clock.True())
	head := w.Forge.repos[repo].prs[pr].head
	w.Forge.repos[repo].closed = map[int]bool{1: true}

	if _, err := w.Forge.Merge(ctx, tower.MergeOrder{}); !errors.Is(err, tower.ErrNoOrder) {
		t.Errorf("merge without a clearance: %v", err)
	}
	for _, seq := range []int64{0, 1} { // missing and unrecorded
		if _, err := w.Forge.OpenPullRequest(ctx, repo, branch, head, "main", "Fix", "", seq); !errors.Is(err, tower.ErrNoDecision) {
			t.Errorf("open with decision %d: %v", seq, err)
		}
		if _, err := w.Forge.UpdateBranch(ctx, repo, pr, head, seq); !errors.Is(err, tower.ErrNoDecision) {
			t.Errorf("update with decision %d: %v", seq, err)
		}
		if err := w.Forge.ReopenIssue(ctx, repo, 1, seq); !errors.Is(err, tower.ErrNoDecision) {
			t.Errorf("reopen with decision %d: %v", seq, err)
		}
	}
	seq, err := w.RecordPushDecision(ctx, "acme", "web", branch, head, "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Forge.OpenPullRequest(ctx, repo, branch, w.Forge.sha(), "main", "Fix", "", seq); !errors.Is(err, tower.ErrNoDecision) {
		t.Errorf("open at a head the decision did not clear: %v", err)
	}
	if err := w.Forge.ReopenIssue(ctx, repo, 1, seq); !errors.Is(err, tower.ErrNoDecision) {
		t.Errorf("reopen with a push clearance: %v", err)
	}
	if p, err := w.Forge.PullRequest(ctx, repo, pr); err != nil || p.Merged || p.HeadSHA != head ||
		!w.Forge.Closed(repo, 1) || w.Forge.PullRequests(repo) != 1 || len(w.Forge.writes) != 0 {
		t.Fatalf("a refused write changed the forge: pull request %+v, writes %+v, error %v", p, w.Forge.writes, err)
	}
}

func TestWorkflowChangeNeedsOwnerApproval(t *testing.T) {
	for _, posture := range []policy.Posture{policy.PostureGreen, policy.PostureOwner, policy.PostureClient} {
		t.Run(string(posture), func(t *testing.T) {
			w := newWorld(t, 83)
			dispatch(t, w, spec("f1", posture))
			run(t, w, RunOptions{BeforeStep: func(_ context.Context, w *World, _ int) error {
				if pr := state(t, w, "f1").PR; pr > 0 {
					return w.Forge.SetWorkflowChanged("acme/web", pr, true)
				}
				return nil
			}})
			wantState(t, w, "f1", tower.StateHolding, "")
			wantOutcomes(t, w, "holding:merge.fixed-list")
			if posture == policy.PostureClient {
				if err := w.Tower.Approve(t.Context(), "f1", policy.ByClientViaOwner); err != nil {
					t.Fatal(err)
				}
				run(t, w, RunOptions{})
				wantState(t, w, "f1", tower.StateHolding, "")
			}
			if w.Forge.MergeCalls() != 0 {
				t.Fatal("the Tower tried to merge a workflow change without the owner's approval")
			}
			if err := w.Tower.Approve(t.Context(), "f1", policy.ByOwner); err != nil {
				t.Fatal(err)
			}
			run(t, w, RunOptions{})
			wantState(t, w, "f1", tower.StateTakeoff, "")
			checkInvariants(t, w)
		})
	}
}

func TestTowerWritesUseMatchingClearances(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t, 84)
	const repo = "acme/web"
	dispatch(t, w, spec("ship", policy.PostureGreen), Pushed())
	run(t, w, RunOptions{})
	wantState(t, w, "ship", tower.StateTakeoff, "")

	pr := w.Forge.OpenPRBy(repo, "another[bot]", "deps", "main", []Check{Passing("ci", time.Minute)}, w.Clock.True())
	if _, err := w.Forge.MoveBase(repo, "main"); err != nil {
		t.Fatal(err)
	}
	if err := w.Forge.AlsoCloses(repo, pr, 7); err != nil {
		t.Fatal(err)
	}
	if err := w.Tower.Adopt(ctx, spec("hold", policy.PostureGreen), pr, []string{"another[bot]"}); err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{})
	wantState(t, w, "hold", tower.StateTakeoff, "")
	want := []policy.Kind{policy.KindPush, policy.KindMerge, policy.KindUpdateBranch, policy.KindMerge, policy.KindReopen}
	if len(w.Forge.writes) != len(want) {
		t.Fatalf("forge writes %+v, want %v", w.Forge.writes, want)
	}
	for i, write := range w.Forge.writes {
		if write.kind != want[i] {
			t.Errorf("write %d is %s, want %s", i+1, write.kind, want[i])
		}
	}
	if w.Forge.Closed(repo, 7) {
		t.Fatal("the accidentally closed issue was not reopened")
	}
	checkInvariants(t, w)
}
