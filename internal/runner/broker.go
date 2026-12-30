package runner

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
	"sync"
	"sync/atomic"
	"time"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/harness"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
	"github.com/ar4mirez/lucy/internal/tower"
)

// ActorDaemon is the actor of the events the broker appends on its own: queueing, stops and
// expiries. A runner's events are appended as "runner/<id>".
const ActorDaemon = "daemon"

func runnerActor(id string) string { return "runner/" + id }

// Broker is the daemon's side of the runner protocol. Its state is the runner_runs projection,
// and every call reads and appends in one store transaction (the store has one writer), so it is
// safe for concurrent use. The one thing it holds in memory is an answer on its way to a runner:
// the log keeps only the answer's digest, so the text waits here until the runner acknowledges it.
//
// The store must register Payloads() and the Projector.
type Broker struct {
	store        *eventstore.Store
	now          func() time.Time
	resources    atomic.Pointer[resourcepolicy.Config]
	RoutingBench RoutingBench
	// permitFacts gives the facts a Pilot's prompted tool is decided on; none when nil.
	permitFacts func(ctx context.Context, ri RunInfo) policy.Facts
	// hostAllowed reports whether a project's runs can be leased on the host.
	hostAllowed func(org, project string) bool
	// Handback, when configured, checks delivery authority inside the write transaction.
	Handback func(context.Context, *eventstore.Tx, RunInfo) (bool, error)

	mu       sync.Mutex
	answers  map[string]answer // by run
	guidance map[string]string // by run: the owner's words for its Pilot, until the run ends
}

// answer is an owner's answer waiting for the heartbeat of the lease it was given under.
type answer struct {
	fence    int64
	question string // the id of the question answered
	text     string
	reissued bool // the run's capability was reissued for it: one access window per answer
}

// NewBroker returns a broker on store, reading time from now (time.Now when nil).
func NewBroker(store *eventstore.Store, now func() time.Time) *Broker {
	if now == nil {
		now = time.Now
	}
	return &Broker{store: store, now: now, answers: map[string]answer{}, guidance: map[string]string{}}
}

// PermitFactsWith makes f the source of the facts Permit decides a Pilot's prompted tool on: what
// the daemon knows about the run, such as its role's blocked paths and its checkout
// (LUCY-SPEC-015). Without one, Permit decides on no facts.
func (b *Broker) PermitFactsWith(f func(ctx context.Context, ri RunInfo) policy.Facts) {
	b.permitFacts = f
}

// HostPlacementWith sets the host's eligibility rule before the broker starts serving. The rule
// runs inside Lease's transaction and must not access the store. A nil rule allows all projects.
func (b *Broker) HostPlacementWith(allow func(org, project string) bool) {
	b.hostAllowed = allow
}

// Submit queues a run. Its Base is "main" when empty. A run id is unique across every org and
// may be submitted only once (ErrExists), and its generation must be newer than every run of its
// org's flight (ErrStale). Every run of the flight still queued or leased is fenced first, in the
// same transaction, recorded as run.replaced: a flight never has two live runs, and a runner
// holding an older generation is refused from then on (LUCY-RUN-004).
func (b *Broker) Submit(ctx context.Context, t Task) error {
	if t.Base == "" {
		t.Base = "main"
	}
	if err := checkTask(t); err != nil {
		return err
	}
	var replaced []string
	err := b.store.Update(ctx, func(tx *eventstore.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM runner_runs WHERE run = ?`, t.Run).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("%w: %q", ErrExists, t.Run)
		}
		var newest int
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(generation), 0) FROM runner_runs WHERE org = ? AND flight = ?`,
			t.Org, t.Flight).Scan(&newest); err != nil {
			return err
		}
		if newest >= t.Generation {
			return fmt.Errorf("%w: flight %q of org %q has generation %d; %q is generation %d", ErrStale, t.Flight, t.Org, newest, t.Run, t.Generation)
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+runColumns+` FROM runner_runs WHERE org = ? AND flight = ? AND state IN (?, ?)
			ORDER BY generation`, t.Org, t.Flight, string(StateQueued), string(StateLeased))
		if err != nil {
			return err
		}
		var live []RunInfo
		for rows.Next() {
			ri, err := scanRun(rows)
			if err != nil {
				_ = rows.Close() // the scan error is what matters
				return err
			}
			live = append(live, ri)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, ri := range live {
			if _, err := tx.Append(ctx, Stream(ri.Org, ri.Run), ri.Version, ActorDaemon, Replaced{Fence: ri.Fence, By: t.Run}); err != nil {
				return err
			}
			replaced = append(replaced, ri.Run)
		}
		events := []eventstore.Payload{Queued{
			Org: t.Org, Project: t.Project, Flight: t.Flight, Generation: t.Generation, Goal: capText(t.Goal), Base: t.Base,
			Delivery: t.Delivery, Head: t.Head, PR: t.PullRequest, Continues: t.Continues, Refresh: t.Refresh,
		}}
		if t.FullReview {
			events = append(events, FullReviewRequested{})
		}
		_, err = tx.Append(ctx, Stream(t.Org, t.Run), eventstore.NoStream, ActorDaemon, events...)
		return err
	})
	if err != nil {
		return err
	}
	for _, r := range replaced {
		b.dropAnswer(r)
	}
	return nil
}

// Run returns one run.
func (b *Broker) Run(ctx context.Context, run string) (RunInfo, error) {
	return ReadRun(ctx, b.store, run)
}

