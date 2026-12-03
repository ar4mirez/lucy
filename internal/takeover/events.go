// Package takeover keeps the takeover record (D17, LUCY-RUN-012): which task class of which org
// lucy holds, on what evidence, by whose word and since when. There is one record per org and
// class, event-sourced on the stream takeover/<org>/<class> (takeover.taken, takeover.suspended,
// takeover.handed_back), and a projection rebuilt from the log.
//
// A record is held, suspended (with why) or handed back. Taking a suspended or handed-back class
// again is a new takeover, which checks the evidence again. The takeover gate (Gate) reads the
// record at a Flight's dispatch, a run's checkout, push and proof, a merge and every forge call.
package takeover

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/eventstore"
)

// StreamPrefix starts each record's stream.
const StreamPrefix = "takeover/"

// Stream is the stream of org's record of class.
func Stream(org, class string) string { return StreamPrefix + org + "/" + class }

// The states of a record.
const (
	Held       = "held"        // lucy holds the class
	Suspended  = "suspended"   // the class's evidence regressed: no new dispatch
	HandedBack = "handed_back" // the owner handed the class back
)

// Runway is one Runway a takeover covers, as it was resolved at take time.
type Runway struct {
	Name       string `json:"name"`
	Repository string `json:"repository"` // owner/name on the forge
	Remote     string `json:"remote"`     // the remote, as resolved at take time
	Branch     string `json:"branch"`     // the branch changes land on, whose required checks were read
	// Posture is the posture the Runway's own config sets; empty when it sets none.
	Posture        string   `json:"posture,omitempty"`
	RequiredChecks []string `json:"required_checks"` // the checks the forge requires on Branch
}

// Evidence is what a takeover was decided on, as it stood at take time.
type Evidence struct {
	Shadow  ShadowEvidence  `json:"shadow"`
	Bench   BenchEvidence   `json:"bench"`
	Sandbox SandboxEvidence `json:"sandbox"`
}

// ShadowEvidence is the class's shadow report: its imported tasks by verdict.
type ShadowEvidence struct {
	Tasks       int    `json:"tasks"`
	Matching    int    `json:"matching"`
	Stricter    int    `json:"stricter"`
	Different   int    `json:"different"`
	Looser      int    `json:"looser"`
	NotReplayed int    `json:"not_replayed"`
	Failed      int    `json:"failed"`
	Verdict     string `json:"verdict"`
}

// BenchEvidence is the class's validation benchmark under the org's takeover gate.
type BenchEvidence struct {
	Cases         int  `json:"cases"`
	Blocking      int  `json:"blocking"`
	Caught        int  `json:"caught"`
	CaughtPercent int  `json:"caught_percent"` // the gate's
	MinCaught     int  `json:"min_caught"`     // the gate's
	Open          bool `json:"open"`
}

// SandboxEvidence is the org's Sandbox binding that opened.
type SandboxEvidence struct {
	Binding string `json:"binding"` // the AdapterBinding's id
	Type    string `json:"type"`    // its provider type
}

// Taken records a takeover: lucy holds the class from here on. Who took it and when are the
// event's actor and time.
type Taken struct {
	Org      string   `json:"org"`
	Class    string   `json:"class"`
	Shape    string   `json:"shape"`
	Posture  string   `json:"posture"` // the ceiling: no flight of the class merges under a looser one
	Runways  []Runway `json:"runways"`
	Evidence Evidence `json:"evidence"`
	Reason   string   `json:"reason"` // the owner's, why
}

// SuspendedEvent records that a held class's evidence regressed, checked again at a dispatch: no
// new dispatch and no merge until it is taken again. In-flight work continues, and the owner is
// asked.
type SuspendedEvent struct {
	Why string `json:"why"`
	// Evidence is the class's evidence as it stood when it failed; absent when not recorded.
	Evidence *Evidence `json:"evidence,omitempty"`
}

// HandedBackEvent records that the owner handed the class back: lucy holds it no longer.
type HandedBackEvent struct {
	Reason string `json:"reason,omitempty"`
}

// EventType and EventVersion implement eventstore.Payload.
func (Taken) EventType() string           { return "takeover.taken" }
func (Taken) EventVersion() int           { return 1 }
func (SuspendedEvent) EventType() string  { return "takeover.suspended" }
func (SuspendedEvent) EventVersion() int  { return 1 }
func (HandedBackEvent) EventType() string { return "takeover.handed_back" }
func (HandedBackEvent) EventVersion() int { return 1 }

// Payloads are the takeover record's events.
func Payloads() []eventstore.Payload {
	return []eventstore.Payload{Taken{}, SuspendedEvent{}, HandedBackEvent{}, HandbackFlight{}, HandbackCompleted{}}
}

// Projector keeps each org and class's record.
type Projector struct{}

// Name implements eventstore.Projector.
func (Projector) Name() string { return "takeover" }

// Version implements eventstore.Projector.
func (Projector) Version() int { return 2 }

