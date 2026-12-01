package bench

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ar4mirez/lucy/internal/eventstore"
)

// StreamPrefix starts each org's benchmark stream.
const StreamPrefix = "bench/"

// Stream is org's benchmark stream.
func Stream(org string) string { return StreamPrefix + org }

// Imported records one case, as the import file held it, with its digest.
type Imported struct {
	Case   Case   `json:"case"`
	Digest string `json:"digest"`
}

// EventType and EventVersion implement eventstore.Payload.
func (Imported) EventType() string { return "bench.imported" }
func (Imported) EventVersion() int { return 1 }

// Payloads are the benchmark's events.
func Payloads() []eventstore.Payload { return []eventstore.Payload{Imported{}} }

// Digest is a case's digest: what an import compares to know the same case again.
func Digest(c Case) string {
	b, _ := json.Marshal(c) // a Case always marshals
	d := sha256.Sum256(b)
	return hex.EncodeToString(d[:])
}

// Projector keeps each org's imported cases.
type Projector struct{}

// Name implements eventstore.Projector.
func (Projector) Name() string { return "bench" }

// Version implements eventstore.Projector.
func (Projector) Version() int { return 1 }

// Reset implements eventstore.Projector.
func (Projector) Reset(ctx context.Context, tx eventstore.Execer) error {
	for _, q := range []string{
		`DROP TABLE IF EXISTS bench_cases`,
		`CREATE TABLE bench_cases (org TEXT NOT NULL, id TEXT NOT NULL, class TEXT NOT NULL, runway TEXT NOT NULL,
			digest TEXT NOT NULL, record TEXT NOT NULL, seq INTEGER NOT NULL, PRIMARY KEY (org, id))`,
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
	if !ok || e.Type != (Imported{}).EventType() {
		return nil
	}
	var p Imported
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		return err
	}
	rec, err := json.Marshal(p.Case)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO bench_cases (org, id, class, runway, digest, record, seq) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (org, id) DO NOTHING`, org, p.Case.ID, p.Case.Class, p.Case.Runway, p.Digest, string(rec), e.Seq)
	return err
}

// Outcome is what an import of one case did.
type Outcome string

// Outcomes.
const (
	Recorded  Outcome = "recorded"  // a new case, recorded
	Unchanged Outcome = "unchanged" // the same case was imported before: nothing recorded
)

// Errors from Import.
var (
	ErrConflict      = errors.New("bench: the case was imported before with other contents")
	ErrUnknownOrg    = errors.New("bench: no admitted Airspace for the org")
	ErrNoCommit      = errors.New("bench: lucy's clone of the Runway's repository does not hold the case's commits")
	ErrUnknownRunway = errors.New("bench: the org has no such Runway")
)

// Commits says whether lucy's own bare clone of org's Runway holds commit, and is ErrUnknownRunway
// when org configures no such Runway. It reads only that clone: it never fetches, pushes or touches
// a working copy.
type Commits func(ctx context.Context, org, runway, commit string) error

// NoCommitError is ErrNoCommit for one of a case's commits: Field is "head" or "base", and Err says
// why the clone does not hold it.
type NoCommitError struct {
	Field string
	Err   error
}

func (e *NoCommitError) Error() string {
	return fmt.Sprintf("%v: the %s commit: %v", ErrNoCommit, e.Field, e.Err)
}

func (e *NoCommitError) Unwrap() []error { return []error{ErrNoCommit, e.Err} }

// Recorder records imports.
type Recorder struct {
	Store   *eventstore.Store
	Known   func(org string) bool // the org has an admitted Airspace
	Commits Commits
}

// Import validates c again and records it, once: the same case again is Unchanged, a case id
// imported before with other contents is ErrConflict, a case naming a Runway the org does not
// configure is ErrUnknownRunway, and a case whose commits lucy's clone of the
// Runway's repository does not hold is a *NoCommitError naming the head first, then the base.
func (r *Recorder) Import(ctx context.Context, actor string, c Case) (Outcome, error) {
	if err := Validate(c); err != nil {
		return "", err
	}
	if r.Known == nil || !r.Known(c.Org) {
		return "", fmt.Errorf("%w %q", ErrUnknownOrg, c.Org)
	}
	digest := Digest(c)
	var prev string
	err := r.Store.QueryRowContext(ctx, `SELECT digest FROM bench_cases WHERE org = ? AND id = ?`, c.Org, c.ID).Scan(&prev)
	switch {
	case err == nil && prev == digest:
		return Unchanged, nil
	case err == nil:
		return "", ErrConflict
	case !errors.Is(err, sql.ErrNoRows):
		return "", err
	}
	if r.Commits == nil {
		return "", &NoCommitError{Field: "head", Err: errors.New("this daemon reads no clones")}
	}
	for _, k := range []struct{ field, commit string }{{"head", c.Head}, {"base", c.Base}} {
		if err := r.Commits(ctx, c.Org, c.Runway, k.commit); errors.Is(err, ErrUnknownRunway) {
			return "", fmt.Errorf("%w %q", ErrUnknownRunway, c.Runway)
		} else if err != nil {
			return "", &NoCommitError{Field: k.field, Err: err}
		}
	}
	var out Outcome
	err = r.Store.Update(ctx, func(tx *eventstore.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT digest FROM bench_cases WHERE org = ? AND id = ?`, c.Org, c.ID).Scan(&prev)
		switch {
		case err == nil && prev == digest:
			out = Unchanged
			return nil
		case err == nil:
			return ErrConflict
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		if _, err := tx.Append(ctx, Stream(c.Org), eventstore.AnyVersion, actor, Imported{Case: c, Digest: digest}); err != nil {
			return err
		}
		out = Recorded
		return nil
	})
	return out, err
}

// Querier reads the store.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// List returns the imported cases, of org or every org when org is "", by org and id.
func List(ctx context.Context, q Querier, org string) ([]Case, error) {
	query, args := `SELECT record FROM bench_cases`, []any{}
	if org != "" {
		query, args = query+` WHERE org = ?`, append(args, org)
	}
	rows, err := q.QueryContext(ctx, query+` ORDER BY org, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	var out []Case
	for rows.Next() {
		var rec string
		if err := rows.Scan(&rec); err != nil {
			return nil, err
		}
		var c Case
		if err := json.Unmarshal([]byte(rec), &c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