// ReadRun reads a run from the broker's projection, including inside a store transaction.
func ReadRun(ctx context.Context, q rowQuerier, run string) (RunInfo, error) {
	return scanRun(q.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runner_runs WHERE run = ?`, run))
}

// Runs returns up to limit runs queued after the run whose queued sequence number is after,
// oldest first.
func (b *Broker) Runs(ctx context.Context, after int64, limit int) ([]RunInfo, error) {
	return b.SelectRuns(ctx, RunQuery{After: after, Limit: limit})
}

// RunQuery selects runs by their place in the queue.
type RunQuery struct {
	Org, Flight string
	After       int64 // only runs whose queued sequence number is after this
	Limit       int
	Latest      bool // the newest Limit of them rather than the oldest
	Live        bool // only queued and leased runs
}

// SelectRuns returns the runs q selects, oldest first.
func (b *Broker) SelectRuns(ctx context.Context, q RunQuery) ([]RunInfo, error) {
	query, args := `SELECT `+runColumns+` FROM runner_runs WHERE queued_seq > ?`, []any{q.After}
	if q.Flight != "" {
		query, args = query+` AND org = ? AND flight = ?`, append(args, q.Org, q.Flight)
	}
	if q.Live {
		query, args = query+` AND state IN (?, ?)`, append(args, string(StateQueued), string(StateLeased))
	}
	query += ` ORDER BY queued_seq`
	if q.Latest {
		query += ` DESC`
	}
	rows, err := b.store.QueryContext(ctx, query+` LIMIT ?`, append(args, q.Limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	var out []RunInfo
	for rows.Next() {
		ri, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ri)
	}
	if q.Latest {
		slices.Reverse(out)
	}
	return out, rows.Err()
}

// LiveInContainer returns the runs leased by a runner placed in org's container, sorted: the
// sessions that starting, restarting or stopping that container would stop (LUCY-SBX-003). A
// lease that has run out but is not yet recorded as expired still counts, so a session is never
// missed because the daemon has not looked at it yet.
func (b *Broker) LiveInContainer(ctx context.Context, org string) ([]string, error) {
	rows, err := b.store.QueryContext(ctx, `SELECT run FROM runner_runs WHERE org = ? AND state = ? AND placement = ?
		ORDER BY run`, org, string(StateLeased), string(PlacementContainer))
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	var out []string
	for rows.Next() {
		var run string
		if err := rows.Scan(&run); err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

// LiveOnHost returns the runs leased by a runner on the host, of any org, sorted. A Pilot on the
// host runs as the daemon's uid, which the socket grants every scope; a takeover is never taken
// while one could make the call (D17). A lease that has run out but is not yet recorded as expired
// still counts.
func (b *Broker) LiveOnHost(ctx context.Context) ([]string, error) {
	rows, err := b.store.QueryContext(ctx, `SELECT run FROM runner_runs WHERE state = ? AND placement = ? ORDER BY run`,
		string(StateLeased), string(PlacementHost))
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	var out []string
	for rows.Next() {
		var run string
		if err := rows.Scan(&run); err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

// HoldContainer holds org's container for an operation that stops it, if the runs live in it are
// exactly live (sorted, as LiveInContainer returns them): the check and the hold are one
// transaction, so no run is placed in the container between them. Until ReleaseContainer or ttl
// passes, Lease refuses a runner placed in a container a run of org (ErrSandboxBusy). held is
// false, and nothing is recorded, when the live runs are not live.
func (b *Broker) HoldContainer(ctx context.Context, org string, live []string, ttl time.Duration) (held bool, err error) {
	err = b.store.Update(ctx, func(tx *eventstore.Tx) error {
		var now sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT group_concat(run, char(10)) FROM (SELECT run FROM runner_runs
			WHERE org = ? AND state = ? AND placement = ? ORDER BY run)`, org, string(StateLeased), string(PlacementContainer)).Scan(&now); err != nil {
			return err
		}
		if now.String != strings.Join(live, "\n") {
			return nil
		}
		held = true
		_, err := tx.Append(ctx, ContainerStream(org), eventstore.AnyVersion, ActorDaemon,
			ContainerHeld{Org: org, ExpiresAt: b.now().Add(ttl).UTC()})
		return err
	})
	if err != nil {
		return false, err
	}
	return held, nil
}

// ReleaseContainer ends the hold on org's container.
func (b *Broker) ReleaseContainer(ctx context.Context, org string) error {
	_, err := b.store.Append(ctx, ContainerStream(org), eventstore.AnyVersion, ActorDaemon, ContainerReleased{Org: org})
	return err
}

// OrgActivity says whether org has work for its container and when it last had any: busy when a
// run of org is queued (any runner may take it) or leased by a runner placed in its container;
// last is the latest moment any run of org did something or ended, zero when it has had none.
// An idle container (not busy, last long ago) is one the daemon may stop (LUCY-SBX-001).
func (b *Broker) OrgActivity(ctx context.Context, org string) (busy bool, last time.Time, err error) {
	var n, lastNS int64
	err = b.store.QueryRowContext(ctx, `SELECT
			count(CASE WHEN state = ? OR (state = ? AND placement = ?) THEN 1 END),
			coalesce(max(max(activity_ns, ended_ns)), 0)
		FROM runner_runs WHERE org = ?`,
		string(StateQueued), string(StateLeased), string(PlacementContainer), org).Scan(&n, &lastNS)
	if err != nil {
		return false, time.Time{}, err
	}
	if lastNS > 0 {
		last = time.Unix(0, lastNS).UTC()
	}
	return n > 0, last, nil
}

// Queued returns how many runs wait for a runner placed at placement (PlacementHost when empty),
// of org only when org is not empty. It is a read: a runner polls it, and leases only when there
// is something to lease, so an idle runner adds nothing to the log. A host runner counts only
// runs eligible for host placement. A runner placed in a container is not counted the runs of an
// org whose container is held or holds a live run, as Lease would not give it them.
func (b *Broker) Queued(ctx context.Context, placement Placement, org string) (int, error) {
	if placement == "" {
		placement = PlacementHost
	}
	if !placement.Valid() {
		return 0, fmt.Errorf("%w: placement %q", ErrInvalid, placement)
	}
	if org != "" {
		if err := checkOrg(org); err != nil {
			return 0, err
		}
	}
	if placement == PlacementHost && b.hostAllowed != nil {
		n, _, err := b.hostQueue(ctx, b.store, org, false)
		return n, err
	}
	var n int
	err := b.store.QueryRowContext(ctx, `SELECT count(*) FROM runner_runs WHERE state = ? AND `+leasable,
		string(StateQueued), org, org, string(placement), string(PlacementContainer), b.now().UnixNano()).Scan(&n)
	return n, err
}

// leasable is the condition on a queued run that a runner may be leased it: the runner's org
// (empty for any) twice, its placement, then PlacementContainer, then the time in Unix nanoseconds
// are its arguments. A runner placed in a container is not leased a run of an org whose container
// is held, or holds a live run leased to any runner placed in a container: one live run per org
// container, across every runner process (D16).
const leasable = `(? = '' OR org = ?) AND (? != ? OR (org NOT IN (SELECT org FROM runner_holds WHERE expires_ns > ?)
	AND org NOT IN (SELECT org FROM runner_runs WHERE state = '` + string(StateLeased) + `' AND placement = '` + string(PlacementContainer) + `')))`

