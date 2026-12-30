package runner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
)

// RunInfo is a run as the broker's projection holds it.
type RunInfo struct {
	RoutingEscalation RoutingEscalation
	Policy            resourcepolicy.LeasePolicy
	ResourceDecision  resourcepolicy.Decision
	Task
	State     State
	Runner    string    // when leased or finished by a runner
	Placement Placement // the holder's placement
	Fence     int64     // the current or last lease's fence; 0 when never leased
	Expires   time.Time // when leased: the lease's expiry
	Earned    time.Time // when leased: the expiry the runner earned; Expires is later only after a restart (Resume)
	Accepted  int64     // the highest streamed event number recorded
	Activity  time.Time // when the run last did something: leased, streamed, or queued
	Asking    bool      // the last streamed event was a question
	Question  string    // when asking
	// QuestionID is the asked question's id, when asking; Given is the id of the last question
	// the owner answered under Fence; Answered is the id of the last question whose answer the
	// runner under Fence acknowledged.
	QuestionID string
	Given      string
	GivenAfter int64 // the highest streamed event number recorded when Given was answered
	Answered   string
	Stop       bool   // a stop was requested
	PR         int    // when done
	Reason     string // when failed, stopped or lost
	Tokens     Tokens // the tokens its usage events reported, summed (LUCY-RUN-011)
	CostMicros int64  // its cost as its harness reported it, in millionths of a US dollar
	// PushCommit, PushBranch and PushDecisionSeq are the run's last push clearance, under Fence;
	// Pushed is set when the run finished done having pushed exactly that (LUCY-VAL-005).
	PushCommit, PushBranch string
	PushDecisionSeq        int64
	PushWithdrawn          bool
	Pushed                 bool
	Report                 string // when a research run is done: its report, untrusted (LUCY-SPEC-012)
	Proven                 string // a validation run's commit the daemon proved under Fence (ProofCleared, D15)
	Placed                 string // the container the run's Pilot was placed in under Fence (Placed, D16); "" until then
	Probed                 bool   // the run's probe proved its placement under Fence
	Version                int64  // the run stream's version
	QueuedSeq              int64  // the queued event's sequence number: the queue's order
}

// Unplaced reports a run leased to a runner placed in a container that has not yet proven the
// placement its results rest on: the run's Pilot, or, for a validation run or a review-only run,
// which start no Pilot, its probe. A container lease alone proves nothing (D16), so until then the run's runner records
// no check results for it and does not finish it as done.
func (ri RunInfo) Unplaced() bool {
	switch {
	case ri.Placement != PlacementContainer:
		return false
	case ri.Validation() || ri.ReviewOnly():
		return !ri.Probed
	}
	return ri.Placed == ""
}

// PlacedOrg is the org whose container the run's Pilot was proven placed in under Fence, "" for a
// run on the host or one not yet proven. The daemon records Placed only for a placement token it
// verified against the run's own org's Sandbox and container, so that org is the run's.
func (ri RunInfo) PlacedOrg() string {
	if ri.Placement != PlacementContainer || ri.Placed == "" {
		return ""
	}
	return ri.Org
}

// Projector maintains the runner_runs table from the run streams, and the runner_holds table of
// held org containers from the container streams, and the runner_host_org row from HostOrgStream.
// Register it with the store that the Broker uses.
type Projector struct{}

// Name implements eventstore.Projector.
func (Projector) Name() string { return "runner_runs" }

// Version implements eventstore.Projector.
func (Projector) Version() int { return 23 }