// Reset implements eventstore.Projector.
func (Projector) Reset(ctx context.Context, tx eventstore.Execer) error {
	for _, q := range []string{
		`DROP TABLE IF EXISTS takeover_records`,
		`CREATE TABLE takeover_records (org TEXT NOT NULL, class TEXT NOT NULL, state TEXT NOT NULL, why TEXT NOT NULL,
			record TEXT NOT NULL, taken_seq INTEGER NOT NULL, taken_at TEXT NOT NULL, taken_by TEXT NOT NULL,
			changed_seq INTEGER NOT NULL, changed_at TEXT NOT NULL, changed_by TEXT NOT NULL,
			handback_complete INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (org, class))`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// Apply implements eventstore.Projector. A takeover replaces the class's record whole; a
// suspension applies only to a held record, and a handback to a held or suspended one.
func (Projector) Apply(ctx context.Context, tx eventstore.Execer, e eventstore.Event) error {
	rest, ok := strings.CutPrefix(e.Stream, StreamPrefix)
	if !ok {
		return nil
	}
	org, class, ok := strings.Cut(rest, "/")
	if !ok {
		return nil
	}
	at := e.Time.UTC().Format(time.RFC3339Nano)
	switch e.Type {
	case (Taken{}).EventType():
		_, err := tx.ExecContext(ctx, `INSERT INTO takeover_records (org, class, state, why, record, taken_seq, taken_at, taken_by,
			changed_seq, changed_at, changed_by) VALUES (?, ?, ?, '', ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (org, class) DO UPDATE SET state = excluded.state, why = '', record = excluded.record,
			handback_complete = 0, taken_seq = excluded.taken_seq, taken_at = excluded.taken_at, taken_by = excluded.taken_by,
			changed_seq = excluded.changed_seq, changed_at = excluded.changed_at, changed_by = excluded.changed_by`,
			org, class, Held, string(e.Payload), e.Seq, at, e.Actor, e.Seq, at, e.Actor)
		return err
	case (SuspendedEvent{}).EventType():
		var s SuspendedEvent
		if err := json.Unmarshal(e.Payload, &s); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE takeover_records SET state = ?, why = ?, changed_seq = ?, changed_at = ?, changed_by = ?
			WHERE org = ? AND class = ? AND state = ?`, Suspended, s.Why, e.Seq, at, e.Actor, org, class, Held)
		return err
	case (HandbackCompleted{}).EventType():
		_, err := tx.ExecContext(ctx, `UPDATE takeover_records SET handback_complete = 1 WHERE org = ? AND class = ? AND state = ?`,
			org, class, HandedBack)
		return err
	case (HandedBackEvent{}).EventType():
		var h HandedBackEvent
		if err := json.Unmarshal(e.Payload, &h); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE takeover_records SET state = ?, why = ?, changed_seq = ?, changed_at = ?, changed_by = ?
			WHERE org = ? AND class = ? AND state IN (?, ?)`, HandedBack, h.Reason, e.Seq, at, e.Actor, org, class, Held, Suspended)
		return err
	}
	return nil
}

// Record is one org and class's takeover record, as the projection holds it.
type Record struct {
	Taken
	State            string
	Why              string // suspended: why; handed back: the reason given, if any
	TakenSeq         int64
	TakenAt          time.Time
	TakenBy          string
	ChangedSeq       int64 // the record's last event: the takeover itself while it is held
	ChangedAt        time.Time
	ChangedBy        string
	HandbackComplete bool
}

// Querier reads the store.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// List returns the records, of org or every org when org is "", by org and class.
func List(ctx context.Context, q Querier, org string) ([]Record, error) {
	return query(ctx, q, `WHERE ? = '' OR org = ?`, org, org)
}

// PendingHandbacks returns the handed-back records whose grounding is incomplete.
func PendingHandbacks(ctx context.Context, q Querier) ([]Record, error) {
	return query(ctx, q, `WHERE state = ? AND handback_complete = 0`, HandedBack)
}

// Get returns org's record of class, and false when there is none.
func Get(ctx context.Context, q Querier, org, class string) (Record, bool, error) {
	rs, err := query(ctx, q, `WHERE org = ? AND class = ?`, org, class)
	if err != nil || len(rs) == 0 {
		return Record{}, false, err
	}
	return rs[0], true, nil
}

func query(ctx context.Context, q Querier, where string, args ...any) ([]Record, error) {
	rows, err := q.QueryContext(ctx, `SELECT state, why, record, taken_seq, taken_at, taken_by, changed_seq, changed_at, changed_by, handback_complete
		FROM takeover_records `+where+` ORDER BY org, class`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	var out []Record
	for rows.Next() {
		var r Record
		var rec, takenAt, changedAt string
		if err := rows.Scan(&r.State, &r.Why, &rec, &r.TakenSeq, &takenAt, &r.TakenBy, &r.ChangedSeq, &changedAt, &r.ChangedBy, &r.HandbackComplete); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(rec), &r.Taken); err != nil {
			return nil, err
		}
		if r.TakenAt, err = time.Parse(time.RFC3339Nano, takenAt); err != nil {
			return nil, err
		}
		if r.ChangedAt, err = time.Parse(time.RFC3339Nano, changedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ErrChanged is returned by Take when the class's record changed while its evidence was checked.
var ErrChanged = errors.New("takeover: the class's record changed while the evidence was checked; take it again")