// hostQueue counts eligible entries. When firstOnly is set it stops at the first eligible run.
func (b *Broker) hostQueue(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, org string, firstOnly bool) (int, string, error) {
	rows, err := q.QueryContext(ctx, `SELECT run, org, project FROM runner_runs
		WHERE state = ? AND (? = '' OR org = ?) ORDER BY queued_seq`, string(StateQueued), org, org)
	if err != nil {
		return 0, "", err
	}
	defer rows.Close() //nolint:errcheck // read-only
	n := 0
	for rows.Next() {
		var run, org, project string
		if err := rows.Scan(&run, &org, &project); err != nil {
			return 0, "", err
		}
		if b.hostAllowed(org, project) {
			if firstOnly {
				return 1, run, nil
			}
			n++
		}
	}
	return n, "", rows.Err()
}

func (b *Broker) oldestQueued(ctx context.Context, tx *eventstore.Tx, org string, placement Placement, now time.Time) (RunInfo, error) {
	if placement == PlacementHost && b.hostAllowed != nil {
		_, run, err := b.hostQueue(ctx, tx, org, true)
		if err != nil {
			return RunInfo{}, err
		}
		if run == "" {
			return RunInfo{}, ErrNoRun
		}
		return scanRun(tx.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runner_runs WHERE run = ?`, run))
	}
	return scanRun(tx.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runner_runs WHERE state = ?
		AND `+leasable+` ORDER BY queued_seq LIMIT 1`, string(StateQueued), org, org, string(placement), string(PlacementContainer), now.UnixNano()))
}

// Lease gives runner the oldest eligible queued run of org, under a new fence that expires after ttl
// (clamped to MinTTL..MaxTTL; DefaultTTL when zero). ok is false when nothing is queued. Every
// runner names its org (ErrRunnerOrg otherwise). On the host it must be the host org: the first
// run leased to the host sets it, recorded, and a host lease for any other org is refused
// (ErrHostOrg). A runner that places its runs in their org's container (D16) stays on the host and
// declares nothing it must prove at its lease: each run's process proves its placement when it
// starts, through Placed, and the lease hands out nothing sensitive before then: the goal and the
// run's worktree slot are the daemon's answer to a proven placement (Server's runner.placed), as
// its capability is. Such a runner is refused (ErrSandboxBusy) while org's container is held,
// and otherwise (ErrContainerBusy) while a run of org leased to any runner placed in a container is live:
// an org's container holds one live run, whichever runner process leased it, and the check and the
// lease are one transaction. Runs leased, expired or ended are in the log, so a restarted daemon
// keeps the rule.
func (b *Broker) Lease(ctx context.Context, runner string, placement Placement, org string, ttl time.Duration) (Lease, bool, error) {
	return b.LeaseCompatible(ctx, runner, placement, org, ttl, true, true)
}

// LeaseCompatible refuses a bounded session to a runner that cannot enforce its limits.
func (b *Broker) LeaseCompatible(ctx context.Context, runner string, placement Placement, org string, ttl time.Duration, bounded, routing bool) (l Lease, ok bool, err error) {
	if err := CheckRunnerID(runner); err != nil {
		return Lease{}, false, err
	}
	if !placement.Valid() {
		return Lease{}, false, fmt.Errorf("%w: placement %q", ErrInvalid, placement)
	}
	if org == "" {
		return Lease{}, false, fmt.Errorf("%w: runner %q names no org", ErrRunnerOrg, runner)
	}
	if err := checkOrg(org); err != nil {
		return Lease{}, false, err
	}
	ttl = clampTTL(ttl)
	err = b.store.Update(ctx, func(tx *eventstore.Tx) error {
		now := b.now()
		var host string
		if placement == PlacementHost {
			h, err := hostOrg(ctx, tx)
			if err != nil {
				return err
			}
			host = h
			if host != "" && host != org {
				return fmt.Errorf("%w: host placement serves org %q, not %q", ErrHostOrg, host, org)
			}
		}
		var ri RunInfo
		var err error
		cfg := b.resources.Load()
		if cfg.HasLimits() {
			ri, err = b.oldestAdmissible(ctx, tx, cfg, org, placement, now)
		} else {
			ri, err = b.oldestQueued(ctx, tx, org, placement, now)
			ri.ResourceDecision = resourcepolicy.Decision{}
		}
		if errors.Is(err, errResourcesDeferred) {
			return nil
		}
		if errors.Is(err, ErrNoRun) {
			if placement != PlacementContainer {
				return nil
			}
			var queued int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM runner_runs WHERE state = ? AND org = ?`,
				string(StateQueued), org).Scan(&queued); err != nil {
				return err
			}
			if queued == 0 {
				return nil
			}
			// A hold comes first: the operation on the container ends whatever lives in it.
			var held int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM runner_holds WHERE org = ? AND expires_ns > ?`,
				org, now.UnixNano()).Scan(&held); err != nil {
				return err
			}
			if held > 0 {
				return ErrSandboxBusy
			}
			live, holder, err := liveContainerRun(ctx, tx, org)
			if err != nil {
				return err
			}
			if live == "" {
				return ErrSandboxBusy
			}
			return fmt.Errorf("%w: run %q of org %q, leased to runner %q, is live there; lease again once it ends",
				ErrContainerBusy, live, org, holder)
		}
		if err != nil {
			return err
		}
		if ri.Policy.Session.Active() && !ri.Validation() && !ri.ReviewOnly() && !bounded {
			return fmt.Errorf("%w: upgrade the runner to support the daemon's session limits", ErrInvalid)
		}
		if b.Handback != nil {
			closed, err := b.Handback(ctx, tx, ri)
			if err != nil || closed {
				return err // grounding ends the queued run
			}
		}
		route, err := b.route(ctx, tx, cfg, ri)
		if err != nil {
			return err
		}
		if route.Reason != "" && !routing {
			return fmt.Errorf("%w: upgrade the runner to support the Runway's Pilot routing", ErrInvalid)
		}
		ri.Policy.Routing = route
		if route.Reason != "" {
			ri.ResourceDecision.Org, ri.ResourceDecision.Project, ri.ResourceDecision.Run = ri.Org, ri.Project, ri.Run
			ri.ResourceDecision.Reason, ri.ResourceDecision.Routing = "admitted", route
		}

		if placement == PlacementHost && host == "" {
			if _, err := tx.Append(ctx, HostOrgStream, eventstore.AnyVersion, runnerActor(runner), HostOrgSet{Org: org}); err != nil {
				return err
			}
		}
		exp := now.Add(ttl).UTC()
		if ri.ResourceDecision.Reason == "admitted" {
			recorded, err := tx.Append(ctx, Stream(ri.Org, ri.Run), ri.Version, ActorDaemon, ri.ResourceDecision.Payload())
			if err != nil {
				return err
			}
			ri.Version = recorded[0].StreamVersion
		}
		evs, err := tx.Append(ctx, Stream(ri.Org, ri.Run), ri.Version, runnerActor(runner),
			(Leased{Runner: runner, Placement: placement, ExpiresAt: exp, Policy: ri.Policy}).payload())
		if err != nil {
			return err
		}
		handoff, err := previousHandoff(ctx, tx, ri.Task)
		if err != nil {
			return err
		}
		l, ok = Lease{Task: ri.Task, Runner: runner, Fence: evs[0].Seq, Expires: exp, Policy: ri.Policy, Handoff: handoff}, true
		return nil
	})
	if err != nil {
		return Lease{}, false, err
	}
	return l, ok, nil
}

