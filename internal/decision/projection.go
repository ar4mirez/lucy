package decision

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/takeover"
	"github.com/ar4mirez/lucy/internal/tower"
)

// Projector maintains the decision_catalog table from the Tower's flight streams (task/<org>/<id>),
// the org container streams (sandbox/<org>) and the takeover records (takeover/<org>/<class>). Register it with the store the daemon uses. It
// opens a decision exactly when the Tower or the sandbox starts waiting on the owner, and closes
// it when they stop.
type Projector struct{}

// Name implements eventstore.Projector.
func (Projector) Name() string { return "decision_catalog" }

// Version implements eventstore.Projector.
func (Projector) Version() int { return 8 }

// Reset implements eventstore.Projector.
func (Projector) Reset(ctx context.Context, tx eventstore.Execer) error {
	for _, q := range []string{
		`DROP TABLE IF EXISTS decision_catalog`,
		`CREATE TABLE decision_catalog (
			seq           INTEGER PRIMARY KEY,
			kind          TEXT NOT NULL,
			org           TEXT NOT NULL,
			subject       TEXT NOT NULL,
			ref           INTEGER NOT NULL DEFAULT 0,
			summary       TEXT NOT NULL,
			body          TEXT NOT NULL DEFAULT '',
			lifecycle     TEXT NOT NULL,
			answered_by   TEXT NOT NULL DEFAULT '',
			answered_ns   INTEGER NOT NULL DEFAULT 0,
			superseded_by INTEGER NOT NULL DEFAULT 0,
			opened_ns     INTEGER NOT NULL,
			updated_ns    INTEGER NOT NULL,
			proposal_id   TEXT NOT NULL DEFAULT '',
			proposed_by   TEXT NOT NULL DEFAULT '',
			proposed      TEXT NOT NULL DEFAULT '',
			proposal_cut  INTEGER NOT NULL DEFAULT 0,
			answered_option TEXT NOT NULL DEFAULT '',
			waiting       TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX decision_catalog_open ON decision_catalog (lifecycle, kind, org, subject)`,
		`DROP TABLE IF EXISTS decision_merge_errors`,
		`CREATE TABLE decision_merge_errors (
			org    TEXT NOT NULL,
			flight TEXT NOT NULL,
			errs   INTEGER NOT NULL,
			PRIMARY KEY (org, flight)
		)`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// Apply implements eventstore.Projector.
func (Projector) Apply(ctx context.Context, tx eventstore.Execer, e eventstore.Event) error {
	at := e.Time.UnixNano()
	decode := func(v any) error { return json.Unmarshal(e.Payload, v) }
	supersede := func(kind, org, subject string) error {
		_, err := tx.ExecContext(ctx, `UPDATE decision_catalog SET lifecycle = ?, superseded_by = ?, updated_ns = ?
			WHERE lifecycle = ? AND kind = ? AND org = ? AND subject = ?`, Superseded, e.Seq, at, Open, kind, org, subject)
		return err
	}
	open := func(kind, org, subject string, ref int64, summary, body string) error {
		// A newer decision of the same kind on the same subject replaces any still open.
		if err := supersede(kind, org, subject); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO decision_catalog (seq, kind, org, subject, ref, summary, body, lifecycle, opened_ns, updated_ns)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, e.Seq, kind, org, subject, ref, summary, body, Open, at, at)
		return err
	}
	answer := func(kind, org, subject string) error {
		_, err := tx.ExecContext(ctx, `UPDATE decision_catalog SET lifecycle = ?, answered_by = ?, answered_ns = ?, updated_ns = ?
			WHERE lifecycle = ? AND kind = ? AND org = ? AND subject = ?`, Answered, e.Actor, at, at, Open, kind, org, subject)
		return err
	}
	archive := func(org, subject, kinds string) error {
		_, err := tx.ExecContext(ctx, `UPDATE decision_catalog SET lifecycle = ?, updated_ns = ?
			WHERE lifecycle = ? AND org = ? AND subject = ? AND instr(?, ','||kind||',') > 0`, Archived, at, Open, org, subject, ","+kinds+",")
		return err
	}

	if rest, ok := strings.CutPrefix(e.Stream, takeover.StreamPrefix); ok {
		// A suspended class waits on the owner (D17): taking it over again or handing it back is
		// the owner's word, which settles it.
		org, class, ok := strings.Cut(rest, "/")
		if !ok {
			return nil
		}
		settle := func(option string) error {
			_, err := tx.ExecContext(ctx, `UPDATE decision_catalog SET lifecycle = ?, answered_by = ?, answered_ns = ?, updated_ns = ?,
				answered_option = ? WHERE lifecycle = ? AND kind = ? AND org = ? AND subject = ?`, Answered, e.Actor, at, at, option, Open,
				KindTakeover, org, class)
			return err
		}
		switch e.Type {
		case takeover.SuspendedEvent{}.EventType():
			var p takeover.SuspendedEvent
			if err := decode(&p); err != nil {
				return err
			}
			return open(KindTakeover, org, class, 0,
				fmt.Sprintf("lucy suspended class %s of org %s: its evidence regressed, so no new dispatch and no merge until the owner takes it over again or hands it back", class, org), p.Why)
		case takeover.Taken{}.EventType():
			return settle("retake")
		case takeover.HandedBackEvent{}.EventType():
			return settle("handback")
		}
		return nil
	}
	if org, ok := strings.CutPrefix(e.Stream, sandbox.StreamPrefix); ok {
		switch e.Type {
		case sandbox.Requested{}.EventType():
			var p sandbox.Requested
			if err := decode(&p); err != nil {
				return err
			}
			// The sandbox holds an operation for the owner exactly when it needs the owner
			// (sandbox.Projector): a request that does not replaces what was held.
			if !p.NeedsOwner {
				return supersede(KindContainer, org, string(p.Op))
			}
			return open(KindContainer, org, string(p.Op), p.DecisionSeq,
				fmt.Sprintf("%s the container of org %s, stopping sessions %s", p.Op, org, strings.Join(p.LiveSessions, ", ")), "")
		case sandbox.Confirmed{}.EventType():
			var p sandbox.Confirmed
			if err := decode(&p); err != nil {
				return err
			}
			return answer(KindContainer, org, string(p.Op))
		}
		return nil
	}
	rest, ok := strings.CutPrefix(e.Stream, "task/")
	if !ok {
		return nil
	}
	org, flight, ok := strings.Cut(rest, "/")
	if !ok {
		return nil
	}
	// mergeErrs counts the flight's consecutive errored merges as the Tower does (tower.apply).
	mergeErrs := func(errs int) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO decision_merge_errors (org, flight, errs) VALUES (?, ?, ?)
			ON CONFLICT (org, flight) DO UPDATE SET errs = excluded.errs`, org, flight, errs)
		return err
	}
	switch e.Type {
	case tower.PilotAsked{}.EventType():
		var p tower.PilotAsked
		if err := decode(&p); err != nil {
			return err
		}
		return open(KindQuestion, org, flight, 0, "The Pilot of flight "+flight+" asks the owner a question", p.Question)
	case tower.AnswerProposed{}.EventType():
		// A supervisor's proposal is a suggestion on the open question: it never answers it, under
		// any posture (channel-05, LUCY-RUN-010).
		var p tower.AnswerProposed
		if err := decode(&p); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE decision_catalog SET proposal_id = ?, proposed_by = ?, proposed = ?, proposal_cut = ?, updated_ns = ?
			WHERE kind = ? AND org = ? AND subject = ? AND lifecycle = ?`, fmt.Sprintf("p%d", e.StreamVersion), p.By, p.Answer, p.Truncated, at, KindQuestion, org, flight, Open)
		return err
	case tower.PilotAnswered{}.EventType():
		return answer(KindQuestion, org, flight)
	case tower.PilotExited{}.EventType():
		return archive(org, flight, KindQuestion)
	case tower.PRObserved{}.EventType():
		// The Tower returns to review on new facts: a holding clearance was for the old ones, and
		// so was a question about bringing the pull request up to date.
		if err := mergeErrs(0); err != nil {
			return err
		}
		if err := supersede(KindQuestion, org, flight); err != nil {
			return err
		}
		return supersede(KindMerge, org, flight)
	case tower.RefreshRequested{}.EventType():
		// A new run brings the pull request up to date: what waited on its old head no longer does.
		if err := supersede(KindQuestion, org, flight); err != nil {
			return err
		}
		return supersede(KindMerge, org, flight)
	case tower.Cleared{}.EventType():
		var p tower.Cleared
		if err := decode(&p); err != nil {
			return err
		}
		if err := mergeErrs(0); err != nil {
			return err
		}
		if p.Outcome != policy.Holding {
			return supersede(KindMerge, org, flight)
		}
		head := p.HeadSHA
		if len(head) > 12 {
			head = head[:12]
		}
		if tower.ProofOnlyHold(p.Rule, p.Reason) {
			// No approval clears it: it is listed as waiting on lucy, not as approvable.
			if err := open(KindMerge, org, flight, p.DecisionSeq,
				fmt.Sprintf("The merge of flight %s at head %s waits on lucy, not on an approval: the head has no verified lucy proof (lucy refresh %s)", flight, head, flight), ""); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `UPDATE decision_catalog SET waiting = ? WHERE seq = ?`, p.Reason, e.Seq)
			return err
		}
		summary := fmt.Sprintf("The merge of flight %s at head %s waits for the owner's approval (rule %s)", flight, head, p.Rule)
		if policy.StaleHold(p.Reason) {
			// Say why it waits again: an earlier approval was for an older head or base.
			summary += ": " + strings.ReplaceAll(p.Reason, "{owner}", "owner")
		}
		return open(KindMerge, org, flight, p.DecisionSeq, summary, "")
	case tower.Validated{}.EventType():
		var p tower.Validated
		if err := decode(&p); err != nil {
			return err
		}
		if p.OK {
			return nil // the merge is decided again, on the proof
		}
		_, err := tx.ExecContext(ctx, `UPDATE decision_catalog SET waiting = waiting || ?, updated_ns = ?
			WHERE lifecycle = ? AND kind = ? AND org = ? AND subject = ? AND waiting <> ''`,
			"; the run that would prove the head did not: "+p.Reason, at, Open, KindMerge, org, flight)
		return err
	case tower.MergeFailed{}.EventType():
		var p tower.MergeFailed
		if err := decode(&p); err != nil {
			return err
		}
		if p.Reason != tower.MergeError {
			return mergeErrs(0)
		}
		var errs int
		err := tx.QueryRowContext(ctx, `SELECT errs FROM decision_merge_errors WHERE org = ? AND flight = ?`, org, flight).Scan(&errs)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		errs++
		if err := mergeErrs(errs); err != nil {
			return err
		}
		if errs < tower.MaxMergeErrors {
			return nil
		}
		return open(KindMerge, org, flight, 0,
			fmt.Sprintf("The merge of flight %s failed %d times; the owner's approval is needed to try again", flight, errs), p.Detail)
	case tower.MergeWithdrawn{}.EventType():
		return archive(org, flight, KindMerge)
	case tower.Approved{}.EventType():
		return answer(KindMerge, org, flight)
	case tower.IssueReopened{}.EventType():
		var p tower.IssueReopened
		if err := decode(&p); err != nil {
			return err
		}
		summary := fmt.Sprintf("lucy reopened #%d, which the merge of pull request #%d of flight %s closed though the flight did not name it", p.Issue, p.PR, flight)
		if p.Error != "" {
			summary = fmt.Sprintf("#%d is still closed: the merge of pull request #%d of flight %s closed it though the flight did not name it, and lucy could not reopen it", p.Issue, p.PR, flight)
		}
		return open(KindReopened, org, ReopenedSubject(flight, p.Issue), p.DecisionSeq, summary, p.Error)
	case tower.ReopenAcknowledged{}.EventType():
		var p tower.ReopenAcknowledged
		if err := decode(&p); err != nil {
			return err
		}
		return answer(KindReopened, org, ReopenedSubject(flight, p.Issue))
	case tower.Takeoff{}.EventType(), tower.Grounded{}.EventType(), tower.MergedOutside{}.EventType():
		return archive(org, flight, KindQuestion+","+KindMerge)
	}
	return nil
}

