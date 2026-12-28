package bench

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ar4mirez/lucy/internal/eventstore"
)

// StreamPrefix starts each org's benchmark stream.
const StreamPrefix = "bench/"

// Stream is org's benchmark stream.
func Stream(org string) string { return StreamPrefix + org }

// importedV1 is the original case record, before task context could be imported.
type importedV1 struct {
	Case   importCaseV1 `json:"case"`
	Digest string       `json:"digest"`
}

type importCaseV1 struct {
	Org     string    `json:"org"`
	ID      string    `json:"case"`
	Class   string    `json:"class"`
	Runway  string    `json:"runway"`
	Base    string    `json:"base"`
	Head    string    `json:"head"`
	Catches []catchV1 `json:"catches"`
}

type catchV1 struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Blocking bool   `json:"blocking"`
	Check    bool   `json:"check,omitempty"`
}

// importedV2 added task text. All its catches are implicitly correctness catches.
type importedV2 struct {
	Case struct {
		importCaseV1
		Goal       string `json:"goal,omitempty"`
		Acceptance string `json:"acceptance,omitempty"`
	} `json:"case"`
	Digest string `json:"digest"`
}

// importedV3 added catch kinds.
type importedV3 struct {
	Case struct {
		importCaseV1
		Goal       string `json:"goal,omitempty"`
		Acceptance string `json:"acceptance,omitempty"`
		Catches    []struct {
			catchV1
			Kind string `json:"kind,omitempty"`
		} `json:"catches"`
	} `json:"case"`
	Digest string `json:"digest"`
}

// Imported records an imported case and its digest, including issue scoring evidence.
type Imported struct {
	Case   Case   `json:"case"`
	Digest string `json:"digest"`
}

// Engine is the version of lucy's replay of a case: a case replayed by an older engine is replayed
// again.
const Engine = 2

// Finding is one thing lucy's pipeline found replaying a case: untrusted text, data only.
type Finding struct {
	Severity string `json:"severity"`
	File     string `json:"file"`
	Line     int    `json:"line,omitempty"`
	Title    string `json:"title"`
}

// Replayed records one replay of a case through lucy's own pipeline (LUCY-VAL-008): the review's
// findings (the docs check's among them), the public-text lint's findings on its commit messages,
// or why the replay failed, which makes the case not comparable.
type Replayed struct {
	Case       string    `json:"case"`
	Digest     string    `json:"digest"` // the case's ReplayDigest
	Engine     int       `json:"engine"`
	Model      string    `json:"model,omitempty"`
	SameFamily bool      `json:"same_family,omitempty"`
	ReviewSeq  int64     `json:"review_seq,omitempty"` // the review's event (review.completed)
	Findings   []Finding `json:"findings,omitempty"`
	PublicText []string  `json:"public_text,omitempty"`
	Error      string    `json:"error,omitempty"`   // when the replay failed: why
	Failure    string    `json:"failure,omitempty"` // when the replay failed: Transient or Deterministic
}

// Compared is a named configuration's replay. Its findings and failure use the
// ordinary replay format. CostTokens counts the model tokens reported for this attempt,
// including any review retry and docs check.
type Compared struct {
	Replayed
	Configuration Configuration `json:"configuration"`
	CostTokens    int64         `json:"cost_tokens"`
}

// The kinds of a failed replay. A transient one (a spent budget, an unavailable gateway or model, a
// clone not ready yet) is replayed again by the next run; a deterministic one, where the case itself
// does not replay, only by a run that retries failed replays.
const (
	Transient     = "transient"
	Deterministic = "deterministic"
)

// EventType and EventVersion implement eventstore.Payload.
func (importedV1) EventType() string { return "bench.imported" }
func (importedV1) EventVersion() int { return 1 }
func (importedV2) EventType() string { return "bench.imported" }
func (importedV2) EventVersion() int { return 2 }
func (importedV3) EventType() string { return "bench.imported" }
func (importedV3) EventVersion() int { return 3 }
func (Imported) EventType() string   { return "bench.imported" }
func (Imported) EventVersion() int   { return 4 }
func (Replayed) EventType() string   { return "bench.replayed" }
func (Replayed) EventVersion() int   { return 1 }
func (Compared) EventType() string   { return "bench.replayed" }
func (Compared) EventVersion() int   { return 2 }

// Payloads are the benchmark's events.
func Payloads() []eventstore.Payload {
	return []eventstore.Payload{importedV1{}, importedV2{}, importedV3{}, Imported{}, Replayed{}, Compared{}, GateSet{}}
}

// Digest is a case's digest: what an import compares to know the same case again.
func Digest(c Case) string {
	b, _ := json.Marshal(withoutCatchKind(c, Correctness)) // a Case always marshals
	d := sha256.Sum256(b)
	return hex.EncodeToString(d[:])
}

// ReplayDigest ignores scoring updates so they can use the same replay, including one
// recorded before scoring evidence was added.
func ReplayDigest(c Case) string {
	c.Adjudications = nil
	c.Catches = slices.Clone(c.Catches)
	for i := range c.Catches {
		c.Catches[i].Kind, c.Catches[i].Key, c.Catches[i].Anchors = "", "", nil
	}
	return Digest(c)
}

func withoutCatchKind(c Case, kind string) Case {
	first := slices.IndexFunc(c.Catches, func(k Catch) bool { return k.Kind == kind })
	if first < 0 {
		return c
	}
	c.Catches = slices.Clone(c.Catches)
	for i := first; i < len(c.Catches); i++ {
		if c.Catches[i].Kind == kind {
			c.Catches[i].Kind = ""
		}
	}
	return c
}

// Projector keeps each org's imported cases.
type Projector struct{}