// liveContainerRun returns a run of org leased to a runner placed in a container, and that
// runner, or "" when there is none. As in LiveInContainer, a lease that has run out but is not yet
// recorded as expired still counts: the run's processes may still be in the container.
func liveContainerRun(ctx context.Context, q rowQuerier, org string) (run, runner string, err error) {
	err = q.QueryRowContext(ctx, `SELECT run, runner FROM runner_runs WHERE org = ? AND state = ? AND placement = ?
		ORDER BY run LIMIT 1`, org, string(StateLeased), string(PlacementContainer)).Scan(&run, &runner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return run, runner, err
}

// HostOrg returns the org whose runs runners placed on the host lease, empty until the first host
// lease or SetHostOrg sets it.
func (b *Broker) HostOrg(ctx context.Context) (string, error) {
	return hostOrg(ctx, b.store)
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func hostOrg(ctx context.Context, q rowQuerier) (string, error) {
	var org string
	err := q.QueryRowContext(ctx, `SELECT org FROM runner_host_org WHERE id = 1`).Scan(&org)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return org, err
}

// SetHostOrg makes org the host org, recorded under actor: the owner's command. It is refused
// (ErrHostOrg) while a run leased by a runner on the host is live, so no host run of the old org
// overlaps one of the new.
func (b *Broker) SetHostOrg(ctx context.Context, org, actor string) error {
	if err := checkOrg(org); err != nil {
		return err
	}
	return b.store.Update(ctx, func(tx *eventstore.Tx) error {
		host, err := hostOrg(ctx, tx)
		if err != nil || host == org {
			return err
		}
		var live int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM runner_runs WHERE state = ? AND placement = ?`,
			string(StateLeased), string(PlacementHost)).Scan(&live); err != nil {
			return err
		}
		if live > 0 {
			return fmt.Errorf("%w: %d host runs of org %q are live; stop them or let them finish first", ErrHostOrg, live, host)
		}
		_, err = tx.Append(ctx, HostOrgStream, eventstore.AnyVersion, actor, HostOrgSet{Org: org})
		return err
	})
}

// Holds returns run if runner holds it under fence and the lease is live, and ErrFenced if not. It
// only reads: unlike held it records nothing, not even a lease it finds past its expiry.
func (b *Broker) Holds(ctx context.Context, runner, run string, fence int64) (RunInfo, error) {
	ri, err := b.Run(ctx, run)
	if err != nil {
		return RunInfo{}, err
	}
	if ri.State != StateLeased || ri.Runner != runner || ri.Fence != fence || !b.now().Before(ri.Expires) {
		return RunInfo{}, ErrFenced
	}
	return ri, nil
}

// held runs fn on the run if runner holds it under fence and the lease is live. A lease found past
// its expiry is recorded as expired, and that record commits even though the call is refused.
func (b *Broker) held(ctx context.Context, runner, run string, fence int64, fn func(tx *eventstore.Tx, ri RunInfo) error) error {
	fenced := false
	err := b.store.Update(ctx, func(tx *eventstore.Tx) error {
		ri, err := scanRun(tx.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runner_runs WHERE run = ?`, run))
		if err != nil {
			return err
		}
		if ri.State != StateLeased || ri.Runner != runner || ri.Fence != fence {
			fenced = true
			return nil
		}
		if !b.now().Before(ri.Expires) {
			fenced = true
			b.dropAnswer(run)
			_, err := tx.Append(ctx, Stream(ri.Org, ri.Run), ri.Version, ActorDaemon, Expired{Fence: ri.Fence, ExpiresAt: ri.Expires})
			return err
		}
		return fn(tx, ri)
	})
	if err != nil {
		return err
	}
	if fenced {
		return ErrFenced
	}
	return nil
}

// repeatedQuestion records a question the Pilot streamed again after the owner answered it: its
// answer waits for the runner or the runner acknowledged it, so the question does not re-open. An
// answer a daemon restart lost was never acknowledged, so its question re-opens and the owner is
// asked again.
const repeatedQuestion = "the Pilot repeated a question the owner answered"

