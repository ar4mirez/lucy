package daemon

import (
	"context"
	"errors"

	"github.com/ar4mirez/lucy/internal/autonomy"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/takeover"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// takeoverRunway reads a Runway for a takeover from the config the daemon runs on (D17): its
// repository, its remote as the worktree pool resolves it, the branch changes land on and the
// posture its AutonomyPolicy level sets. It reads only: it opens no gate.
func (h *hostedTower) takeoverRunway(worktrees *worktree.Source) func(org, name string) (takeover.RunwayConfig, bool) {
	return func(org, name string) (takeover.RunwayConfig, bool) {
		h.mu.Lock()
		admitted := h.set.Admitted()
		h.mu.Unlock()
		policies := map[string]spec.Resource{}
		var runway *spec.Resource
		for _, r := range admitted {
			switch {
			case r.APIVersion == spec.CoreAPIVersion && r.Kind == "AutonomyPolicy":
				policies[r.Metadata.Namespace+"/"+r.Metadata.Name] = r
			case r.APIVersion == spec.LucyAPIVersion && r.Kind == "Runway" && r.Metadata.Namespace == org && r.Metadata.Name == name:
				runway = &r
			}
		}
		if runway == nil {
			return takeover.RunwayConfig{}, false
		}
		var out takeover.RunwayConfig
		out.Repository, _ = runway.Spec["repository"].(string)
		out.Branch, _ = runway.Spec["defaultBranch"].(string)
		if out.Branch == "" {
			out.Branch = "main"
		}
		posture, sets, err := autonomy.RunwayPosture(*runway, policies)
		if sets {
			out.Posture = string(posture)
		}
		out.PostureErr = err
		if out.Repository != "" {
			remote, ok, err := worktrees.RemoteOf(org, name)
			if !ok && err == nil {
				out.Repository = "" // the pool places runs of this Runway in no repository
			}
			out.Remote, out.RemoteErr = remote, err
		}
		return out, true
	}
}

// requiredChecks reads, through the org's gateway, the checks the forge requires on rw's branch.
// It reads only, from the remote resolved at take time. An org with no forge route, or whose
// forge identity is not verified, reports none.
func (f *hostedForge) requiredChecks(ctx context.Context, org string, rw takeover.Runway) ([]string, error) {
	if _, ok := f.bindings[org]; !ok {
		return nil, errors.New("the org has no forge route, so its forge is a stub that reads nothing")
	}
	if !f.verified(org) && !f.probe(ctx, org) {
		return nil, errors.New("the org's forge identity has not been verified")
	}
	checks, err := f.client.RequiredChecks(ctx, org, rw.Remote, rw.Branch)
	if err != nil {
		return nil, err
	}
	return checks, nil
}
