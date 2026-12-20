package daemon

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/pathguard"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/proof"
	"github.com/ar4mirez/lucy/internal/review"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/tower"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// proofs makes the signed proof of each cleared push (LUCY-VAL-007). The daemon holds no key: the
// org's gateway signs, with the org's key from its vault, on the daemon's proof capability.
type proofs struct {
	store     *eventstore.Store
	issuer    *capability.Issuer
	transport func(org string) http.RoundTripper // the org's gateway
	worktrees *worktree.Source
	checks    *checkSet
	blocked   func(org string) []string // the worker role's blocked paths, as the push gate checks them
	now       func() time.Time
}

const proofCallTimeout = 4 * time.Second

// gatewayKey asks org's gateway for its proof key, and signs msg with it when msg is not nil.
func (p *proofs) gatewayKey(ctx context.Context, org string, msg []byte) (gateway.ProofKey, ed25519.PublicKey, error) {
	token, _, err := p.issuer.IssueProof(ctx, org)
	if err != nil {
		return gateway.ProofKey{}, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, proofCallTimeout)
	defer cancel()
	method, path, body := http.MethodGet, gateway.ProofKeyPath, io.Reader(nil)
	if msg != nil {
		method, path, body = http.MethodPost, gateway.ProofSignPath, bytes.NewReader(msg)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://gateway"+path, body)
	if err != nil {
		return gateway.ProofKey{}, nil, err
	}
	req.Header.Set(gateway.CapabilityHeader, token)
	resp, err := (&http.Client{Transport: p.transport(org), Timeout: proofCallTimeout}).Do(req)
	if err != nil {
		return gateway.ProofKey{}, nil, fmt.Errorf("the org's gateway could not be reached: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // read-only
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return gateway.ProofKey{}, nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return gateway.ProofKey{}, nil, fmt.Errorf("the org's gateway answered %s", resp.Status)
	}
	var k gateway.ProofKey
	if err := json.Unmarshal(data, &k); err != nil {
		return gateway.ProofKey{}, nil, errors.New("the org's gateway did not answer with a proof key")
	}
	pub, err := base64.StdEncoding.DecodeString(k.PublicKey)
	if err != nil || len(pub) != ed25519.PublicKeySize || proof.KeyID(pub) != k.KeyID {
		return gateway.ProofKey{}, nil, errors.New("the org's gateway answered a malformed proof key")
	}
	return k, ed25519.PublicKey(pub), nil
}

// record records org's key the first time it signs, and says whether it is revoked.
func (p *proofs) record(ctx context.Context, org string, k gateway.ProofKey) (revoked bool, err error) {
	keys, err := proof.KeySet(ctx, p.store, org)
	if err != nil {
		return false, err
	}
	if known, ok := keys[k.KeyID]; ok {
		return known.Revoked, nil
	}
	_, err = p.store.Append(ctx, proof.Stream(org), eventstore.AnyVersion, "daemon", proof.KeyRecorded{KeyID: k.KeyID, PublicKey: k.PublicKey})
	return false, err
}

// signable says why org cannot have a proof signed now, or "" when it can: the push gate
// proof-signable, so a push is cleared only when its proof can be signed.
func (p *proofs) signable(ctx context.Context, org string) string {
	k, _, err := p.gatewayKey(ctx, org, nil)
	if err != nil {
		return "no proof can be signed: " + err.Error()
	}
	keys, err := proof.KeySet(ctx, p.store, org)
	switch {
	case err != nil:
		return "no proof can be signed: " + err.Error()
	case keys[k.KeyID].Revoked:
		return fmt.Sprintf("the org's proof key %s is revoked; a new key needs key rotation, which this lucy does not have yet", k.KeyID[:16])
	}
	return ""
}

// Sign makes, signs and records the proof of ri's push of commit to branch, cleared by the policy
// decision at decision on facts whose digest is factsDigest. A failure is recorded (proof.failed):
// the caller then clears nothing.
func (p *proofs) Sign(ctx context.Context, ri runner.RunInfo, commit, branch string, decision int64, facts policy.Facts, factsDigest string) error {
	err := p.sign(ctx, ri, commit, branch, decision, facts, factsDigest)
	if err != nil {
		f := proof.Failed{Run: ri.Run, Commit: commit, Decision: decision, Reason: capWhy(err.Error())}
		if _, rerr := p.store.Append(ctx, proof.Stream(ri.Org), eventstore.AnyVersion, "daemon", f); rerr != nil {
			return errors.Join(err, rerr)
		}
	}
	return err
}

func (p *proofs) sign(ctx context.Context, ri runner.RunInfo, commit, branch string, decision int64, facts policy.Facts, factsDigest string) error {
	raw, keyID, err := p.signStatement(ctx, ri.Org, func(keyID string) ([]byte, error) {
		pred, err := p.predicate(ctx, ri, commit, branch, decision, facts, factsDigest)
		if err != nil {
			return nil, err
		}
		pred.KeyID = keyID
		return proof.Payload(proof.NewStatement(ri.Org+"/"+ri.Project, commit, pred))
	})
	if err != nil {
		return err
	}
	return p.store.Update(ctx, func(tx *eventstore.Tx) error {
		current, err := runner.ReadRun(ctx, tx, ri.Run)
		if err != nil {
			return err
		}
		if current.Stop || current.State != runner.StateLeased || current.Fence != ri.Fence {
			return runner.ErrFenced
		}
		closed, err := handbackRun(ctx, tx, current)
		if err != nil {
			return err
		}
		if closed {
			return ErrTakeoverGate
		}
		_, err = tx.Append(ctx, proof.Stream(ri.Org), eventstore.AnyVersion, "daemon",
			proof.Signed{Run: ri.Run, Commit: commit, KeyID: keyID, Decision: decision, Bundle: string(raw)})
		return err
	})
}

// signStatement has org's gateway sign the in-toto statement payload builds for the key the gateway
// names, checks the signature and that the key is not revoked, and returns the Sigstore bundle.
func (p *proofs) signStatement(ctx context.Context, org string, payload func(keyID string) ([]byte, error)) ([]byte, string, error) {
	k, _, err := p.gatewayKey(ctx, org, nil)
	if err != nil {
		return nil, "", err
	}
	body, err := payload(k.KeyID)
	if err != nil {
		return nil, "", err
	}
	msg := proof.PAE(proof.PayloadType, body)
	signed, pub, err := p.gatewayKey(ctx, org, msg)
	if err != nil {
		return nil, "", err
	}
	if signed.KeyID != k.KeyID {
		return nil, "", errors.New("the org's gateway signed with another key than it named")
	}
	sig, err := base64.StdEncoding.DecodeString(signed.Signature)
	if err != nil || !ed25519.Verify(pub, msg, sig) {
		return nil, "", errors.New("the org's gateway's signature does not verify")
	}
	revoked, err := p.record(ctx, org, signed)
	if err != nil {
		return nil, "", err
	}
	if revoked {
		return nil, "", fmt.Errorf("the org's proof key %s is revoked", signed.KeyID[:16])
	}
	raw, err := json.Marshal(proof.NewBundle(body, signed.KeyID, sig))
	return raw, signed.KeyID, err
}

// predicate gathers what the proof attests from the daemon's own records.
func (p *proofs) predicate(ctx context.Context, ri runner.RunInfo, commit, branch string, decision int64, facts policy.Facts, factsDigest string) (proof.Predicate, error) {
	now := time.Now
	if p.now != nil {
		now = p.now
	}
	kind := proof.KindPush
	if ri.Validation() {
		kind = proof.KindValidation
	}
	pred := proof.Predicate{Kind: kind, Org: ri.Org, Runway: ri.Project, Flight: ri.Flight, Run: ri.Run, Branch: branch, Decision: decision,
		Facts: factsDigest, Signed: now().UTC().Format(time.RFC3339), Checks: []proof.Check{}, Gates: []proof.Gate{}}
	for _, g := range facts.Gates {
		pred.Gates = append(pred.Gates, proof.Gate{Name: g.Name, Passed: g.Passed})
	}
	slot, _, ok := p.worktrees.Slot(ctx, ri.Org, ri.Project, ri.Run)
	if !ok {
		return proof.Predicate{}, errors.New("the run holds no worktree checkout")
	}
	dir, err := filepath.EvalSymlinks(slot.Path)
	if err != nil {
		return proof.Predicate{}, err
	}
	pred.Base = slot.BaseSHA
	if pred.Tree, err = gitOut(ctx, dir, "rev-parse", "--verify", "--end-of-options", commit+"^{tree}"); err != nil {
		return proof.Predicate{}, err
	}
	cfg, _ := p.checks.get(ri.Org, ri.Project)
	var keys []string
	for _, s := range cfg.Stages {
		keys = append(keys, s.Key(pred.Tree))
	}
	kept, err := check.Lookup(ctx, p.store, ri.Org, keys)
	if err != nil {
		return proof.Predicate{}, err
	}
	for _, s := range cfg.Stages {
		c := proof.Check{Stage: s.Name, Kind: s.Kind, Enforcement: s.Enforcement, Config: s.ConfigHash(), Outcome: "none"}
		if r, ok := kept[s.Key(pred.Tree)]; ok {
			c.Outcome = r.Outcome
		}
		pred.Checks = append(pred.Checks, c)
	}
	rc, seq, ok, err := review.LatestSeq(ctx, p.store, ri.Org, ri.Run, commit)
	if err != nil {
		return proof.Predicate{}, err
	}
	if !ok {
		return proof.Predicate{}, errors.New("no review of the commit is recorded")
	}
	pred.Review = proof.Review{Seq: seq, Model: rc.Model, Family: rc.Family, SameFamily: rc.SameFamily, Security: rc.Security, Blockers: rc.Blockers}
	for _, f := range rc.Findings {
		switch f.Severity {
		case review.Major:
			pred.Review.Majors++
		case review.Minor:
			pred.Review.Minors++
		}
	}
	if d := rc.Docs; d != nil {
		pred.Review.Docs = &proof.Docs{Model: d.Model, Surfaces: d.Surfaces, Skipped: d.Skipped, Stale: d.Stale}
	}
	return pred, nil
}

// MergeGates implements tower.Proofs: before a merge, lucy's proof of the pull request's exact head
// must verify with a key the org recorded and did not revoke, and be the proof of that org's
// Runway; and the diff it proves, from the run's base to the head, read again in the Runway's
// clone, must touch no path the worker role blocks now (LUCY-VAL-007). A pull request whose head
// has no proof (one a Pilot or a person opened outside the push gate) never merges through lucy.
func (p *proofs) MergeGates(ctx context.Context, org, project, head string) ([]policy.Gate, error) {
	verified := policy.Gate{Name: policy.GateProofVerified}
	blocked := policy.Gate{Name: policy.GateBlockedPaths, Why: tower.WhyNoProvenDiff}
	gates := func() []policy.Gate { return []policy.Gate{verified, blocked} }
	if !fullSHA.MatchString(head) {
		verified.Why = "the pull request's head is not a full commit id"
		return gates(), nil
	}
	pr, err := proof.ForCommit(ctx, p.store, org, head)
	if errors.Is(err, proof.ErrNone) {
		verified.Why = "no lucy proof of the head commit: only a commit lucy's push gate cleared merges through lucy"
		return gates(), nil
	}
	if err != nil {
		return nil, err
	}
	keys, err := proof.KeySet(ctx, p.store, org)
	if err != nil {
		return nil, err
	}
	st, err := proof.Verify([]byte(pr.Bundle), keys)
	switch {
	case err != nil:
		verified.Why = "the head's proof does not verify: " + err.Error()
		return gates(), nil
	case st.Commit() != head || st.Predicate.Org != org || st.Predicate.Runway != project:
		verified.Why = "the proof is of another commit, org or Runway"
		return gates(), nil
	}
	verified.Passed = true
	base := st.Predicate.Base
	dir, ok := p.worktrees.GitDir(org, project)
	switch {
	case !fullSHA.MatchString(base):
		blocked.Why = "the proof names no base commit"
		return gates(), nil
	case !ok:
		return nil, errors.New("the Runway's repository clone is not available")
	}
	changed, err := gitOut(ctx, dir, "diff", "--name-only", "--no-renames", "-z", "--end-of-options", base, head, "--")
	if err != nil {
		return nil, fmt.Errorf("reading the final diff: %w", err)
	}
	var hit []string
	globs := p.blocked(org)
	for _, name := range strings.Split(strings.TrimRight(changed, "\x00"), "\x00") {
		if name == "" {
			continue
		}
		if glob, ok := pathguard.BlockedBy("", name, globs); ok {
			hit = append(hit, name+" ("+glob+")")
		}
	}
	blocked.Passed, blocked.Why = len(hit) == 0, capWhy("the diff changes blocked paths: "+strings.Join(hit, ", "))
	if blocked.Passed {
		blocked.Why = ""
	}
	return gates(), nil
}