// Heartbeat renews runner's lease on run for another ttl and records the streamed events, in one
// transaction. Events numbered at or below what the broker already recorded are a resent batch
// and are skipped; the rest must continue the numbering without a gap. Every asking event names
// its question's id. acked, when set, is the id of the question whose answer the runner gave its
// work: only then is the question answered for good, and until then each reply carries the answer.
// An acked id the owner did not answer under fence is ignored.
func (b *Broker) Heartbeat(ctx context.Context, runner, run string, fence int64, ttl time.Duration, events []Event, acked string) (Beat, error) {
	if len(events) > MaxBatch {
		return Beat{}, fmt.Errorf("%w: at most %d events per heartbeat", ErrInvalid, MaxBatch)
	}
	if len(acked) > maxIDBytes {
		return Beat{}, fmt.Errorf("%w: an acknowledged question id is at most %d bytes", ErrInvalid, maxIDBytes)
	}
	for _, ev := range events {
		if (ev.Kind == KindHook) != (ev.Hook != "") || (ev.Hook != "" && !slices.Contains(harness.Hooks, ev.Hook)) {
			return Beat{}, fmt.Errorf("%w: event %d: a hook event, and only a hook event, names a known hook, not %q", ErrInvalid, ev.Seq, ev.Hook)
		}
		if (ev.Kind == KindUsage) != (ev.Tokens != Tokens{}) || !ev.Tokens.valid() {
			return Beat{}, fmt.Errorf("%w: event %d: a usage event, and only a usage event, carries tokens, each from 0 to %d", ErrInvalid, ev.Seq, MaxTokens)
		}
		if !ev.Kind.Valid() || ev.Seq < 1 || len(ev.Question) > maxIDBytes || (ev.Kind == KindAsking) != (ev.Question != "") {
			return Beat{}, fmt.Errorf("%w: event %d of kind %q with question id %q; a question, and only a question, names its id", ErrInvalid, ev.Seq, ev.Kind, ev.Question)
		}
	}
	ttl = clampTTL(ttl)
	var beat Beat
	var given answer
	err := b.held(ctx, runner, run, fence, func(tx *eventstore.Tx, ri RunInfo) error {
		// The answer is read inside the transaction, which no Answer can interleave with, so the
		// runner sees it together with the asking state it belongs to.
		given = b.peekAnswer(run, fence)
		if acked != ri.Given {
			acked = "" // only an answer the owner gave can be acknowledged
		}
		if acked != "" && given.question == acked {
			given = answer{}
		}
		accepted := ri.Accepted
		var payloads []eventstore.Payload
		for _, ev := range events {
			switch {
			case ev.Seq <= accepted:
				continue // resent
			case ev.Seq != accepted+1:
				return fmt.Errorf("%w: got %d after %d", ErrSequence, ev.Seq, accepted)
			}
			accepted = ev.Seq
			if ev.Kind == KindAsking && (ev.Question == ri.Answered || ev.Question == given.question || ev.Question == acked) {
				ev.Kind, ev.Text, ev.Question = KindActivity, repeatedQuestion, ""
			}
			payloads = append(payloads, Streamed{Fence: fence, Seq: ev.Seq, Kind: ev.Kind, Text: capText(ev.Text), Question: ev.Question, Hook: ev.Hook, Tokens: ev.Tokens})
		}
		exp := b.now().Add(ttl).UTC()
		payloads = append(payloads, Renewed{Fence: fence, ExpiresAt: exp, Answered: acked})
		if _, err := tx.Append(ctx, Stream(ri.Org, ri.Run), ri.Version, runnerActor(runner), payloads...); err != nil {
			return err
		}
		asking := ri.Asking
		if n := len(payloads) - 1; n > 0 {
			asking = payloads[n-1].(Streamed).Kind == KindAsking
		}
		lost := ri.Given != "" && ri.Given != ri.Answered && acked == "" && given.question == "" && accepted == ri.GivenAfter
		beat = Beat{Expires: exp, Stop: ri.Stop, Accepted: accepted, Asking: asking, AnswerLost: lost, Answer: given.text, Question: given.question, Reissued: given.reissued}
		return nil
	})
	if err != nil {
		return Beat{}, err // a refused heartbeat leaves the holder's answer waiting
	}
	if acked != "" { // set to "" in the transaction when the owner never answered it
		b.acknowledged(run, fence, acked)
	}
	return beat, nil
}

