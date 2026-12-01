package proof

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ar4mirez/lucy/internal/eventstore"
)

// StreamPrefix starts each org's proof stream.
const StreamPrefix = "proof/"

// Stream is org's proof stream.
func Stream(org string) string { return StreamPrefix + org }

// KeyRecorded records a public key the org's gateway signed with, the first time the daemon saw it.
// Every key that ever signed stays listed.
type KeyRecorded struct {
	KeyID     string `json:"key_id"`
	PublicKey string `json:"public_key"` // base64, raw Ed25519
}

// KeyRevoked records the owner revoking a key: it signs no new proof, and its proofs count for
// nothing from then on.
type KeyRevoked struct {
	KeyID  string `json:"key_id"`
	Reason string `json:"reason,omitempty"`
}

// Signed records a run's proof: the bundle, as signed.
type Signed struct {
	Run      string `json:"run"`
	Commit   string `json:"commit"`
	KeyID    string `json:"key_id"`
	Decision int64  `json:"decision"` // the push policy decision it proves
	Bundle   string `json:"bundle"`   // the Sigstore bundle's JSON
}

// Failed records a cleared push whose proof could not be signed: the push was not cleared.
type Failed struct {
	Run      string `json:"run"`
	Commit   string `json:"commit"`
	Decision int64  `json:"decision"`
	Reason   string `json:"reason"`
}

// EventType and EventVersion implement eventstore.Payload.
func (KeyRecorded) EventType() string { return "proof.key" }
func (KeyRecorded) EventVersion() int { return 1 }
func (KeyRevoked) EventType() string  { return "proof.key_revoked" }
func (KeyRevoked) EventVersion() int  { return 1 }
func (Signed) EventType() string      { return "proof.signed" }
func (Signed) EventVersion() int      { return 1 }
func (Failed) EventType() string      { return "proof.failed" }
func (Failed) EventVersion() int      { return 1 }

// Payloads are the proof events.
func Payloads() []eventstore.Payload {
	return []eventstore.Payload{KeyRecorded{}, KeyRevoked{}, Signed{}, Failed{}}
}

// Projector keeps each org's keys and each run's latest proof of each commit.
type Projector struct{}

// Name implements eventstore.Projector.
func (Projector) Name() string { return "proof" }

// Version implements eventstore.Projector.
func (Projector) Version() int { return 1 }

// Reset implements eventstore.Projector.
func (Projector) Reset(ctx context.Context, tx eventstore.Execer) error {
	for _, q := range []string{
		`DROP TABLE IF EXISTS proof_keys`,
		`DROP TABLE IF EXISTS proofs`,
		`CREATE TABLE proof_keys (org TEXT NOT NULL, key_id TEXT NOT NULL, public_key TEXT NOT NULL, seq INTEGER NOT NULL,
			revoked INTEGER NOT NULL DEFAULT 0, reason TEXT NOT NULL DEFAULT '', PRIMARY KEY (org, key_id))`,
		`CREATE TABLE proofs (org TEXT NOT NULL, run TEXT NOT NULL, commit_sha TEXT NOT NULL, key_id TEXT NOT NULL,
			decision INTEGER NOT NULL, bundle TEXT NOT NULL, seq INTEGER NOT NULL, PRIMARY KEY (org, run, commit_sha))`,
		`CREATE INDEX proofs_commit ON proofs (org, commit_sha)`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// Apply implements eventstore.Projector.
func (Projector) Apply(ctx context.Context, tx eventstore.Execer, e eventstore.Event) error {
	org, ok := strings.CutPrefix(e.Stream, StreamPrefix)
	if !ok || org == "" {
		return nil
	}
	switch e.Type {
	case KeyRecorded{}.EventType():
		var k KeyRecorded
		if err := json.Unmarshal(e.Payload, &k); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO proof_keys (org, key_id, public_key, seq) VALUES (?, ?, ?, ?)
			ON CONFLICT (org, key_id) DO NOTHING`, org, k.KeyID, k.PublicKey, e.Seq)
		return err
	case KeyRevoked{}.EventType():
		var k KeyRevoked
		if err := json.Unmarshal(e.Payload, &k); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE proof_keys SET revoked = 1, reason = ? WHERE org = ? AND key_id = ?`, k.Reason, org, k.KeyID)
		return err
	case Signed{}.EventType():
		var s Signed
		if err := json.Unmarshal(e.Payload, &s); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO proofs (org, run, commit_sha, key_id, decision, bundle, seq) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (org, run, commit_sha) DO UPDATE SET key_id = excluded.key_id, decision = excluded.decision,
			bundle = excluded.bundle, seq = excluded.seq`, org, s.Run, s.Commit, s.KeyID, s.Decision, s.Bundle, e.Seq)
		return err
	}
	return nil
}

// Querier reads the store.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// KeyInfo is one key the org recorded.
type KeyInfo struct {
	Key
	Seq    int64
	Reason string
}

// Keys returns every key org recorded, oldest first.
func Keys(ctx context.Context, q Querier, org string) ([]KeyInfo, error) {
	rows, err := q.QueryContext(ctx, `SELECT key_id, public_key, seq, revoked, reason FROM proof_keys WHERE org = ? ORDER BY seq`, org)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	var out []KeyInfo
	for rows.Next() {
		var k KeyInfo
		var pub string
		if err := rows.Scan(&k.ID, &pub, &k.Seq, &k.Revoked, &k.Reason); err != nil {
			return nil, err
		}
		raw, err := base64.StdEncoding.DecodeString(pub)
		if err != nil || len(raw) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("proof: org %s's recorded key %s is damaged", org, k.ID)
		}
		k.Public = ed25519.PublicKey(raw)
		out = append(out, k)
	}
	return out, rows.Err()
}

// KeySet returns org's recorded keys by id, for Verify.
func KeySet(ctx context.Context, q Querier, org string) (map[string]Key, error) {
	ks, err := Keys(ctx, q, org)
	if err != nil {
		return nil, err
	}
	out := map[string]Key{}
	for _, k := range ks {
		out[k.ID] = k.Key
	}
	return out, nil
}

// Proof is one recorded proof.
type Proof struct {
	Run, Commit, KeyID string
	Decision, Seq      int64
	Bundle             string
}

// ErrNone is a lookup that found no proof.
var ErrNone = errors.New("proof: no proof is recorded")

// ForRun returns run's latest proof.
func ForRun(ctx context.Context, q Querier, org, run string) (Proof, error) {
	return one(ctx, q, `SELECT run, commit_sha, key_id, decision, seq, bundle FROM proofs WHERE org = ? AND run = ? ORDER BY seq DESC LIMIT 1`, org, run)
}

// ForCommit returns the latest proof of commit in org.
func ForCommit(ctx context.Context, q Querier, org, commit string) (Proof, error) {
	return one(ctx, q, `SELECT run, commit_sha, key_id, decision, seq, bundle FROM proofs WHERE org = ? AND commit_sha = ? ORDER BY seq DESC LIMIT 1`, org, commit)
}

func one(ctx context.Context, q Querier, query string, args ...any) (Proof, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return Proof{}, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return Proof{}, err
		}
		return Proof{}, ErrNone
	}
	var p Proof
	if err := rows.Scan(&p.Run, &p.Commit, &p.KeyID, &p.Decision, &p.Seq, &p.Bundle); err != nil {
		return Proof{}, err
	}
	return p, rows.Err()
}
