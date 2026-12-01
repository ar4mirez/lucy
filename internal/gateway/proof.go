package gateway

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/proof"
)

// Signer gives the gateway its org's proof signing key (LUCY-VAL-007): lucy's per-org vault. The
// key never leaves the gateway.
type Signer interface {
	ProofKey(org string) (ed25519.PrivateKey, error)
}

// The gateway's own paths, for the daemon alone: no route can be named _lucy, since a route's
// name is a plain label.
const (
	ProofKeyPath  = "/_lucy/proof/key"
	ProofSignPath = "/_lucy/proof/sign"
)

// ProofKey is the gateway's answer on its proof paths: the key it signs with and, from
// ProofSignPath, the signature.
type ProofKey struct {
	KeyID     string `json:"key_id"`
	PublicKey string `json:"public_key"`          // base64, raw Ed25519
	Signature string `json:"signature,omitempty"` // base64
}

// proof serves the gateway's proof paths: only for a request with the daemon's proof capability for
// this org (capability.IssueProof), and it signs only a DSSE encoding of an in-toto statement.
func (g *Gateway) proof(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	path := r.URL.EscapedPath()
	want := map[string]string{ProofKeyPath: http.MethodGet, ProofSignPath: http.MethodPost}[path]
	deny := func(status int, reason string) {
		_ = g.cfg.Recorder.Deny(ctx, g.cfg.Org, Denied{Route: capability.ProofRoute, Method: clip(r.Method, MaxMethod), Path: path, Reason: reason})
		http.Error(w, "lucy gateway: "+reason, status)
	}
	switch {
	case r.Method != want:
		deny(http.StatusMethodNotAllowed, "the proof path takes "+want)
		return
	case g.cfg.Signer == nil:
		deny(http.StatusNotFound, "this gateway signs no proofs")
		return
	}
	token := r.Header.Get(CapabilityHeader)
	if token == "" {
		deny(http.StatusUnauthorized, "the request carries no capability")
		return
	}
	ok, err := g.cfg.Recorder.Verify(ctx, g.cfg.Org, Use{Route: capability.ProofRoute, Method: r.Method, Path: path, Upstream: "_lucy", Capability: token})
	if err != nil {
		http.Error(w, "lucy gateway: the request's capability could not be checked", http.StatusServiceUnavailable)
		return
	}
	if !ok {
		http.Error(w, "lucy gateway: the request's capability is refused", http.StatusForbidden)
		return
	}
	var msg []byte
	if path == ProofSignPath {
		msg, err = io.ReadAll(io.LimitReader(r.Body, int64(proof.MaxPayload)+512))
		if err != nil || !proof.IsInTotoPAE(msg) {
			deny(http.StatusBadRequest, "the gateway signs only a DSSE encoding of an in-toto statement")
			return
		}
	}
	key, err := g.cfg.Signer.ProofKey(g.cfg.Org)
	if err != nil {
		deny(http.StatusBadGateway, "the org's proof key is unavailable")
		return
	}
	defer clear(key)
	pub := key.Public().(ed25519.PublicKey)
	out := ProofKey{KeyID: proof.KeyID(pub), PublicKey: base64.StdEncoding.EncodeToString(pub)}
	if msg != nil {
		out.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(key, msg))
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// verifyProof checks the daemon's proof capability for org: refused unless it is a proof
// capability, and the refusal recorded.
func (s *StoreRecorder) verifyProof(ctx context.Context, org string, u Use) (bool, error) {
	if e := orgLabel(org); e != "" {
		return false, errors.New("gateway: org " + org + " " + e)
	}
	var c capability.Capability
	var cerr error
	if s.Capabilities == nil {
		cerr = errors.New("this daemon verifies no capabilities")
	} else if c, cerr = s.Capabilities.Verify(ctx, u.Capability, org, capability.ProofRoute); cerr == nil && !c.IsProof() {
		cerr = capability.ErrScope
	}
	if cerr == nil {
		return true, nil
	}
	d := Denied{Route: capability.ProofRoute, Method: u.Method, Path: u.Path, Reason: "capability refused: " + capabilityReason(cerr), Run: c.Run, Capability: c.ID}
	if _, err := s.Store.Append(ctx, Stream(org), eventstore.AnyVersion, actor(org).ID, d); err != nil {
		return false, err
	}
	return false, nil
}