// Answer relays the owner's answer to a leased run that is asking; only the Tower calls it
// (Runtime.Answer), so a Pilot hears from the owner through the Tower and nothing else
// (LUCY-RUN-013). The log records the answer's digest; the text goes to the run's runner on
// each heartbeat until it acknowledges it. An answer the runner never received, because the
// daemon restarted first, is noticed by the runner, which asks again, so the Tower asks the owner
// again.
func (b *Broker) Answer(ctx context.Context, run, text string) error {
	if text == "" || len(text) > MaxAnswer {
		return fmt.Errorf("%w: an answer is 1 to %d bytes", ErrInvalid, MaxAnswer)
	}
	held := false
	err := b.store.Update(ctx, func(tx *eventstore.Tx) error {
		ri, err := scanRun(tx.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runner_runs WHERE run = ?`, run))
		if err != nil {
			return err
		}
		if ri.State != StateLeased || !ri.Asking {
			return ErrNotAsking
		}
		sum := sha256.Sum256([]byte(text))
		if _, err = tx.Append(ctx, Stream(ri.Org, ri.Run), ri.Version, ActorDaemon,
			Answered{Fence: ri.Fence, Question: ri.QuestionID, AnswerSHA256: hex.EncodeToString(sum[:])}); err != nil {
			return err
		}
		b.mu.Lock()
		b.answers[run] = answer{fence: ri.Fence, question: ri.QuestionID, text: text}
		b.mu.Unlock()
		held = true
		return nil
	})
	if err != nil && held {
		b.dropAnswer(run) // its record did not commit, so it is never delivered
	}
	return err
}

// peekAnswer returns the answer waiting for run under fence, leaving it waiting.
func (b *Broker) peekAnswer(run string, fence int64) answer {
	b.mu.Lock()
	defer b.mu.Unlock()
	a, ok := b.answers[run]
	if !ok || a.fence != fence {
		return answer{}
	}
	return a
}

// acknowledged forgets the answer to question that run's runner, under fence, gave its work.
func (b *Broker) acknowledged(run string, fence int64, question string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if a := b.answers[run]; a.fence == fence && a.question == question {
		delete(b.answers, run)
	}
}

// MarkReissued notes that run's capability was reissued for the answer to question, still waiting
// under fence: the beats that give the answer again say so (Beat.Reissued).
func (b *Broker) MarkReissued(run string, fence int64, question string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if a, ok := b.answers[run]; ok && a.fence == fence && a.question == question {
		a.reissued = true
		b.answers[run] = a
	}
}

func (b *Broker) dropAnswer(run string) {
	b.mu.Lock()
	delete(b.answers, run)
	delete(b.guidance, run)
	b.mu.Unlock()
}

// MaxGuidance bounds the guidance a run is given: the owner's answers to the flight's earlier
// Pilots, as the Tower cut them (newest kept).
const MaxGuidance = 16 << 10

// Guide keeps text, the owner's words to the flight's earlier Pilots, for run's lease: the Pilot
// of a retry or a replacement is told them with its goal. The text is held in memory only, like
// every answer of the owner (the log keeps digests), until the run ends; a daemon that restarts
// before the run is leased drops it. A run that starts no Pilot (a validation or review-only run)
// leaves it unused, and an empty text keeps nothing.
func (b *Broker) Guide(run, text string) {
	if text = capBytes(text, MaxGuidance); text == "" {
		return
	}
	b.mu.Lock()
	b.guidance[run] = text
	b.mu.Unlock()
}

// Guidance returns what Guide kept for run, "" when nothing.
func (b *Broker) Guidance(run string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.guidance[run]
}

// Finish ends runner's run with its result. A stop requested before a handoff is finished wins: the
// run ends stopped, its notes kept, and no session continues it.
func (b *Broker) Finish(ctx context.Context, runner, run string, fence int64, res Result) error {
	if !res.Outcome.Valid() {
		return fmt.Errorf("%w: outcome %q", ErrInvalid, res.Outcome)
	}
	if res.PR != 0 {
		return fmt.Errorf("%w: no run reports a pull request: a run's work reaches the Tower only as the commit lucy's push gate cleared", ErrInvalid)
	}
	if res.CostMicros < 0 || res.CostMicros > maxCostMicros {
		return fmt.Errorf("%w: a cost of %d millionths of a dollar", ErrInvalid, res.CostMicros)
	}
	if (res.Outcome == OutcomeNeedsOwner) != (res.Need != "") || (res.Need != "" && !KnownNeed(res.Need)) {
		return fmt.Errorf("%w: a needs_owner run, and only one, names a known need (%s, %s, %s, %s, %s, %s or %s), not %q", ErrInvalid,
			harness.NeedLogin, NeedChecks, NeedChecksUnavailable, NeedPush, NeedReview, NeedReviewUnavailable, NeedRefused, res.Need)
	}
	if (res.Commit != "" || res.Branch != "") && res.Outcome != OutcomeDone {
		return fmt.Errorf("%w: only a done run reports a pushed commit", ErrInvalid)
	}
	notes := strings.TrimSpace(res.Handoff) != ""
	if notes != (res.Outcome == OutcomeHandoff) && (!notes || res.Outcome != OutcomeStopped) || len(res.Handoff) > MaxHandoffBytes {
		return fmt.Errorf("%w: a handoff outcome requires notes of at most %d bytes, and only it and a stopped run carry them", ErrInvalid, MaxHandoffBytes)
	}
	if res.Report != "" && res.Outcome != OutcomeDone {
		return fmt.Errorf("%w: only a done run reports a report", ErrInvalid)
	}
	if len(res.Report) > tower.MaxReportBytes {
		return fmt.Errorf("%w: a report is at most %d bytes", ErrInvalid, tower.MaxReportBytes)
	}
	err := b.held(ctx, runner, run, fence, func(tx *eventstore.Tx, ri RunInfo) error {
		if res.Outcome == OutcomeHandoff && ri.Stop {
			res.Outcome, res.Reason = OutcomeStopped, "stopped"
		}
		if res.Outcome == OutcomeHandoff && (!ri.Policy.Session.Active() || ri.Validation() || ri.ReviewOnly() || ri.Unplaced()) {
			return fmt.Errorf("%w: only a live, bounded Pilot can hand off", ErrInvalid)
		}
		if res.Outcome == OutcomeDone && ri.Unplaced() {
			return fmt.Errorf("%w: run %s is not done before its placement is proven", ErrPlacementProof, ri.Run)
		}
		if !ri.Validation() && (res.Commit != "" || res.Branch != "") && (ri.PushCommit == "" || res.Commit != ri.PushCommit || res.Branch != ri.PushBranch) {
			return fmt.Errorf("%w: the run reports a push the daemon did not clear for it", ErrInvalid)
		}
		if res.Report != "" && !ri.Research() {
			return fmt.Errorf("%w: only a research run reports a report; a ship run's work reaches the Tower as its push", ErrInvalid)
		}
		if ri.Validation() && res.Outcome == OutcomeDone && (res.Commit == "" || res.Commit != ri.Proven || res.Commit != ri.Head || res.Branch != "") {
			return fmt.Errorf("%w: a validation run is done only with the head it validated, as the daemon proved it, and pushes nothing", ErrInvalid)
		}
		route := ri.Policy.Routing
		if route.Candidate && !ri.Stop && !ri.Unplaced() && res.RoutingRetry && res.Outcome == OutcomeNeedsOwner &&
			(res.Need == NeedChecks || res.Need == NeedReview) {
			evs, err := tx.Append(ctx, Stream(ri.Org, ri.Run), ri.Version, ActorDaemon,
				RoutingEscalation{From: route.Setting, To: route.Reference, Reason: res.Need})
			if err != nil {
				return err
			}
			ri.Version = evs[0].StreamVersion
		}
		_, err := tx.Append(ctx, Stream(ri.Org, ri.Run), ri.Version, runnerActor(runner),
			Finished{Fence: fence, Outcome: res.Outcome, Reason: capText(res.Reason), Need: res.Need, CostMicros: res.CostMicros,
				Pushed: res.Commit != "" && !ri.Validation(), Report: res.Report, Handoff: capBytes(policy.Redact(res.Handoff), MaxHandoffBytes)})
		return err
	})
	if err == nil {
		b.dropAnswer(run)
	}
	return err
}

// Stop asks for a run to stop. A queued run is finished as stopped at once; a leased one is told
// on its runner's next heartbeat. Stopping a finished run does nothing.
func (b *Broker) Stop(ctx context.Context, run string) error {
	return b.store.Update(ctx, func(tx *eventstore.Tx) error {
		ri, err := scanRun(tx.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runner_runs WHERE run = ?`, run))
		if err != nil {
			return err
		}
		stream := Stream(ri.Org, ri.Run)
		switch {
		case ri.State == StateQueued:
			_, err = tx.Append(ctx, stream, ri.Version, ActorDaemon, StopRequested{},
				Finished{Outcome: OutcomeStopped, Reason: "stopped before a runner took it"})
		case ri.State == StateLeased && !ri.Stop:
			_, err = tx.Append(ctx, stream, ri.Version, ActorDaemon, StopRequested{})
		}
		return err
	})
}

