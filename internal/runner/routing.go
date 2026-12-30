package runner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/harness"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
	"github.com/ar4mirez/lucy/internal/tower"
)

// RoutingBench reads the current existing benchmark gate and its evidence in the lease transaction.
type RoutingBench func(ctx context.Context, tx *eventstore.Tx, org, runway, class string) (evidence string, passed bool, err error)

func (b *Broker) route(ctx context.Context, tx *eventstore.Tx, cfg *resourcepolicy.Config, ri RunInfo) (resourcepolicy.RouteDecision, error) {
	var d resourcepolicy.RouteDecision
	if ri.Validation() || ri.ReviewOnly() {
		return d, nil
	}
	table := cfg.Routing(ri.Org, ri.Project)
	var previous []byte
	// Read past non-Pilot generations. With no routing history this is a single indexed lookup.
	err := tx.QueryRowContext(ctx, `SELECT run_policy FROM runner_runs
		WHERE org = ? AND flight = ? AND generation < ?
		AND json_type(run_policy, '$.routing') IS NOT NULL ORDER BY generation DESC LIMIT 1`,
		ri.Org, ri.Flight, ri.Generation).Scan(&previous)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return d, err
	}
	var prior resourcepolicy.LeasePolicy
	var escalation RoutingEscalation
	if len(previous) > 0 {
		if err := json.Unmarshal(previous, &prior); err != nil {
			return d, err
		}
		var data []byte
		err := tx.QueryRowContext(ctx, `SELECT routing_escalation FROM runner_runs
			WHERE org = ? AND flight = ? AND generation < ? AND routing_escalation != ''
			ORDER BY generation LIMIT 1`, ri.Org, ri.Flight, ri.Generation).Scan(&data)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return d, err
		default:
			if err := json.Unmarshal(data, &escalation); err != nil {
				return d, err
			}
		}
	}
	if table == nil {
		if escalation.Reason != "" {
			d = resourcepolicy.RouteDecision{Class: prior.Routing.Class, Setting: escalation.To, Reason: "escalated"}
		}
		return d, nil
	}
	class, _, err := tower.FlightClass(ctx, tx, ri.Org, ri.Flight)
	if err != nil {
		return d, err
	}
	var acceptance string
	if class != "" {
		err := tx.QueryRowContext(ctx, `SELECT coalesce(json_extract(payload, '$.acceptance'), '') FROM events
			WHERE stream = ? AND type IN ('task.dispatched', 'task.respecified') ORDER BY stream_version DESC LIMIT 1`,
			"task/"+ri.Org+"/"+ri.Flight).Scan(&acceptance)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return d, err
		}
	}
	d, candidate, revision := cfg.Route(ri.Org, ri.Project, ri.Flight, class, ri.Goal, acceptance)
	if ri.Refresh != "" {
		d.Reason = "refresh"
		return d, nil
	}
	if escalation.Reason != "" {
		d.Reason = "escalated"
		return d, nil
	}
	if candidate == (harness.Selection{}) {
		return d, nil
	}
	if prior.Routing.Setting != (harness.Selection{}) && prior.Routing.Setting != candidate {
		// A prior setting missing from the owner order cannot establish a safe downgrade.
		previousRank, candidateRank := -1, -1
		for i, item := range table.Settings {
			switch item.Selection {
			case prior.Routing.Setting:
				previousRank = i
			case candidate:
				candidateRank = i
			}
		}
		if previousRank < 0 || candidateRank > previousRank {
			d.Reason = "flight_strength_floor"
			return d, nil
		}
	}
	stream := resourcepolicy.RoutingStream(ri.Org, ri.Project, class)
	var proof resourcepolicy.RoutingProof
	var data []byte
	var actor string
	var seq, at int64
	var version int
	err = tx.QueryRowContext(ctx, `SELECT seq, occurred_at, actor, type_version, payload FROM events WHERE stream = ? AND type = 'routing.proof'
		ORDER BY stream_version DESC LIMIT 1`, stream).Scan(&seq, &at, &actor, &version, &data)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		d.Reason = "proof_missing"
		return d, nil
	case err != nil || actor != ActorDaemon || version != proof.EventVersion() || at <= 0 || at > b.now().UnixNano() || json.Unmarshal(data, &proof) != nil:
		d.Reason = "proof_unreadable"
		return d, nil
	}
	var blocked int
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM events WHERE stream = ? AND type = 'routing.regressed' AND seq > ?)`, stream, seq).Scan(&blocked)
	if err != nil {
		d.Reason = "proof_unreadable"
		return d, nil
	}
	if blocked != 0 {
		d.Reason = "proof_regressed"
		return d, nil
	}
	if why := proof.Match(revision, candidate, d.Setting); why != "" {
		d.Reason = why
		if why == "proof_failed" {
			return d, b.regress(ctx, tx, stream, seq, why)
		}
		return d, nil
	}
	if b.RoutingBench == nil {
		d.Reason = "proof_unreadable"
		return d, nil
	}
	evidence, passed, err := b.RoutingBench(ctx, tx, ri.Org, ri.Project, class)
	switch {
	case err != nil:
		d.Reason = "proof_unreadable"
	case !passed:
		d.Reason = "proof_regressed"
		return d, b.regress(ctx, tx, stream, seq, "bench_gate_closed")
	case evidence != proof.BenchEvidence:
		d.Reason = "proof_stale"
		// Latch even if a case edit is later reversed.
		return d, b.regress(ctx, tx, stream, seq, "bench_evidence_changed")
	default:
		d.Reference = d.Setting
		d.Setting, d.Candidate, d.ProofSeq, d.Reason = candidate, true, seq, "qualified_class"
	}
	return d, nil
}

func (b *Broker) regress(ctx context.Context, tx *eventstore.Tx, stream string, seq int64, reason string) error {
	_, err := tx.Append(ctx, stream, eventstore.AnyVersion, ActorDaemon, resourcepolicy.RoutingRegression{ProofSeq: seq, Reason: reason})
	return err
}

// RoutingEscalation records a work-preserving retry after the normal fix rounds are exhausted.
type RoutingEscalation struct {
	From   harness.Selection `json:"from"`
	To     harness.Selection `json:"to"`
	Reason string            `json:"reason"`
}

func (RoutingEscalation) EventType() string { return "run.routing_escalated" }
func (RoutingEscalation) EventVersion() int { return 1 }

// recordQualityFailure is called with pe.mu held after classifying a failed validation turn.
func (pe *processExecution) recordQualityFailure(quality bool) {
	if quality {
		pe.qualityFailures++
	}
	pe.routingFailure = quality && pe.qualityFailures >= 2
}

// verifyRoutingRetry runs after the Pilot exits. If the work cannot be recovered, the
// ordinary needs-owner outcome holds and the existing checkout retention keeps its work.
func (pe *processExecution) verifyRoutingRetry() {
	pe.mu.Lock()
	verify := pe.routingCandidate && pe.routingFailure && !pe.stopped && !pe.routingChecked &&
		(pe.need == NeedChecks || pe.need == NeedReview) && pe.handoffCheckpoint != nil
	pe.routingChecked = pe.routingChecked || verify
	pe.mu.Unlock()
	if !verify {
		return
	}
	if issue := pe.handoffCheckpoint(); issue != "" {
		pe.note("lucy: stronger Pilot retry held because " + issue)
		return
	}
	pe.mu.Lock()
	pe.routingRetry = !pe.stopped
	pe.mu.Unlock()
}
