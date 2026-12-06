package review

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ar4mirez/lucy/internal/eventstore"
)

// StreamPrefix starts each org's review stream.
const StreamPrefix = "review/"

// Stream is org's review stream.
func Stream(org string) string { return StreamPrefix + org }

// Completed records a review of a run's commit: its findings, or why it failed.
type Completed struct {
	Run        string     `json:"run"`
	Commit     string     `json:"commit"`
	Model      string     `json:"model"`
	Family     string     `json:"family"`
	SameFamily bool       `json:"same_family,omitempty"` // the reviewer's family is the implementer's
	Security   bool       `json:"security,omitempty"`    // the security lens applied
	Findings   []Finding  `json:"findings,omitempty"`
	Blockers   int        `json:"blockers"`
	Tokens     int64      `json:"tokens"`
	Error      string     `json:"error,omitempty"`   // when the review failed: why; the gate fails to the owner
	Failure    string     `json:"failure,omitempty"` // when the review failed: its kind (FailBudget, FailUnavailable or FailAnswer)
	Docs       *DocsCheck `json:"docs,omitempty"`    // the docs check, when the Runway has one; its stale documents are findings
	Pack       *PackFiles `json:"pack,omitempty"`    // which paths the reviewed pack held; nil when it held none
}

// maxPackPaths bounds each list of a PackFiles.
const maxPackPaths = 100

// PackFiles records full files, paths whose diff had no full file, referenced unchanged files
// and paths with linked passages. Each list holds at most maxPackPaths paths; Unlisted counts the rest.
type PackFiles struct {
	Full       []string `json:"full,omitempty"`
	DiffOnly   []string `json:"diff_only,omitempty"`
	Linked     []string `json:"linked,omitempty"`
	Referenced []string `json:"referenced,omitempty"`
	Unlisted   int      `json:"unlisted,omitempty"`
}

// EventType and EventVersion implement eventstore.Payload.
func (Completed) EventType() string { return "review.completed" }
func (Completed) EventVersion() int { return 1 }

// Payloads are the review's events.
func Payloads() []eventstore.Payload { return []eventstore.Payload{Completed{}} }

// Passed reports whether the review lets the commit be pushed: it ran, and found no blocker.
func (c Completed) Passed() bool { return c.Error == "" && c.Blockers == 0 }

// Projector keeps each run's latest review of each commit.
type Projector struct{}

// Name implements eventstore.Projector.
func (Projector) Name() string { return "review_results" }

// Version implements eventstore.Projector.
func (Projector) Version() int { return 1 }

// Reset implements eventstore.Projector.
func (Projector) Reset(ctx context.Context, tx eventstore.Execer) error {
	for _, q := range []string{
		`DROP TABLE IF EXISTS review_results`,
		`CREATE TABLE review_results (org TEXT NOT NULL, run TEXT NOT NULL, commit_sha TEXT NOT NULL, result TEXT NOT NULL,
			seq INTEGER NOT NULL, PRIMARY KEY (org, run, commit_sha))`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// Apply implements eventstore.Projector.
func (Projector) Apply(ctx context.Context, tx eventstore.Execer, e eventstore.Event) error {
	if e.Type != (Completed{}).EventType() {
		return nil
	}
	org, ok := strings.CutPrefix(e.Stream, StreamPrefix)
	if !ok || org == "" {
		return fmt.Errorf("review: %s on stream %q", e.Type, e.Stream)
	}
	var c Completed
	if err := json.Unmarshal(e.Payload, &c); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO review_results (org, run, commit_sha, result, seq) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (org, run, commit_sha) DO UPDATE SET result = excluded.result, seq = excluded.seq`, org, c.Run, c.Commit, string(e.Payload), e.Seq)
	return err
}

// Querier reads the store.
type Querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Latest returns the latest review of run's commit, and whether there is one.
func Latest(ctx context.Context, q Querier, org, run, commit string) (Completed, bool, error) {
	c, _, ok, err := LatestSeq(ctx, q, org, run, commit)
	return c, ok, err
}

// LatestSeq is Latest with the seq of the review's event.
func LatestSeq(ctx context.Context, q Querier, org, run, commit string) (Completed, int64, bool, error) {
	var res string
	var seq int64
	err := q.QueryRowContext(ctx, `SELECT result, seq FROM review_results WHERE org = ? AND run = ? AND commit_sha = ?`, org, run, commit).Scan(&res, &seq)
	if errors.Is(err, sql.ErrNoRows) {
		return Completed{}, 0, false, nil
	}
	if err != nil {
		return Completed{}, 0, false, err
	}
	var c Completed
	if err := json.Unmarshal([]byte(res), &c); err != nil {
		return Completed{}, 0, false, err
	}
	return c, seq, true, nil
}
