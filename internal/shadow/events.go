package shadow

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
	"github.com/ar4mirez/lucy/internal/pathguard"
)

// StreamPrefix starts each org's shadow stream.
const StreamPrefix = "shadow/"

// Stream is org's shadow stream.
func Stream(org string) string { return StreamPrefix + org }

// Imported records one task of the existing supervisor, as an import read it.
type Imported struct {
	Task   Task   `json:"task"`
	Digest string `json:"digest"` // hex SHA-256 of the task as recorded, to tell a re-import apart
}

// EventType and EventVersion implement eventstore.Payload.
func (Imported) EventType() string { return "shadow.task_imported" }
func (Imported) EventVersion() int { return 1 }

// Payloads are shadow mode's events, for an eventstore.Registry.
func Payloads() []eventstore.Payload { return []eventstore.Payload{Imported{}, Replayed{}} }

// Digest is a task's digest, over its canonical JSON.
func Digest(t Task) string {
	b, _ := json.Marshal(t) // a Task always encodes
	d := sha256.Sum256(b)
	return hex.EncodeToString(d[:])
}

// Projector keeps the imported tasks and their latest replays.
type Projector struct{}

// Name implements eventstore.Projector.
func (Projector) Name() string { return "shadow_tasks" }

// Version implements eventstore.Projector.
func (Projector) Version() int { return 2 }

