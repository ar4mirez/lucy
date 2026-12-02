package server

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/proof"
	"github.com/ar4mirez/lucy/internal/runner"
)

// Proofs signs a cleared push's proof (LUCY-VAL-007).
type Proofs interface {
	// Sign makes, signs and records the proof of ri's push of commit to branch, cleared by the
	// decision at decision on facts whose digest is factsDigest. An error clears nothing.
	Sign(ctx context.Context, ri runner.RunInfo, commit, branch string, decision int64, facts policy.Facts, factsDigest string) error
}

func (s *Server) proofShow(ctx context.Context, p *api.ProofShowParams) (api.ProofInfo, error) {
	pr, err := proof.ForRun(ctx, s.opts.Store, p.Org, p.Run)
	if errors.Is(err, proof.ErrNone) {
		return api.ProofInfo{}, api.FieldError(api.CodeInvalidParams, "run", "no proof is recorded for this run")
	}
	if err != nil {
		return api.ProofInfo{}, err
	}
	keys, err := proof.KeySet(ctx, s.opts.Store, p.Org)
	if err != nil {
		return api.ProofInfo{}, err
	}
	out := api.ProofInfo{Run: pr.Run, Commit: pr.Commit, KeyID: pr.KeyID, Decision: pr.Decision, Bundle: pr.Bundle, Verified: true}
	if st, err := proof.Verify([]byte(pr.Bundle), keys); err != nil {
		out.Verified, out.Why = false, err.Error()
	} else if st.Commit() != pr.Commit {
		out.Verified, out.Why = false, "the bundle proves another commit"
	} else {
		out.Kind = st.Predicate.ProofKind()
	}
	return out, nil
}

func keyInfo(k proof.KeyInfo) api.ProofKeyInfo {
	return api.ProofKeyInfo{KeyID: k.ID, PublicKey: base64.StdEncoding.EncodeToString(k.Public), Revoked: k.Revoked, Reason: k.Reason}
}

func (s *Server) proofKeys(ctx context.Context, p *api.ProofKeysParams) (api.ProofKeys, error) {
	ks, err := proof.Keys(ctx, s.opts.Store, p.Org)
	if err != nil {
		return api.ProofKeys{}, err
	}
	out := api.ProofKeys{Keys: []api.ProofKeyInfo{}}
	for _, k := range ks {
		out.Keys = append(out.Keys, keyInfo(k))
	}
	return out, nil
}

func (s *Server) proofRevoke(ctx context.Context, p *api.ProofRevokeParams) (api.ProofKeyInfo, error) {
	id := strings.ToLower(p.KeyID)
	if len(id) < 16 {
		return api.ProofKeyInfo{}, api.FieldError(api.CodeInvalidParams, "key_id", "name the key by at least its first 16 hex digits; run `lucy proof key ls`")
	}
	ks, err := proof.Keys(ctx, s.opts.Store, p.Org)
	if err != nil {
		return api.ProofKeyInfo{}, err
	}
	var match []proof.KeyInfo
	for _, k := range ks {
		if strings.HasPrefix(k.ID, id) {
			match = append(match, k)
		}
	}
	switch {
	case len(match) == 0:
		return api.ProofKeyInfo{}, api.FieldError(api.CodeInvalidParams, "key_id", "the org has no proof key with this id; run `lucy proof key ls`")
	case len(match) > 1:
		return api.ProofKeyInfo{}, api.FieldError(api.CodeInvalidParams, "key_id", "more than one key starts with this; give more of the id")
	case match[0].Revoked:
		return keyInfo(match[0]), nil
	}
	if _, err := s.opts.Store.Append(ctx, proof.Stream(p.Org), eventstore.AnyVersion, "owner", proof.KeyRevoked{KeyID: match[0].ID, Reason: p.Reason}); err != nil {
		return api.ProofKeyInfo{}, err
	}
	k := match[0]
	k.Revoked, k.Reason = true, p.Reason
	return keyInfo(k), nil
}
