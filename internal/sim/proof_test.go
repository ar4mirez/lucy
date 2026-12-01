package sim

import (
	"context"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/tower"
)

// The oracle is LUCY-VAL-007: a pull request whose head has no verified lucy proof never merges
// through lucy, under the green posture and with the owner's approval alike; it holds, with the
// reason in lucy's words.
func TestAnUnprovenHeadNeverMerges(t *testing.T) {
	w := newWorld(t, 78)
	w.Proofs.FailAll(policy.GateProofVerified, "no lucy proof of the head commit")
	dispatch(t, w, spec("f1", policy.PostureGreen))
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateHolding, "")
	if err := w.Tower.Approve(context.Background(), "f1", policy.ByOwner); err != nil {
		t.Fatal(err)
	}
	run(t, w, RunOptions{})
	wantState(t, w, "f1", tower.StateHolding, "")
	if len(w.Forge.Merges()) != 0 {
		t.Fatal("an unproven head merged")
	}
	ds, err := w.Decisions(context.Background())
	if err != nil || len(ds) == 0 {
		t.Fatalf("decisions %v %v", ds, err)
	}
	last := ds[len(ds)-1].Record
	if last.Outcome != policy.Holding || last.Rule != "merge.proof" || !strings.Contains(last.Reason, "no lucy proof of the head commit") {
		t.Fatalf("the last decision %+v", last)
	}
}
