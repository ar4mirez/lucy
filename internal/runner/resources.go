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
	"github.com/ar4mirez/lucy/internal/tower"
)

// SetResourcePolicy replaces the owner policy after a successful config load.
func (b *Broker) SetResourcePolicy(cfg *resourcepolicy.Config) {
	b.resources.Store(cfg)
}

type leasesByScope struct {
	machine  int
	orgs     map[string]int
	projects map[[2]string]int
}

type resourcesQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	rowQuerier
}

func countLeases(ctx context.Context, q resourcesQuerier) (leasesByScope, error) {
	c := leasesByScope{orgs: map[string]int{}, projects: map[[2]string]int{}}
	rows, err := q.QueryContext(ctx, `SELECT org, project, count(*) FROM runner_runs WHERE state = ? GROUP BY org, project`, string(StateLeased))
	if err != nil {
		return c, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	for rows.Next() {
		var org, project string
		var count int
		if err := rows.Scan(&org, &project, &count); err != nil {
			return c, err
		}
		c.machine += count
		c.orgs[org] += count
		c.projects[[2]string{org, project}] = count
	}
	return c, rows.Err()
}

func atLimit(used, limit int) bool { return limit > 0 && used >= limit }

func resourceDecision(cfg *resourcepolicy.Config, ri RunInfo, counts leasesByScope, now time.Time,
	daily, weekly int64) (resourcepolicy.Decision, resourcepolicy.Settings) {
	orgLimit, limits := cfg.Effective(ri.Org, ri.Project)
	usage := resourcepolicy.Project(now, daily, weekly, limits)
	deferNonUrgent, reduce := usage.Pacing(now, limits.PaceThresholdPercent)
	urgent, _ := cfg.Labels(ri.Org, ri.Project, ri.Flight)
	d := resourcepolicy.Decision{Org: ri.Org, Project: ri.Project, Run: ri.Run, NonUrgent: deferNonUrgent,
		Usage: &usage, Capacity: &resourcepolicy.Capacity{
			MachineLeased: counts.machine, MachineConcurrency: cfg.Machine.Concurrency,
			OrgLeased: counts.orgs[ri.Org], OrgConcurrency: orgLimit,
			ProjectLeased: counts.projects[[2]string{ri.Org, ri.Project}], ProjectConcurrency: limits.Concurrency,
		},
	}
	if reduce {
		d.Concurrent = resourcepolicy.PacedConcurrency(orgLimit, limits.PaceConcurrency)
	}
	switch {
	case usage.StopReason() != "":
		d.Reason = usage.StopReason()
	case deferNonUrgent && !urgent:
		d.Reason = "projected_runway"
	case atLimit(counts.machine, cfg.Machine.Concurrency):
		d.Reason = "machine_concurrency"
	case atLimit(counts.orgs[ri.Org], orgLimit):
		d.Reason = "org_concurrency"
	case atLimit(counts.projects[[2]string{ri.Org, ri.Project}], limits.Concurrency):
		d.Reason = "project_concurrency"
	case atLimit(counts.orgs[ri.Org], d.Concurrent):
		d.Reason = "paced_concurrency"
	default:
		d.Reason = "admitted"
	}
	return d, limits
}

// deferral decides ri's admission by the policy, leases and usage as they are now, and reports
// whether the policy holds it. The recorded decision is only as new as the last runner that asked.
func (b *Broker) deferral(ctx context.Context, ri RunInfo) (resourcepolicy.Decision, bool, error) {
	cfg := b.resources.Load()
	if !cfg.HasLimits() || ri.State != StateQueued {
		return resourcepolicy.Decision{}, false, nil
	}
	now := b.now()
	counts, err := countLeases(ctx, b.store)
	if err != nil {
		return resourcepolicy.Decision{}, false, err
	}
	daily, weekly, err := resourcepolicy.ReadUsage(ctx, b.store, ri.Org, now)
	if err != nil {
		return resourcepolicy.Decision{}, false, err
	}
	d, _ := resourceDecision(cfg, ri, counts, now, daily, weekly)
	return d, d.Reason != "admitted", nil
}

// oldestAdmissible scans the queue in original order. Placement still determines the set the
// asking runner can serve. A deferred entry keeps its queue sequence and lease-free state.
func (b *Broker) oldestAdmissible(ctx context.Context, tx *eventstore.Tx, cfg *resourcepolicy.Config, org string, placement Placement, now time.Time) (RunInfo, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+runColumns+` FROM runner_runs WHERE state = ?
		AND `+leasable+` ORDER BY queued_seq`, string(StateQueued), org, org, string(placement), string(PlacementContainer), now.UnixNano())
	if err != nil {
		return RunInfo{}, err
	}
	var queued []RunInfo
	for rows.Next() {
		ri, err := scanRun(rows)
		if err != nil {
			_ = rows.Close()
			return RunInfo{}, err
		}
		if placement != PlacementHost || b.hostAllowed == nil || b.hostAllowed(ri.Org, ri.Project) {
			queued = append(queued, ri)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return RunInfo{}, err
	}
	if len(queued) == 0 {
		return RunInfo{}, ErrNoRun
	}
	counts, err := countLeases(ctx, tx)
	if err != nil {
		return RunInfo{}, err
	}
	daily, weekly, err := resourcepolicy.ReadUsage(ctx, tx, org, now)
	if err != nil {
		return RunInfo{}, err
	}
	for _, ri := range queued {
		d, limits := resourceDecision(cfg, ri, counts, now, daily, weekly)
		if d.Reason == "admitted" {
			class, _, err := tower.FlightClass(ctx, tx, org, ri.Flight)
			if err != nil {
				return RunInfo{}, err
			}
			_, risks := cfg.Labels(ri.Org, ri.Project, ri.Flight)
			d.CheckLevel = cfg.CheckLevel(limits, class, risks)
			if ri.FullReview {
				d.CheckLevel = resourcepolicy.Full
			}
			ri.Policy = resourcepolicy.LeasePolicy{Session: limits.Session(), CheckLevel: d.CheckLevel}
			if limits.MaxHandoffs > 0 && ri.Continues == ContinuesHandoff {
				handoffs, err := handoffsInARow(ctx, tx, ri.Task)
				if err != nil {
					return RunInfo{}, err
				}
				if handoffs > limits.MaxHandoffs {
					d.Reason = NeedHandoffLimit
				}
			}
		}
		if d.Reason == "admitted" {
			ri.ResourceDecision = d
			return ri, nil
		}
		if !d.SameAction(ri.ResourceDecision) {
			// Keep the run-stream version and its policy decision in lockstep.
			evs, err := tx.Append(ctx, Stream(ri.Org, ri.Run), ri.Version, ActorDaemon, d.Payload())
			if err != nil {
				return RunInfo{}, err
			}
			ri.Version = evs[0].StreamVersion
		}
		if d.Reason == NeedHandoffLimit {
			if _, err := tx.Append(ctx, Stream(ri.Org, ri.Run), ri.Version, ActorDaemon, Finished{
				Outcome: OutcomeNeedsOwner, Need: NeedHandoffLimit,
			}); err != nil {
				return RunInfo{}, err
			}
		}
	}
	return RunInfo{}, errResourcesDeferred
}

// handoffsInARow counts the sessions of ri's flight, ri included, that a handoff started since the
// owner last acted on the flight or its work last started afresh. The replacement of a lost session
// is not counted and does not end the row.
func handoffsInARow(ctx context.Context, tx *eventstore.Tx, ri Task) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT continues, given FROM runner_runs WHERE org = ? AND flight = ?
		AND generation < ? AND delivery != ? ORDER BY generation DESC`, ri.Org, ri.Flight, ri.Generation, tower.DeliveryValidate)
	if err != nil {
		return 0, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	n := 1
	for rows.Next() {
		var continues, answered string
		if err := rows.Scan(&continues, &answered); err != nil {
			return 0, err
		}
		if answered != "" || continues != ContinuesHandoff && continues != ContinuesLost {
			break
		}
		if continues == ContinuesHandoff {
			n++
		}
	}
	return n, rows.Err()
}

var errResourcesDeferred = errors.New("runner: policy deferred the queue")

// Resources returns the live resource status, recent recorded admission decisions, and what holds
// each older queued run now.
func (b *Broker) Resources(ctx context.Context) (*resourcepolicy.Snapshot, error) {
	cfg := b.resources.Load()
	if cfg == nil {
		return nil, nil
	}
	now := b.now()
	out := &resourcepolicy.Snapshot{At: now.UTC(), MachineConcurrency: cfg.Machine.Concurrency, Scopes: []resourcepolicy.Scope{}}
	counts, err := countLeases(ctx, b.store)
	if err != nil {
		return nil, err
	}
	out.MachineLeased = counts.machine
	var org string
	var daily, weekly int64
	for _, key := range cfg.Scopes() {
		if org != key[0] {
			org = key[0]
			daily, weekly, err = resourcepolicy.ReadUsage(ctx, b.store, org, now)
			if err != nil {
				return nil, err
			}
		}
		project := key[1]
		orgLimit, limits := cfg.Effective(org, project)
		usage := resourcepolicy.Project(now, daily, weekly, limits)
		deferWork, pace := usage.Pacing(now, limits.PaceThresholdPercent)
		st := resourcepolicy.Scope{
			Org: org, Project: project, OrgConcurrency: orgLimit, Limits: limits,
			Usage: usage, DeferNonUrgent: deferWork, HardStop: usage.StopReason(),
			Leased: counts.projects[key],
		}
		if project == "" {
			st.Leased = counts.orgs[org]
		}
		if pace {
			st.PacedConcurrency = resourcepolicy.PacedConcurrency(orgLimit, limits.PaceConcurrency)
		}
		if err := b.store.QueryRowContext(ctx, `SELECT count(*) FROM runner_runs WHERE state = ? AND org = ?
			AND (? = '' OR project = ?)`, string(StateQueued), org, project, project).Scan(&st.Queued); err != nil {
			return nil, err
		}
		out.Scopes = append(out.Scopes, st)
	}
	rows, err := b.store.QueryContext(ctx, `
		WITH recent AS (
			SELECT seq, payload FROM events WHERE type = 'resource.decision' ORDER BY seq DESC LIMIT 50
		)
		SELECT run, payload FROM (
			SELECT seq, '' AS run, payload FROM recent
			UNION ALL
			SELECT queued_seq, run, resource_decision FROM runner_runs
			WHERE state = ? AND resource_decision != '{}' AND resource_decision NOT IN (SELECT payload FROM recent)
		) ORDER BY seq DESC`, string(StateQueued))
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	for rows.Next() {
		var run string
		var data []byte
		var d resourcepolicy.Decision
		if err := rows.Scan(&run, &data); err != nil {
			return nil, err
		}
		if run != "" {
			ri, err := b.Run(ctx, run)
			if err != nil {
				return nil, err
			}
			now, deferred, err := b.deferral(ctx, ri)
			if err != nil {
				return nil, err
			}
			if deferred {
				out.Decisions = append(out.Decisions, now)
			}
			continue
		}
		if err := json.Unmarshal(data, &d); err != nil {
			return nil, fmt.Errorf("decode resource decision: %w", err)
		}
		out.Decisions = append(out.Decisions, d)
	}
	return out, rows.Err()
}

// PreviousHandoff returns the newest handoff before ri, fenced by its Flight and org, when ri
// continues one.
func (b *Broker) PreviousHandoff(ctx context.Context, ri Task) (string, error) {
	return previousHandoff(ctx, b.store, ri)
}

func previousHandoff(ctx context.Context, db rowQuerier, ri Task) (string, error) {
	if ri.Continues != ContinuesHandoff && ri.Continues != NeedHandoffLimit {
		return "", nil
	}
	var handoff string
	err := db.QueryRowContext(ctx, `SELECT handoff FROM runner_runs WHERE org = ? AND flight = ?
		AND generation < ? AND state = ? ORDER BY generation DESC LIMIT 1`, ri.Org, ri.Flight, ri.Generation, string(StateHandoff)).Scan(&handoff)
	if err != nil {
		return "", fmt.Errorf("read preceding session handoff: %w", err)
	}
	return handoff, nil
}

// ReconcileResourcePacing records changed runway alerts even when no runner is polling.
func (b *Broker) ReconcileResourcePacing(ctx context.Context) error {
	if !b.resources.Load().HasLimits() {
		return nil
	}
	return b.store.Update(ctx, func(tx *eventstore.Tx) error {
		cfg := b.resources.Load()
		if !cfg.HasLimits() {
			return nil
		}
		now := b.now()
		var org string
		var daily, weekly int64
		for _, key := range cfg.Scopes() {
			if org != key[0] {
				org = key[0]
				var err error
				daily, weekly, err = resourcepolicy.ReadUsage(ctx, tx, org, now)
				if err != nil {
					return err
				}
			}
			project := key[1]
			orgLimit, limits := cfg.Effective(org, project)
			usage := resourcepolicy.Project(now, daily, weekly, limits)
			deferWork, pace := usage.Pacing(now, limits.PaceThresholdPercent)
			d := resourcepolicy.Decision{Org: org, Project: project, NonUrgent: deferWork, Reason: "available", Usage: &usage}
			switch {
			case usage.StopReason() != "":
				d.Reason = usage.StopReason()
			case pace:
				d.Reason = "projected_runway"
				d.Concurrent = resourcepolicy.PacedConcurrency(orgLimit, limits.PaceConcurrency)
			case deferWork:
				d.Reason = "projected_runway"
			}
			stream := "resources/" + strings.Join(key[:], "/")
			var data []byte
			var previous resourcepolicy.Decision
			err := tx.QueryRowContext(ctx, `SELECT payload FROM events WHERE stream = ?
				ORDER BY stream_version DESC LIMIT 1`, stream).Scan(&data)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				if d.Reason == "available" {
					continue
				}
			case err != nil:
				return err
			default:
				if err := json.Unmarshal(data, &previous); err != nil {
					return err
				}
			}
			if !d.SameAction(previous) {
				if _, err := tx.Append(ctx, stream, eventstore.AnyVersion, ActorDaemon, d.Payload()); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