// Name implements eventstore.Projector.
func (Projector) Name() string { return "bench" }

// Version implements eventstore.Projector.
func (Projector) Version() int { return 5 }

// Reset implements eventstore.Projector.
func (Projector) Reset(ctx context.Context, tx eventstore.Execer) error {
	for _, q := range []string{
		`DROP TABLE IF EXISTS bench_cases`,
		`CREATE TABLE bench_cases (org TEXT NOT NULL, id TEXT NOT NULL, class TEXT NOT NULL, runway TEXT NOT NULL,
			digest TEXT NOT NULL, record TEXT NOT NULL, seq INTEGER NOT NULL, PRIMARY KEY (org, id))`,
		`DROP TABLE IF EXISTS bench_replays`,
		`CREATE TABLE bench_replays (org TEXT NOT NULL, id TEXT NOT NULL, configuration TEXT NOT NULL,
			digest TEXT NOT NULL, engine INTEGER NOT NULL, record TEXT NOT NULL, seq INTEGER NOT NULL,
			PRIMARY KEY (org, configuration, id))`,
		`DROP TABLE IF EXISTS bench_gates`,
		`CREATE TABLE bench_gates (org TEXT NOT NULL PRIMARY KEY, record TEXT NOT NULL, seq INTEGER NOT NULL)`,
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
	if !ok {
		return nil
	}
	if e.Type == (Replayed{}).EventType() {
		var r Compared
		if err := json.Unmarshal(e.Payload, &r); err != nil {
			return err
		}
		key := ""
		if e.TypeVersion == (Compared{}).EventVersion() {
			if err := ValidateConfigurations([]Configuration{r.Configuration}); err != nil {
				return err
			}
			key = r.Configuration.Key()
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO bench_replays (org, id, configuration, digest, engine, record, seq) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (org, configuration, id) DO UPDATE SET digest = excluded.digest, engine = excluded.engine, record = excluded.record, seq = excluded.seq`,
			org, r.Case, key, r.Digest, r.Engine, string(e.Payload), e.Seq)
		return err
	}
	if e.Type == (GateSet{}).EventType() {
		_, err := tx.ExecContext(ctx, `INSERT INTO bench_gates (org, record, seq) VALUES (?, ?, ?)
			ON CONFLICT (org) DO UPDATE SET record = excluded.record, seq = excluded.seq`, org, string(e.Payload), e.Seq)
		return err
	}
	if e.Type != (Imported{}).EventType() {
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
		ON CONFLICT (org, id) DO UPDATE SET digest = excluded.digest, record = excluded.record, seq = excluded.seq
		WHERE ? >= 2`, org, p.Case.ID, p.Case.Class, p.Case.Runway, p.Digest, string(rec), e.Seq, e.TypeVersion)
	return err
}

// Outcome is what an import of one case did.
type Outcome string

// Outcomes.
const (
	Recorded  Outcome = "recorded"  // a new case or an update to its task text or scoring evidence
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

// Import validates c again and records new cases and changes to task text or scoring evidence.
// Other changes to an existing case return ErrConflict.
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
	if err == nil && prev == digest {
		return Unchanged, nil
	}
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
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
	}
	var out Outcome
	err = r.Store.Update(ctx, func(tx *eventstore.Tx) error {
		var record string
		err := tx.QueryRowContext(ctx, `SELECT digest, record FROM bench_cases WHERE org = ? AND id = ?`, c.Org, c.ID).Scan(&prev, &record)
		if err == nil {
			var old Case
			if err := json.Unmarshal([]byte(record), &old); err != nil {
				return err
			}
			// Preserve the native baseline. A regrade can change blocking labels, but it
			// changes the replay digest so the corrected case requires current evidence.
			baseline := c
			baseline.Goal, baseline.Acceptance = old.Goal, old.Acceptance
			if len(c.Catches) != len(old.Catches) {
				return ErrConflict
			}
			baseline.Catches = slices.Clone(c.Catches)
			for i := range baseline.Catches {
				baseline.Catches[i].Blocking = old.Catches[i].Blocking
			}
			if ReplayDigest(baseline) != ReplayDigest(old) {
				return ErrConflict
			}
			if c.Goal == "" {
				c.Goal = old.Goal
			}
			if c.Acceptance == "" {
				c.Acceptance = old.Acceptance
			}
			digest = Digest(c)
			if digest == prev {
				out = Unchanged
				return nil
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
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

// Replays returns each case's latest ordinary replay, of org or every org when org is "",
// keyed "org/case". Only ordinary replays are evidence for the takeover gate.
func Replays(ctx context.Context, q Querier, org string) (map[string]Replayed, error) {
	query, args := `SELECT org, id, record FROM bench_replays WHERE configuration = ''`, []any{}
	if org != "" {
		query, args = query+` AND org = ?`, append(args, org)
	}
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	out := map[string]Replayed{}
	for rows.Next() {
		var o, id, rec string
		if err := rows.Scan(&o, &id, &rec); err != nil {
			return nil, err
		}
		var r Replayed
		if err := json.Unmarshal([]byte(rec), &r); err != nil {
			return nil, err
		}
		out[o+"/"+id] = r
	}
	return out, rows.Err()
}

// Current reports whether r, when ok, is a replay of c by this engine: c needs no replay.
func Current(c Case, r Replayed, ok bool) bool {
	return ok && r.Digest == ReplayDigest(c) && r.Engine == Engine
}

// Due reports whether c is to be replayed, given its latest replay r when ok: it has no current
// replay, or its current one failed transiently, or failed at all when retryFailed.
func Due(c Case, r Replayed, ok, retryFailed bool) bool {
	return !Current(c, r, ok) || r.Error != "" && (retryFailed || r.Failure == Transient)
}