// Reset implements eventstore.Projector.
func (Projector) Reset(ctx context.Context, tx eventstore.Execer) error {
	for _, q := range []string{
		`DROP TABLE IF EXISTS runner_runs`,
		`CREATE TABLE runner_runs (
			run         TEXT PRIMARY KEY,
			version     INTEGER NOT NULL,
			queued_seq  INTEGER NOT NULL,
			org         TEXT NOT NULL,
			project     TEXT NOT NULL,
			flight      TEXT NOT NULL,
			generation  INTEGER NOT NULL,
			goal        TEXT NOT NULL,
			base        TEXT NOT NULL,
			delivery    TEXT NOT NULL DEFAULT '',
			head        TEXT NOT NULL DEFAULT '',
			adopted_pr  INTEGER NOT NULL DEFAULT 0,
			continues   TEXT NOT NULL DEFAULT '',
			refresh     TEXT NOT NULL DEFAULT '',
			full_review INTEGER NOT NULL DEFAULT 0,
			state       TEXT NOT NULL,
			runner      TEXT NOT NULL DEFAULT '',
			placement   TEXT NOT NULL DEFAULT '',
			fence       INTEGER NOT NULL DEFAULT 0,
			expires_ns  INTEGER NOT NULL DEFAULT 0,
			earned_ns   INTEGER NOT NULL DEFAULT 0,
			accepted    INTEGER NOT NULL DEFAULT 0,
			activity_ns INTEGER NOT NULL,
			asking      INTEGER NOT NULL DEFAULT 0,
			question    TEXT NOT NULL DEFAULT '',
			question_id TEXT NOT NULL DEFAULT '',
			given       TEXT NOT NULL DEFAULT '',
			given_after INTEGER NOT NULL DEFAULT 0,
			answered    TEXT NOT NULL DEFAULT '',
			stop        INTEGER NOT NULL DEFAULT 0,
			pr          INTEGER NOT NULL DEFAULT 0,
			reason      TEXT NOT NULL DEFAULT '',
			ended_ns    INTEGER NOT NULL DEFAULT 0,
			input_tokens       INTEGER NOT NULL DEFAULT 0,
			output_tokens      INTEGER NOT NULL DEFAULT 0,
			cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
			cache_write_tokens INTEGER NOT NULL DEFAULT 0,
			cost_micros        INTEGER NOT NULL DEFAULT 0,
			push_commit        TEXT NOT NULL DEFAULT '',
			push_branch        TEXT NOT NULL DEFAULT '',
			push_decision_seq  INTEGER NOT NULL DEFAULT 0,
			push_withdrawn     INTEGER NOT NULL DEFAULT 0,
			pushed             INTEGER NOT NULL DEFAULT 0,
			report             TEXT NOT NULL DEFAULT '',
			proven             TEXT NOT NULL DEFAULT '',
			placed             TEXT NOT NULL DEFAULT '',
			probed             INTEGER NOT NULL DEFAULT 0,
 handoff TEXT NOT NULL DEFAULT '',
 run_policy TEXT NOT NULL DEFAULT '{}',
 resource_decision TEXT NOT NULL DEFAULT '{}',
 routing_escalation TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX runner_runs_state ON runner_runs (state, queued_seq)`,
		`CREATE INDEX runner_runs_flight ON runner_runs (org, flight, generation)`,
		`DROP TABLE IF EXISTS runner_holds`,
		`CREATE TABLE runner_holds (
			org        TEXT PRIMARY KEY,
			expires_ns INTEGER NOT NULL
		)`,
		`DROP TABLE IF EXISTS runner_host_org`,
		`CREATE TABLE runner_host_org (
			id  INTEGER PRIMARY KEY CHECK (id = 1),
			org TEXT NOT NULL
		)`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// runOf returns the run id of a stream "run/<org>/<run>".
func runOf(stream string) (string, bool) {
	rest, ok := strings.CutPrefix(stream, StreamPrefix)
	if !ok {
		return "", false
	}
	_, run, ok := strings.Cut(rest, "/")
	return run, ok && run != ""
}

// Apply implements eventstore.Projector.
func (Projector) Apply(ctx context.Context, tx eventstore.Execer, e eventstore.Event) error {
	switch e.Type {
	case ContainerHeld{}.EventType():
		var p ContainerHeld
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO runner_holds (org, expires_ns) VALUES (?, ?)`, p.Org, p.ExpiresAt.UnixNano())
		return err
	case ContainerReleased{}.EventType():
		var p ContainerReleased
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM runner_holds WHERE org = ?`, p.Org)
		return err
	case HostOrgSet{}.EventType():
		var p HostOrgSet
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO runner_host_org (id, org) VALUES (1, ?)`, p.Org)
		return err
	}
	if !strings.HasPrefix(e.Type, "run.") && !(e.Type == (resourcepolicy.Decision{}).EventType() && strings.HasPrefix(e.Stream, StreamPrefix)) {
		return nil
	}
	run, ok := runOf(e.Stream)
	if !ok {
		return fmt.Errorf("runner: %s event on stream %q", e.Type, e.Stream)
	}
	decode := func(v any) error { return json.Unmarshal(e.Payload, v) }
	at := e.Time.UnixNano()
	var q string
	var args []any
	switch e.Type {
	case (RoutingEscalation{}).EventType():
		q, args = `UPDATE runner_runs SET version = ?, routing_escalation = ? WHERE run = ?`, []any{e.StreamVersion, string(e.Payload), run}
	case (resourcepolicy.Decision{}).EventType():
		q, args = `UPDATE runner_runs SET version = ?, resource_decision = ? WHERE run = ?`, []any{e.StreamVersion, string(e.Payload), run}
	case Queued{}.EventType():
		var p Queued
		if err := decode(&p); err != nil {
			return err
		}
		q = `INSERT INTO runner_runs (run, version, queued_seq, org, project, flight, generation, goal, base, delivery, head, adopted_pr, continues, refresh, state, activity_ns)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
		args = []any{run, e.StreamVersion, e.Seq, p.Org, p.Project, p.Flight, p.Generation, p.Goal, p.Base, p.Delivery, p.Head, p.PR, p.Continues, p.Refresh, string(StateQueued), at}
	case FullReviewRequested{}.EventType():
		q, args = `UPDATE runner_runs SET version = ?, full_review = 1 WHERE run = ?`, []any{e.StreamVersion, run}
	case Leased{}.EventType():
		var p Leased
		if err := decode(&p); err != nil {
			return err
		}
		q = `UPDATE runner_runs SET version = ?, state = ?, runner = ?, placement = ?, fence = ?, expires_ns = ?, earned_ns = ?,
			accepted = 0, activity_ns = ?, asking = 0, question = '', question_id = '', given = '', given_after = 0, answered = '',
			push_commit = '', push_branch = '', push_decision_seq = 0, push_withdrawn = 0, placed = '', probed = 0, run_policy = ? WHERE run = ?`
		exp := p.ExpiresAt.UnixNano()
		policyJSON, err := json.Marshal(p.Policy)
		if err != nil {
			return err
		}
		args = []any{e.StreamVersion, string(StateLeased), p.Runner, string(p.Placement), e.Seq, exp, exp, at, string(policyJSON), run}
	case Resumed{}.EventType():
		var p Resumed
		if err := decode(&p); err != nil {
			return err
		}
		q = `UPDATE runner_runs SET version = ?, expires_ns = ? WHERE run = ?`
		args = []any{e.StreamVersion, p.ExpiresAt.UnixNano(), run}
	case Renewed{}.EventType():
		var p Renewed
		if err := decode(&p); err != nil {
			return err
		}
		q = `UPDATE runner_runs SET version = ?, expires_ns = ?, earned_ns = ?, answered = CASE WHEN ? = '' THEN answered ELSE ? END WHERE run = ?`
		exp := p.ExpiresAt.UnixNano()
		args = []any{e.StreamVersion, exp, exp, p.Answered, p.Answered, run}
	case Streamed{}.EventType():
		var p Streamed
		if err := decode(&p); err != nil {
			return err
		}
		asking, question, id := 0, "", ""
		if p.Kind == KindAsking {
			asking, question, id = 1, p.Text, p.Question
		}
		q = `UPDATE runner_runs SET version = ?, accepted = ?, activity_ns = ?, asking = ?, question = ?, question_id = ?,
			input_tokens = input_tokens + ?, output_tokens = output_tokens + ?, cache_read_tokens = cache_read_tokens + ?,
			cache_write_tokens = cache_write_tokens + ? WHERE run = ?`
		args = []any{e.StreamVersion, p.Seq, at, asking, question, id, p.Tokens.Input, p.Tokens.Output, p.Tokens.CacheRead, p.Tokens.CacheWrite, run}
	case Answered{}.EventType():
		var p Answered
		if err := decode(&p); err != nil {
			return err
		}
		q = `UPDATE runner_runs SET version = ?, activity_ns = ?, asking = 0, question = '', question_id = '', given = ?, given_after = accepted WHERE run = ?`
		args = []any{e.StreamVersion, at, p.Question, run}
	case StopRequested{}.EventType():
		var p StopRequested
		if err := decode(&p); err != nil {
			return err
		}
		q = `UPDATE runner_runs SET version = ?, stop = 1, reason = ? WHERE run = ?`
		args = []any{e.StreamVersion, p.Reason, run}
	case Finished{}.EventType():
		var p Finished
		if err := decode(&p); err != nil {
			return err
		}
		q = `UPDATE runner_runs SET version = ?, state = ?, pr = ?, reason = CASE WHEN (? AND reason != '') OR (? AND reason = ?) THEN reason ELSE ? END,
			asking = 0, question = '', ended_ns = ?, cost_micros = ?, pushed = ?,
			report = ?, handoff = ? WHERE run = ?`
		reason := p.Reason
		if p.Outcome == OutcomeNeedsOwner {
			reason = p.Need // the run's reason is the need: a known value, never runner text
		}
		args = []any{e.StreamVersion, string(finalState(p.Outcome)), p.PR, boolInt(p.Outcome == OutcomeStopped), boolInt(p.Outcome == OutcomeFailed), AccessWindowReached, reason, at, p.CostMicros, boolInt(p.Pushed), p.Report, p.Handoff, run}
	case PushCleared{}.EventType():
		var p PushCleared
		if err := decode(&p); err != nil {
			return err
		}
		q = `UPDATE runner_runs SET version = ?, push_commit = ?, push_branch = ?, push_decision_seq = ?, push_withdrawn = 0 WHERE run = ? AND fence = ?`
		args = []any{e.StreamVersion, p.Commit, p.Branch, p.DecisionSeq, run, p.Fence}
	case PushWithdrawn{}.EventType():
		q, args = `UPDATE runner_runs SET version = ?, push_withdrawn = 1 WHERE run = ?`, []any{e.StreamVersion, run}
	case ProofCleared{}.EventType():
		var p ProofCleared
		if err := decode(&p); err != nil {
			return err
		}
		q = `UPDATE runner_runs SET version = ?, proven = ? WHERE run = ? AND fence = ?`
		args = []any{e.StreamVersion, p.Commit, run, p.Fence}
	case Placed{}.EventType():
		var p Placed
		if err := decode(&p); err != nil {
			return err
		}
		if p.Process == ProbeName(run) {
			q = `UPDATE runner_runs SET version = ?, probed = CASE WHEN fence = ? THEN 1 ELSE probed END WHERE run = ?`
			args = []any{e.StreamVersion, p.Fence, run}
			break
		}
		if p.Process != ProcessName(run) {
			// a check process: the stream moved on, and nothing else is projected
			q, args = `UPDATE runner_runs SET version = ? WHERE run = ?`, []any{e.StreamVersion, run}
			break
		}
		q = `UPDATE runner_runs SET version = ?, placed = CASE WHEN fence = ? THEN ? ELSE placed END WHERE run = ?`
		args = []any{e.StreamVersion, p.Fence, p.Container, run}
	case Expired{}.EventType():
		q = `UPDATE runner_runs SET version = ?, state = ?, reason = ?, asking = 0, question = '', ended_ns = ? WHERE run = ?`
		args = []any{e.StreamVersion, string(StateLost), "the lease expired", at, run}
	case Replaced{}.EventType():
		var p Replaced
		if err := decode(&p); err != nil {
			return err
		}
		q = `UPDATE runner_runs SET version = ?, state = ?, reason = ?, asking = 0, question = '', ended_ns = ? WHERE run = ?`
		args = []any{e.StreamVersion, string(StateLost), capText("replaced by " + p.By), at, run}
	default:
		return nil
	}
	_, err := tx.ExecContext(ctx, q, args...)
	return err
}

// finalState is the state an outcome leads to.
func finalState(o Outcome) State {
	switch o {
	case OutcomeDone:
		return StateDone
	case OutcomeStopped:
		return StateStopped
	case OutcomeLost:
		return StateLost
	case OutcomeNeedsOwner:
		return StateNeedsOwner
	case OutcomeHandoff:
		return StateHandoff
	}
	return StateFailed
}

const runColumns = `run, version, queued_seq, org, project, flight, generation, goal, base, delivery, head, adopted_pr, continues, refresh, full_review, state, runner, placement,
	fence, expires_ns, earned_ns, accepted, activity_ns, asking, question, question_id, given, given_after, answered, stop, pr, reason,
	input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cost_micros, push_commit, push_branch, push_decision_seq, push_withdrawn, pushed, report, proven, placed, probed, run_policy, resource_decision, routing_escalation`

type rowScanner interface{ Scan(dest ...any) error }

func scanRun(r rowScanner) (RunInfo, error) {
	var ri RunInfo
	var state, placement string
	var expires, earned, activity int64
	var asking, stop, pushed int
	var policyJSON, resourceJSON, escalationJSON []byte
	err := r.Scan(&ri.Run, &ri.Version, &ri.QueuedSeq, &ri.Org, &ri.Project, &ri.Flight, &ri.Generation, &ri.Goal,
		&ri.Base, &ri.Delivery, &ri.Head, &ri.PullRequest, &ri.Continues, &ri.Refresh, &ri.FullReview, &state, &ri.Runner, &placement, &ri.Fence, &expires, &earned, &ri.Accepted, &activity, &asking,
		&ri.Question, &ri.QuestionID, &ri.Given, &ri.GivenAfter, &ri.Answered, &stop, &ri.PR, &ri.Reason,
		&ri.Tokens.Input, &ri.Tokens.Output, &ri.Tokens.CacheRead, &ri.Tokens.CacheWrite, &ri.CostMicros,
		&ri.PushCommit, &ri.PushBranch, &ri.PushDecisionSeq, &ri.PushWithdrawn, &pushed, &ri.Report, &ri.Proven, &ri.Placed, &ri.Probed, &policyJSON, &resourceJSON, &escalationJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return RunInfo{}, ErrNoRun
	}
	if err == nil && len(escalationJSON) != 0 {
		err = json.Unmarshal(escalationJSON, &ri.RoutingEscalation)
	}
	if err != nil {
		return RunInfo{}, err
	}
	if err := json.Unmarshal(policyJSON, &ri.Policy); err != nil {
		return RunInfo{}, err
	}
	if err := json.Unmarshal(resourceJSON, &ri.ResourceDecision); err != nil {
		return RunInfo{}, err
	}
	ri.State, ri.Placement = State(state), Placement(placement)
	if expires != 0 {
		ri.Expires = time.Unix(0, expires).UTC()
	}
	if earned != 0 {
		ri.Earned = time.Unix(0, earned).UTC()
	}
	ri.Activity = time.Unix(0, activity).UTC()
	ri.Asking, ri.Stop, ri.Pushed = asking != 0, stop != 0, pushed != 0
	return ri, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
