package capability

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/eventstore"
)

// Issued records a token's issue: its SHA-256, never the token.
type Issued struct {
	Digest    string    `json:"digest"` // hex SHA-256 of the token
	Run       string    `json:"run"`
	Fence     int64     `json:"fence"`
	Routes    []string  `json:"routes"`
	ReadOnly  bool      `json:"read_only,omitempty"` // its routes for GET, HEAD and model calls only; absent before it existed, so false
	StartedAt time.Time `json:"started_at,omitzero"` // when the lease's first token was issued
	ExpiresAt time.Time `json:"expires_at"`
}

// PushIssued records a one-shot token and the clearance it may deliver.
type PushIssued struct {
	Issued
	Push PushBinding `json:"push"`
}

func (PushIssued) EventVersion() int { return 2 }

// Revoked records a token's revocation, by its id.
type Revoked struct {
	ID     string `json:"id"`
	Reason string `json:"reason,omitempty"`
}

// Reissued records that a run's access was started anew after the owner answered the question the
// run was parked on (Issuer.Reissue): ID is the new token's id, in the capability.issued event it
// follows, and Previous the id of the newest token it replaces, whose lease window began at
// PreviousStart. Like every capability event it holds no token. The projection ignores it: the log
// is where the swap is read.
type Reissued struct {
	ID            string    `json:"id"`
	Previous      string    `json:"previous"`
	Run           string    `json:"run"`
	Fence         int64     `json:"fence"`
	Question      string    `json:"question,omitempty"` // the id of the question the owner answered
	PreviousStart time.Time `json:"previous_start,omitzero"`
}

// EventType and EventVersion implement eventstore.Payload.
func (Issued) EventType() string   { return "capability.issued" }
func (Revoked) EventType() string  { return "capability.revoked" }
func (Reissued) EventType() string { return "capability.reissued" }
func (Issued) EventVersion() int   { return 1 }
func (Revoked) EventVersion() int  { return 1 }
func (Reissued) EventVersion() int { return 1 }

// Payloads returns a sample of every event the Issuer appends, for an eventstore.Registry.
func Payloads() []eventstore.Payload {
	return []eventstore.Payload{Issued{}, PushIssued{}, Revoked{}, Reissued{}}
}

// Projector maintains the capabilities table from the "capability/<org>" streams.
type Projector struct{}

// Name implements eventstore.Projector.
func (Projector) Name() string { return "capabilities" }

// Version implements eventstore.Projector.
func (Projector) Version() int { return 4 }

// Reset implements eventstore.Projector.
func (Projector) Reset(ctx context.Context, tx eventstore.Execer) error {
	for _, q := range []string{
		`DROP TABLE IF EXISTS capabilities`,
		`CREATE TABLE capabilities (
			id             TEXT PRIMARY KEY,
			digest         TEXT NOT NULL UNIQUE,
			org            TEXT NOT NULL,
			run            TEXT NOT NULL,
			fence          INTEGER NOT NULL,
			routes         TEXT NOT NULL,
			read_only      INTEGER NOT NULL DEFAULT 0,
			issued_ns      INTEGER NOT NULL,
			start_ns       INTEGER NOT NULL,
			expires_ns     INTEGER NOT NULL,
			push_binding   TEXT NOT NULL DEFAULT '',
			push_decision  INTEGER UNIQUE,
			revoked        INTEGER NOT NULL DEFAULT 0,
			revoked_reason TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX capabilities_issued ON capabilities (issued_ns)`,
		`CREATE INDEX capabilities_run ON capabilities (run, fence)`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// Apply implements eventstore.Projector.
func (Projector) Apply(ctx context.Context, tx eventstore.Execer, e eventstore.Event) error {
	if !strings.HasPrefix(e.Type, "capability.") {
		return nil
	}
	org, ok := strings.CutPrefix(e.Stream, StreamPrefix)
	if !ok || org == "" {
		return fmt.Errorf("capability: %s event on stream %q", e.Type, e.Stream)
	}
	switch e.Type {
	case Issued{}.EventType():
		var p PushIssued
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return err
		}
		if len(p.Digest) < idHexLen {
			return fmt.Errorf("capability: issued event %d has no digest", e.Seq)
		}
		routes, err := json.Marshal(p.Routes)
		if err != nil {
			return err
		}
		start := p.StartedAt
		if start.IsZero() {
			start = e.Time
		}
		var binding string
		var decision any
		if e.TypeVersion == (PushIssued{}).EventVersion() {
			raw, err := json.Marshal(p.Push)
			if err != nil {
				return err
			}
			binding, decision = string(raw), p.Push.Decision
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO capabilities (id, digest, org, run, fence, routes, read_only, issued_ns, start_ns, expires_ns, push_binding, push_decision)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, p.Digest[:idHexLen], p.Digest, org, p.Run, p.Fence, string(routes), p.ReadOnly,
			e.Time.UnixNano(), start.UnixNano(), p.ExpiresAt.UnixNano(), binding, decision)
		return err
	case Revoked{}.EventType():
		var p Revoked
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE capabilities SET revoked = 1, revoked_reason = ? WHERE id = ? AND org = ?`, p.Reason, p.ID, org)
		return err
	}
	return nil
}