// Reset implements eventstore.Projector.
func (Projector) Reset(ctx context.Context, tx eventstore.Execer) error {
	for _, q := range []string{
		`DROP TABLE IF EXISTS shadow_tasks`,
		`DROP TABLE IF EXISTS shadow_replays`,
		`CREATE TABLE shadow_replays (org TEXT NOT NULL, task TEXT NOT NULL, digest TEXT NOT NULL, engine INTEGER NOT NULL,
			verdict TEXT NOT NULL, points TEXT NOT NULL, seq INTEGER NOT NULL, PRIMARY KEY (org, task))`,
		`CREATE TABLE shadow_tasks (org TEXT NOT NULL, task TEXT NOT NULL, class TEXT NOT NULL, posture TEXT NOT NULL,
			actions INTEGER NOT NULL, digest TEXT NOT NULL, seq INTEGER NOT NULL, PRIMARY KEY (org, task))`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// Apply implements eventstore.Projector.
func (Projector) Apply(ctx context.Context, tx eventstore.Execer, e eventstore.Event) error {
	if e.Type != (Imported{}).EventType() && e.Type != (Replayed{}).EventType() {
		return nil
	}
	org, ok := strings.CutPrefix(e.Stream, StreamPrefix)
	if !ok || org == "" {
		return fmt.Errorf("shadow: %s on stream %q", e.Type, e.Stream)
	}
	if e.Type == (Replayed{}).EventType() {
		var r Replayed
		if err := json.Unmarshal(e.Payload, &r); err != nil {
			return err
		}
		points, err := json.Marshal(r.Points)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO shadow_replays (org, task, digest, engine, verdict, points, seq) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (org, task) DO UPDATE SET digest = excluded.digest, engine = excluded.engine, verdict = excluded.verdict,
			points = excluded.points, seq = excluded.seq`, org, r.Task, r.Digest, r.Engine, r.Verdict, string(points), e.Seq)
		return err
	}
	var p Imported
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO shadow_tasks (org, task, class, posture, actions, digest, seq) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		org, p.Task.ID, p.Task.Class, p.Task.Posture, len(p.Task.Actions), p.Digest, e.Seq)
	return err
}

// Row is an imported task, as listed.
type Row struct {
	Org, Task, Class, Posture string
	Actions                   int
	Seq                       int64
}

// Querier reads the store.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// List lists the imported tasks, of org when it is not empty, by org, class and task.
func List(ctx context.Context, q Querier, org string) ([]Row, error) {
	rows, err := q.QueryContext(ctx, `SELECT org, task, class, posture, actions, seq FROM shadow_tasks
		WHERE ? = '' OR org = ? ORDER BY org, class, task`, org, org)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	var out []Row
	for rows.Next() {
		var r Row
		if err := rows.Scan(&r.Org, &r.Task, &r.Class, &r.Posture, &r.Actions, &r.Seq); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Outcome is what an import did with one task.
type Outcome string

// Import outcomes.
const (
	Recorded  Outcome = "recorded"  // a new task, recorded
	Unchanged Outcome = "unchanged" // the same task was imported before: nothing recorded
)

// ErrConflict is an import of a task id already imported with other contents.
var ErrConflict = errors.New("shadow: the task was imported before with other contents")

// ErrUnknownOrg is an import for an org the daemon's config does not admit.
var ErrUnknownOrg = errors.New("shadow: no admitted Airspace for the org")

// Recorder records imports, and their replays, in the daemon's log.
type Recorder struct {
	Store *eventstore.Store
	// Known reports whether org has an admitted Airspace: shadow mode never records another org's
	// tasks.
	Known func(org string) bool
	// ReplayDir holds each replay's simulated world while it runs, removed through Guard after it;
	// it must be a Scratch root of Guard, outside any git work tree. With either unset, nothing is
	// replayed.
	ReplayDir string
	Guard     *pathguard.Guard
}

// Import validates t again and records it, once: the same task again is Unchanged, and a task id
// imported before with other contents is ErrConflict.
func (r *Recorder) Import(ctx context.Context, actor string, t Task) (Outcome, error) {
	if err := Validate(t); err != nil {
		return "", err
	}
	if r.Known == nil || !r.Known(t.Org) {
		return "", fmt.Errorf("%w %q", ErrUnknownOrg, t.Org)
	}
	digest := Digest(t)
	var out Outcome
	err := r.Store.Update(ctx, func(tx *eventstore.Tx) error {
		var prev string
		err := tx.QueryRowContext(ctx, `SELECT digest FROM shadow_tasks WHERE org = ? AND task = ?`, t.Org, t.ID).Scan(&prev)
		switch {
		case err == nil && prev == digest:
			out = Unchanged
			return nil
		case err == nil:
			return ErrConflict
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		if _, err := tx.Append(ctx, Stream(t.Org), eventstore.AnyVersion, actor, Imported{Task: t, Digest: digest}); err != nil {
			return err
		}
		out = Recorded
		return nil
	})
	return out, err
}

// ReplayTask replays org's imported task unless its latest replay is by this Engine of the same
// contents, and records the replay as shadow.task_replayed. It returns the task's verdict.
func (r *Recorder) ReplayTask(ctx context.Context, actor, org, id string) (string, error) {
	if r.ReplayDir == "" || r.Guard == nil {
		return "", errors.New("shadow: this daemon replays nothing")
	}
	t, seq, err := r.task(ctx, org, id)
	if err != nil {
		return "", err
	}
	digest := Digest(t)
	var verdict, have string
	var engine int
	err = r.Store.QueryRowContext(ctx, `SELECT verdict, digest, engine FROM shadow_replays WHERE org = ? AND task = ?`, org, id).Scan(&verdict, &have, &engine)
	if err == nil && have == digest && engine == Engine {
		return verdict, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	rp, err := Replay(ctx, r.ReplayDir, r.Guard, t)
	if err != nil {
		return "", fmt.Errorf("shadow: replay task %s (imported at seq %d): %w", id, seq, err)
	}
	if _, err := r.Store.Append(ctx, Stream(org), eventstore.AnyVersion, actor, rp); err != nil {
		return "", err
	}
	return rp.Verdict, nil
}

// ReplayBatch is the most tasks one shadow.replay call replays, so that a call fits well inside
// the API's call timeout; the caller calls again while tasks remain.
const ReplayBatch = 20

// ReplayAll replays up to limit imported tasks of org (every org's when empty) that no replay by
// this Engine covers, and returns how many it replayed and how many no replay covers after it.
func (r *Recorder) ReplayAll(ctx context.Context, actor, org string, limit int) (replayed, remaining int, err error) {
	rows, err := r.Store.QueryContext(ctx, `SELECT t.org, t.task FROM shadow_tasks t LEFT JOIN shadow_replays p ON p.org = t.org AND p.task = t.task
		WHERE (? = '' OR t.org = ?) AND (p.task IS NULL OR p.engine != ? OR p.digest != t.digest) ORDER BY t.org, t.task`, org, org, Engine)
	if err != nil {
		return 0, 0, err
	}
	var todo [][2]string
	for rows.Next() {
		var o, t string
		if err := rows.Scan(&o, &t); err != nil {
			_ = rows.Close() // the scan error is what matters
			return 0, 0, err
		}
		todo = append(todo, [2]string{o, t})
	}
	if err := rows.Close(); err != nil {
		return 0, 0, err
	}
	for i, k := range todo[:min(max(limit, 0), len(todo))] {
		if _, err := r.ReplayTask(ctx, actor, k[0], k[1]); err != nil {
			return i, len(todo) - i, err
		}
		replayed++
	}
	return replayed, len(todo) - replayed, nil
}

// task reads an imported task back from its shadow.task_imported event.
func (r *Recorder) task(ctx context.Context, org, id string) (Task, int64, error) {
	var seq int64
	if err := r.Store.QueryRowContext(ctx, `SELECT seq FROM shadow_tasks WHERE org = ? AND task = ?`, org, id).Scan(&seq); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Task{}, 0, fmt.Errorf("%w: no imported task %s/%s", ErrRefused, org, id)
		}
		return Task{}, 0, err
	}
	evs, err := r.Store.ReadAfter(ctx, seq-1, 1)
	if err != nil {
		return Task{}, 0, err
	}
	if len(evs) != 1 || evs[0].Seq != seq || evs[0].Type != (Imported{}).EventType() {
		return Task{}, 0, fmt.Errorf("shadow: the event at seq %d is not task %s/%s's import", seq, org, id)
	}
	var p Imported
	if err := json.Unmarshal(evs[0].Payload, &p); err != nil {
		return Task{}, 0, err
	}
	return p.Task, seq, nil
}