// StopWith asks for run, leased under fence, to stop, for a reason the daemon records on the
// request, which stays the run's reason once it is stopped: the daemon ends the run itself, as when
// the run could no longer be given the access it needs. It does nothing for a run that is not leased
// under fence, or already stopping. The runner learns of the stop on its next heartbeat and
// finishes the run as stopped; the answer waiting for the run is dropped.
func (b *Broker) StopWith(ctx context.Context, run string, fence int64, reason string) error {
	err := b.store.Update(ctx, func(tx *eventstore.Tx) error {
		ri, err := scanRun(tx.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runner_runs WHERE run = ?`, run))
		if err != nil {
			return err
		}
		if ri.State != StateLeased || ri.Fence != fence || ri.Stop {
			return nil
		}
		_, err = tx.Append(ctx, Stream(ri.Org, ri.Run), ri.Version, ActorDaemon, StopRequested{Reason: capText(reason)})
		return err
	})
	if err == nil {
		b.dropAnswer(run)
	}
	return err
}

// Resume is what a daemon does on start, before it expires anything, given when it stopped
// (stoppedAt: the time of the newest event in the log). Runners kept working while it was down,
// and their heartbeats went unheard, so every lease still live when the daemon stopped is moved
// later by the outage, and left at least DefaultTTL to run from now: its runner reattaches under
// the same fence (LUCY-OPS-005, LUCY-RUN-005). A lease that had already run out before the daemon
// stopped is not moved, a lease with DefaultTTL or more left is left alone, and a restart with no
// outage moves nothing. It returns how many leases it moved, each recorded as run.resumed.
//
// The move keeps the run, not the runner's authority: Earned stays what the runner last earned,
// so nothing that trusts a lease (a capability token) trusts it past that until the runner renews
// it. A lease already moved and not renewed since is not moved again, so a daemon that restarts
// over and over cannot keep a dead runner's run from being replaced.
func (b *Broker) Resume(ctx context.Context, stoppedAt time.Time) (int, error) {
	now := b.now()
	down := now.Sub(stoppedAt)
	if down <= 0 {
		return 0, nil
	}
	floor := now.Add(DefaultTTL).UTC()
	n := 0
	err := b.store.Update(ctx, func(tx *eventstore.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+runColumns+` FROM runner_runs WHERE state = ? AND expires_ns <= earned_ns
			AND expires_ns > ? AND expires_ns < ? ORDER BY queued_seq`, string(StateLeased), stoppedAt.UnixNano(), floor.UnixNano())
		if err != nil {
			return err
		}
		var held []RunInfo
		for rows.Next() {
			ri, err := scanRun(rows)
			if err != nil {
				_ = rows.Close() // the scan error is what matters
				return err
			}
			held = append(held, ri)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, ri := range held {
			until := ri.Expires.Add(down).UTC()
			if until.Before(floor) {
				until = floor
			}
			if _, err := tx.Append(ctx, Stream(ri.Org, ri.Run), ri.Version, ActorDaemon, Resumed{Fence: ri.Fence, ExpiresAt: until}); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// Expire records every leased run whose lease is past its expiry as expired, and returns how many
// it expired. The daemon calls it on a timer; Runtime.Poll also expires the run it reads.
func (b *Broker) Expire(ctx context.Context) (int, error) {
	now := b.now()
	rows, err := b.store.QueryContext(ctx, `SELECT run FROM runner_runs WHERE state = ? AND expires_ns <= ? ORDER BY queued_seq`,
		string(StateLeased), now.UnixNano())
	if err != nil {
		return 0, err
	}
	var runs []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			_ = rows.Close() // the scan error is what matters
			return 0, err
		}
		runs = append(runs, r)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, err
	}
	n := 0
	for _, r := range runs {
		done, err := b.expire(ctx, r)
		if err != nil {
			return n, err
		}
		if done {
			n++
		}
	}
	return n, nil
}

// expire records run as expired if its lease is past its expiry.
func (b *Broker) expire(ctx context.Context, run string) (expired bool, err error) {
	err = b.store.Update(ctx, func(tx *eventstore.Tx) error {
		ri, err := scanRun(tx.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runner_runs WHERE run = ?`, run))
		if err != nil {
			return err
		}
		if ri.State != StateLeased || b.now().Before(ri.Expires) {
			return nil
		}
		expired = true
		_, err = tx.Append(ctx, Stream(ri.Org, ri.Run), ri.Version, ActorDaemon, Expired{Fence: ri.Fence, ExpiresAt: ri.Expires})
		return err
	})
	if expired && err == nil {
		b.dropAnswer(run)
	}
	return expired, err
}

// Permit asks the policy engine whether the Pilot of runner's run may use a prompted tool, and
// records the decision, in one transaction with the lease check, so a fenced runner gets nothing.
// The Pilot is the actor, as a ship worker of the run's org (a researcher, for a research run); its tool call is agent output and the
// run's task is the trusted basis. The Pilot's own text never picks the actor, org or project:
// those come from the lease (LUCY-POL-001, LUCY-POL-004).
func (b *Broker) Permit(ctx context.Context, runner, run string, fence int64, p PermitRequest) (Permission, error) {
	if !permitKinds[p.Kind] || p.Tool == "" || len(p.Tool) > 64 || len(p.Resource) > MaxPermitResource || p.Kind == policy.KindFixtureGit && p.Tool != "Bash" {
		return Permission{}, fmt.Errorf("%w: a permit is a read, write, delete, exec, fetch or fixture_git request by a named tool, on at most %d bytes", ErrInvalid, MaxPermitResource)
	}
	var perm Permission
	err := b.held(ctx, runner, run, fence, func(tx *eventstore.Tx, ri RunInfo) error {
		req := policy.Request{
			Actor:  policy.Actor{ID: "pilot/" + ri.Run, Role: ri.Role(), Org: ri.Org},
			Kind:   p.Kind,
			Target: policy.Target{Org: ri.Org, Project: ri.Project, Resource: p.Resource},
			Inputs: []policy.Input{{Source: policy.SourceTask, Ref: "run/" + ri.Run}, {Source: policy.SourceAgent, Ref: "tool/" + p.Tool}},
		}
		var facts policy.Facts
		if b.permitFacts != nil {
			facts = b.permitFacts(ctx, ri)
		}
		// What the run is and where its Pilot was proven come from the run's own record, whatever
		// else gathered the facts (exec.own-container).
		facts.Ship, facts.Research, facts.Validation, facts.PlacedOrg = ri.Ship(), ri.Research(), ri.Validation(), ri.PlacedOrg()
		d := policy.Evaluate(req, facts)
		if _, err := tx.Append(ctx, policy.Stream, eventstore.AnyVersion, runnerActor(runner), policy.NewRecord(req, facts, d)); err != nil {
			return err // unrecorded, so it allows nothing
		}
		perm = Permission{Outcome: d.Outcome, Rule: d.Rule, Reason: d.Reason}
		return nil
	})
	if err != nil {
		return Permission{}, err
	}
	return perm, nil
}

// permitKinds are the actions a Pilot's prompted tool may be asked about.
var permitKinds = map[policy.Kind]bool{
	policy.KindRead: true, policy.KindWrite: true, policy.KindDelete: true,
	policy.KindExec: true, policy.KindFetch: true, policy.KindFixtureGit: true,
}

