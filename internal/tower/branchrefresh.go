package tower

// A Pilot flight's open pull request that its base moved past is brought up to date by a new run of
// the flight on the same branch (issues 283 and 284). A hold that no approval clears, because the
// head has no lucy proof, is recovered the same way, or by proving the head as it is.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ar4mirez/lucy/internal/eventstore"

	"github.com/ar4mirez/lucy/internal/policy"
)

// ErrProofOnly refuses an approval of a merge that holds only for want of lucy's proof of the head.
var ErrProofOnly = errors.New("tower: no approval clears this hold")

// ErrNoRefresh refuses lucy refresh: the flight has nothing a run could bring up to date or prove.
var ErrNoRefresh = errors.New("tower: the flight cannot be refreshed")

// WhyNoProvenDiff is why the blocked-paths merge gate fails when the head has no verified proof:
// there is no diff to check until it has one.
const WhyNoProvenDiff = "no verified proof names the diff to check"

// ruleMergeProof holds a merge whose gates did not pass (LUCY-VAL-007).
const ruleMergeProof = "merge.proof"

// ProofOnlyHold reports whether a merge decision holds only for want of lucy's verified proof of
// the head: proof-verified failed, and blocked-paths passed or failed only for lack of that proof.
// No approval clears it. Gates that could not be evaluated are not such a hold: lucy asks them again.
func ProofOnlyHold(rule, reason string) bool {
	rest, ok := strings.CutPrefix(reason, "merge gates did not pass: "+policy.GateProofVerified)
	if rule != ruleMergeProof || !ok || strings.HasPrefix(rest, ": "+GatesUnavailable) {
		return false
	}
	if i := strings.Index(rest, "; "+policy.GateBlockedPaths); i >= 0 {
		return rest[i+2:] == policy.GateBlockedPaths+": "+WhyNoProvenDiff
	}
	return true
}

// proofOnly is the refusal of an approval of f's proof-only hold.
func (f *flight) proofOnly() error {
	gates := policy.GateProofVerified
	if strings.Contains(f.decision.Reason, "; "+policy.GateBlockedPaths) {
		gates += " and " + policy.GateBlockedPaths
	}
	next := "run lucy refresh " + f.spec.ID
	if f.validating != "" {
		next = "lucy is proving it now"
	}
	head := f.decision.HeadSHA
	return fmt.Errorf("%w: the merge of flight %s holds on %s, which only lucy's proof of the head %.12s passes: the head must be a commit lucy pushed or proved; %s",
		ErrProofOnly, f.spec.ID, gates, head, next)
}

// shipsPR reports whether f is a flight whose delivery is a pull request.
func (f *flight) shipsPR() bool {
	return !f.spec.Fixture && (f.spec.Delivery == "" || f.spec.Delivery == DeliveryPullRequest)
}

// own records a head lucy pushed or proved for the flight.
func (f *flight) own(head string) {
	if head == "" {
		return
	}
	if f.ownHeads == nil {
		f.ownHeads = map[string]bool{}
	}
	f.ownHeads[head] = true
}

// refreshStale starts a refresh run of a Pilot flight whose pull request is behind its base or
// conflicts with it, once per head and base, and reports whether it took the step. It does so on
// its own only for a head lucy pushed or proved: merging the base into a head pushed outside lucy
// would prove that push without anyone's word. Such a head that conflicts, on which no check runs
// and so no clearance is ever decided, is put to the owner instead.
func (t *Tower) refreshStale(ctx context.Context, f *flight, pr PullRequest) (bool, error) {
	if f.spec.Adopted != nil || !f.shipsPR() || f.pushedHead == "" || f.validating != "" || pr.Closed ||
		!pr.Behind && !pr.Conflict || pr.HeadRef != f.branch || f.refreshedFor == pr.HeadSHA+" "+pr.BaseSHA {
		return false, nil
	}
	req := RefreshRequested{PR: f.pr, Head: pr.HeadSHA, BaseSHA: pr.BaseSHA, Behind: pr.Behind, Conflict: pr.Conflict}
	switch {
	case f.ownHeads[pr.HeadSHA]:
		// Only the newest of lucy's heads: an older one is the forge not yet showing the last push.
		if pr.HeadSHA != f.pushedHead && pr.HeadSHA != f.validatedFor {
			return false, nil
		}
		return true, t.record(ctx, f, ActorDaemon, req)
	case pr.Conflict:
		q := PilotAsked{Session: f.session, Need: NeedRefresh, Question: fmt.Sprintf(
			"Pull request #%d conflicts with %s (head %.12s, base %.12s), and its head was pushed outside lucy, so lucy does not merge the base into it on its own. "+
				"Answer here (for example: go, with any guidance for the Pilot), or run lucy refresh %s, and lucy starts a run that merges the base, "+
				"resolves the conflicts and pushes through its push gate. lucy cancel ends the flight instead.",
			f.pr, pr.BaseRef, pr.HeadSHA, pr.BaseSHA, f.spec.ID)}
		return true, t.record(ctx, f, ActorDaemon, req, q)
	}
	return false, nil
}

// watchRefreshAsk watches the pull request while the owner has the Tower's question about its
// refresh: one that merged or closed, or whose head moved, goes back to review on those facts.
func (t *Tower) watchRefreshAsk(ctx context.Context, f *flight) error {
	pr, err := t.cfg.Forge.PullRequest(ctx, f.repo(), f.pr)
	if err != nil {
		return err
	}
	if !pr.Merged && !pr.Closed && pr.HeadSHA == f.refreshHead {
		return nil
	}
	return t.record(ctx, f, ActorDaemon, PRObserved{pr})
}