const rowColumns = `seq, kind, org, subject, ref, summary, body, lifecycle, answered_by, answered_ns, superseded_by, opened_ns, updated_ns,
	proposal_id, proposed_by, proposed, proposal_cut, answered_option, waiting`

type rowScanner interface{ Scan(dest ...any) error }

func scan(r rowScanner) (Row, error) {
	var d Row
	var answered, opened, updated int64
	err := r.Scan(&d.Seq, &d.Kind, &d.Org, &d.Subject, &d.Ref, &d.Summary, &d.Body, &d.Lifecycle, &d.AnsweredBy, &answered,
		&d.SupersededBy, &opened, &updated, &d.ProposalID, &d.ProposedBy, &d.Proposed, &d.ProposalTruncated, &d.AnsweredOption, &d.Waiting)
	if err != nil {
		return Row{}, err
	}
	if answered != 0 {
		d.AnsweredAt = time.Unix(0, answered).UTC()
	}
	d.Opened, d.Updated = time.Unix(0, opened).UTC(), time.Unix(0, updated).UTC()
	return d, nil
}

// Querier reads the store.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// List returns the catalog's decisions, oldest first: only the open ones unless all is set.
func List(ctx context.Context, q Querier, all bool) ([]Row, error) {
	query := `SELECT ` + rowColumns + ` FROM decision_catalog`
	var args []any
	if !all {
		query += ` WHERE lifecycle = ?`
		args = append(args, Open)
	}
	rows, err := q.QueryContext(ctx, query+` ORDER BY seq`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	var out []Row
	for rows.Next() {
		d, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return out, nil
}

// Get returns the decision whose id is seq.
func Get(ctx context.Context, q Querier, seq int64) (Row, bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+rowColumns+` FROM decision_catalog WHERE seq = ?`, seq)
	if err != nil {
		return Row{}, false, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	if !rows.Next() {
		return Row{}, false, rows.Err()
	}
	d, err := scan(rows)
	return d, err == nil, err
}