// maxCostMicros bounds a run's reported cost: a million dollars.
const maxCostMicros = 1_000_000 * 1_000_000

// FlightUsage is one flight's token use and cost over all its runs (LUCY-RUN-011).
type FlightUsage struct {
	Runs       int
	Tokens     Tokens
	CostMicros int64
	// LatestRun is the id of the flight's newest run (its highest generation) and LatestState its
	// state; empty for a flight with no run.
	LatestRun   string
	LatestState State
	Routing     resourcepolicy.RouteDecision
}

// FlightsUsage sums every flight's runs, every generation, by org and flight ("org/flight").
func (b *Broker) FlightsUsage(ctx context.Context) (map[string]FlightUsage, error) {
	rows, err := b.store.QueryContext(ctx, `SELECT org, flight, count(*), sum(input_tokens), sum(output_tokens),
		sum(cache_read_tokens), sum(cache_write_tokens), sum(cost_micros) FROM runner_runs GROUP BY org, flight`)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	out := map[string]FlightUsage{}
	for rows.Next() {
		var org, flight string
		var u FlightUsage
		if err := rows.Scan(&org, &flight, &u.Runs, &u.Tokens.Input, &u.Tokens.Output, &u.Tokens.CacheRead, &u.Tokens.CacheWrite, &u.CostMicros); err != nil {
			return nil, err
		}
		out[org+"/"+flight] = u
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	latest, err := b.store.QueryContext(ctx, `SELECT r.org, r.flight, r.run, r.state, r.run_policy FROM runner_runs r
		WHERE r.generation = (SELECT max(generation) FROM runner_runs WHERE org = r.org AND flight = r.flight)`)
	if err != nil {
		return nil, err
	}
	defer latest.Close() //nolint:errcheck // read-only
	for latest.Next() {
		var org, flight, run, state string
		var data []byte
		if err := latest.Scan(&org, &flight, &run, &state, &data); err != nil {
			return nil, err
		}
		u := out[org+"/"+flight]
		var lease resourcepolicy.LeasePolicy
		if err := json.Unmarshal(data, &lease); err != nil {
			return nil, err
		}
		u.LatestRun, u.LatestState, u.Routing = run, State(state), lease.Routing
		out[org+"/"+flight] = u
	}
	return out, latest.Err()
}

// ClearPush records, on the run's stream, that the daemon cleared runner's run under fence to push
// commit to branch by the policy decision at decisionSeq (LUCY-VAL-005). The run must still be
// leased to runner under fence.
// ClearProof records that the daemon proved runner's validation run's commit under fence, by the
// decision at decisionSeq (D15). The commit must be the head the run validates.
func (b *Broker) ClearProof(ctx context.Context, runner, run string, fence int64, commit string, decisionSeq int64) error {
	return b.held(ctx, runner, run, fence, func(tx *eventstore.Tx, ri RunInfo) error {
		if err := b.checkDelivery(ctx, tx, ri); err != nil {
			return err
		}
		if !ri.Validation() || commit != ri.Head {
			return fmt.Errorf("%w: only a validation run's own head is proven", ErrInvalid)
		}
		_, err := tx.Append(ctx, Stream(ri.Org, ri.Run), ri.Version, "daemon", ProofCleared{Fence: fence, Commit: commit, DecisionSeq: decisionSeq})
		return err
	})
}

// Placed records that a process of runner's run under fence proved it runs in the run's org's
// container (D16), as the daemon verified its placement token: process is the run's Pilot,
// ProcessName(run), its probe, ProbeName(run), or one of its check processes, ProcessName(run) and
// "-c<n>". The run must be placed in a container, and its Pilot is placed once per lease
// (ErrPlacementProof). A probe may be placed again, so a runner that lost the answer can ask
// again. first says whether this placed the run's Pilot.
//
// The probe is how a run leased with no goal and no worktree slot (Lease) proves its placement
// before the Pilot starts: the daemon hands out the goal and the slot on the strength of that
// record, and the log keeps it, so a restarted daemon answers the same.
func (b *Broker) Placed(ctx context.Context, runner, run string, fence int64, process, container, startedAt string) (first bool, err error) {
	err = b.held(ctx, runner, run, fence, func(tx *eventstore.Tx, ri RunInfo) error {
		pilot := ProcessName(ri.Run)
		switch {
		case ri.Placement != PlacementContainer:
			return fmt.Errorf("%w: run %s is not placed in a container", ErrInvalid, ri.Run)
		case process != pilot && process != ProbeName(ri.Run) && !isCheckProcess(pilot, process):
			return fmt.Errorf("%w: %q is not a process of run %s", ErrPlacementProof, process, ri.Run)
		case container == "" || startedAt == "":
			return fmt.Errorf("%w: no container named", ErrPlacementProof)
		case process == pilot && ri.Placed != "":
			return fmt.Errorf("%w: the run's Pilot is already placed under this lease", ErrPlacementProof)
		}
		first = process == pilot
		_, err := tx.Append(ctx, Stream(ri.Org, ri.Run), ri.Version, "daemon",
			Placed{Fence: fence, Process: process, Container: container, ContainerStartedAt: startedAt})
		return err
	})
	return first, err
}

// isCheckProcess reports whether process is one of the check processes of the run whose Pilot is
// pilot: pilot, "-c" and a number.
func isCheckProcess(pilot, process string) bool {
	n, ok := strings.CutPrefix(process, pilot+"-c")
	if !ok || n == "" || len(n) > 6 || n[0] == '0' {
		return false
	}
	for _, c := range n {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func (b *Broker) ClearPush(ctx context.Context, runner, run string, fence int64, commit, branch string, decisionSeq int64) error {
	return b.ClearPushWith(ctx, runner, run, fence, commit, branch, decisionSeq, nil)
}

// ClearPushWith records the clearance and, when supplied, records its one-shot capability
// in the same transaction.
func (b *Broker) ClearPushWith(ctx context.Context, runner, run string, fence int64, commit, branch string, decisionSeq int64,
	issue func(*eventstore.Tx) error) error {
	return b.held(ctx, runner, run, fence, func(tx *eventstore.Tx, ri RunInfo) error {
		if err := b.checkDelivery(ctx, tx, ri); err != nil {
			return err
		}
		_, err := tx.Append(ctx, Stream(ri.Org, ri.Run), ri.Version, "daemon",
			PushCleared{Fence: fence, Commit: commit, Branch: branch, DecisionSeq: decisionSeq})
		if err == nil && issue != nil {
			return issue(tx)
		}
		return err
	})
}