// refreshMoot reads the pull request a due refresh run is for. When it no longer needs that run (it
// merged or closed, its head moved, or it is up to date), the facts are recorded and the flight
// goes back to review.
func (t *Tower) refreshMoot(ctx context.Context, f *flight) (bool, error) {
	t.refresh(f)
	pr, err := t.cfg.Forge.PullRequest(ctx, f.repo(), f.pr)
	if err != nil {
		return false, err
	}
	if !pr.Merged && !pr.Closed && pr.HeadSHA == f.refreshHead && (pr.Behind || pr.Conflict) {
		return false, nil
	}
	return true, t.record(ctx, f, ActorDaemon, PRObserved{pr})
}

// askRefresh is the Tower's question to the owner when a refresh run did not bring f's pull request
// up to date: it names the state the pull request is left in, and why, in lucy's words.
func (f *flight) askRefresh(why string) PilotAsked {
	state := "is behind " + f.spec.Base
	if f.refreshConflict {
		state = "conflicts with " + f.spec.Base
	}
	return PilotAsked{Session: f.session, Need: NeedRefresh, Question: fmt.Sprintf(
		"lucy could not bring pull request #%d up to date: it %s (head %.12s), and is unchanged. %s\n"+
			"Answer here (for example: retry, with any guidance for the Pilot) and lucy starts another run on the pull request's branch. lucy cancel ends the flight instead.",
		f.pr, state, f.refreshHead, why)}
}

// What Refresh did.
const (
	RefreshStarted = "refresh" // a Pilot run that merges the base into the pull request's branch
	ReproveStarted = "reprove" // a validation-only run of the pull request's head: no Pilot, no push
)

// Refresh is the owner's word (lucy refresh) to recover a flight's open pull request. One that is
// behind its base or conflicts with it gets a refresh run, whoever pushed its head. One that is up
// to date and whose head has no verified proof gets a validation run of that head: lucy check, the
// review and, when they pass, lucy's proof. Neither loosens a gate: the merge is then decided as any
// other.
func (t *Tower) Refresh(ctx context.Context, id string) (Status, string, error) {
	return t.RefreshWithReview(ctx, id, false)
}

// RefreshWithReview also lets the owner request a fresh full review, including of an up-to-date head.
func (t *Tower) RefreshWithReview(ctx context.Context, id string, fullReview bool) (Status, string, error) {
	f, ok := t.flights[id]
	if !ok {
		return Status{}, "", fmt.Errorf("%w: %q", ErrNoFlight, id)
	}
	no := func(why string, args ...any) (Status, string, error) {
		return Status{}, "", fmt.Errorf("%w: "+why, slices.Concat([]any{ErrNoRefresh}, args)...)
	}
	switch {
	case !f.shipsPR() || f.pr == 0:
		return no("flight %s has no open pull request", id)
	case f.state != StateReview && f.state != StateHolding && !(f.state == StateAsking && f.need != "" && f.refreshHead != ""):
		return no("flight %s is %s", id, f.state)
	case f.validating != "":
		return no("lucy is proving the head of flight %s now", id)
	}
	t.refresh(f)
	pr, err := t.cfg.Forge.PullRequest(ctx, f.repo(), f.pr)
	if err != nil {
		return Status{}, "", err
	}
	switch {
	case pr.Merged || pr.Closed:
		return no("pull request #%d is no longer open", f.pr)
	case f.spec.Adopted == nil && pr.HeadRef != f.branch:
		return no("pull request #%d is not of the branch lucy pushed", f.pr)
	case pr.Behind || pr.Conflict:
		if f.spec.Adopted != nil {
			return no("flight %s holds pull request #%d, which lucy updates with its base itself; a conflict is its author's to resolve", id, f.pr)
		}
		req := RefreshRequested{PR: f.pr, Head: pr.HeadSHA, BaseSHA: pr.BaseSHA, Behind: pr.Behind, Conflict: pr.Conflict}
		events := []eventstore.Payload{PRObserved{pr}, req}
		if fullReview {
			events = append(events, FullReviewRequested{})
		}
		if err := t.record(ctx, f, ActorOwner, events...); err != nil {
			return Status{}, "", err
		}
		return f.status(t.cfg.Backoff), RefreshStarted, nil
	}
	proven, err := t.proven(ctx, f, pr.HeadSHA)
	if err != nil {
		return Status{}, "", err
	}
	if proven && !fullReview {
		return no("pull request #%d is up to date and lucy's proof of its head verifies", f.pr)
	}
	if pr != f.observed || f.state == StateAsking {
		if err := t.record(ctx, f, ActorDaemon, PRObserved{pr}); err != nil {
			return Status{}, "", err
		}
	}
	if err := t.startValidation(ctx, f, pr.HeadSHA, fullReview); err != nil {
		return Status{}, "", err
	}
	if f.validating == "" {
		return no("the runtime refused to start the run that proves the head")
	}
	return f.status(t.cfg.Backoff), ReproveStarted, nil
}

// proven reports whether every merge gate passes on head.
func (t *Tower) proven(ctx context.Context, f *flight, head string) (bool, error) {
	if t.cfg.Proofs == nil {
		return false, fmt.Errorf("%w: this daemon checks no proofs", ErrNoRefresh)
	}
	gates, err := t.cfg.Proofs.MergeGates(ctx, f.spec.Org, f.spec.Project, head)
	if err != nil {
		return false, err
	}
	return !slices.ContainsFunc(gates, func(g policy.Gate) bool { return !g.Passed }), nil
}
