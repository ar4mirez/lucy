package bench

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/spec"
)

// Gate is an org's takeover gate (LUCY-VAL-008): a task class may be taken over only when every one
// of its cases replayed, at least CaughtPercent of its correctness blockers were caught, and at least
// MinCaught were, so that a few lucky catches cannot qualify a class.
type Gate struct {
	CaughtPercent int `json:"caught_percent"`
	MinCaught     int `json:"min_caught"`
}

// DefaultGate is the gate of an org whose Airspace sets none: at least 70% of correctness blockers
// caught, and at least three. It is a realistic starting point, meant to be raised as recall improves.
var DefaultGate = Gate{CaughtPercent: 70, MinCaught: 3}

// Gates reads each org's gate from the admitted Airspaces' spec.bench, the default for what it
// leaves out, by org.
func Gates(rs []spec.Resource) map[string]Gate {
	out := map[string]Gate{}
	for _, r := range rs {
		if r.APIVersion != spec.LucyAPIVersion || r.Kind != "Airspace" {
			continue
		}
		g := DefaultGate
		b, _ := r.Spec["bench"].(map[string]any)
		if n, ok := whole(b["caughtPercent"]); ok && n >= 1 && n <= 100 {
			g.CaughtPercent = n
		}
		if n, ok := whole(b["minCaught"]); ok && n >= 1 && n <= 10000 {
			g.MinCaught = n
		}
		out[r.Metadata.Namespace] = g
	}
	return out
}

// whole is v as an int when it is a whole number.
func whole(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		if n == float64(int(n)) {
			return int(n), true
		}
	case json.Number:
		i, err := n.Int64()
		return int(i), err == nil
	}
	return 0, false
}

// GateSet records the gate in force for an org, each time it changes, the default included.
type GateSet struct {
	Gate
}

// EventType and EventVersion implement eventstore.Payload.
func (GateSet) EventType() string { return "bench.gate_set" }
func (GateSet) EventVersion() int { return 1 }

// RecordedGate is an org's recorded gate and the sequence it was recorded at.
type RecordedGate struct {
	Gate
	Seq int64
}

// RecordedGates returns each org's latest recorded gate, of org or every org when org is "".
func RecordedGates(ctx context.Context, q Querier, org string) (map[string]RecordedGate, error) {
	query, args := `SELECT org, record, seq FROM bench_gates`, []any{}
	if org != "" {
		query, args = query+` WHERE org = ?`, append(args, org)
	}
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	out := map[string]RecordedGate{}
	for rows.Next() {
		var o, rec string
		var seq int64
		if err := rows.Scan(&o, &rec, &seq); err != nil {
			return nil, err
		}
		var g GateSet
		if err := json.Unmarshal([]byte(rec), &g); err != nil {
			return nil, err
		}
		out[o] = RecordedGate{Gate: g.Gate, Seq: seq}
	}
	return out, rows.Err()
}

// RecordGates records each org's gate in gates that differs from its latest recorded one (or has
// none recorded yet), as actor, in one transaction so either every change is recorded or none is,
// and returns how many it recorded.
func RecordGates(ctx context.Context, s *eventstore.Store, actor string, gates map[string]Gate) (int, error) {
	n := 0
	err := s.Update(ctx, func(tx *eventstore.Tx) error {
		n = 0
		recorded, err := RecordedGates(ctx, tx, "")
		if err != nil {
			return err
		}
		for _, org := range slices.Sorted(maps.Keys(gates)) {
			g := gates[org]
			if r, ok := recorded[org]; ok && r.Gate == g {
				continue
			}
			if _, err := tx.Append(ctx, Stream(org), eventstore.AnyVersion, actor, GateSet{Gate: g}); err != nil {
				return fmt.Errorf("bench: record org %s's takeover gate: %w", org, err)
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

// Judge decides a class's takeover gate under g: open, or closed with why, in lucy's words.
func Judge(cr ClassReport, g Gate) (bool, string) {
	var why []string
	if cr.Failed > 0 {
		why = append(why, fmt.Sprintf("%d cases failed to replay", cr.Failed))
	}
	if cr.Pending > 0 {
		why = append(why, fmt.Sprintf("%d cases not replayed yet", cr.Pending))
	}
	if cr.Unmeasurable > 0 {
		why = append(why, fmt.Sprintf("%d correctness blockers %s", cr.Unmeasurable, Unmeasurable))
	}
	if cr.Caught < g.MinCaught {
		why = append(why, fmt.Sprintf("%d correctness blockers caught, fewer than the %d required", cr.Caught, g.MinCaught))
	}
	if cr.Caught*100 < g.CaughtPercent*cr.Blocking {
		why = append(why, fmt.Sprintf("%d of %d correctness blockers caught, under the %d%% required", cr.Caught, cr.Blocking, g.CaughtPercent))
	}
	return len(why) == 0, strings.Join(why, "; ")
}

// ErrNoCases is returned by Open and Judged for a class the benchmark holds no case of.
var ErrNoCases = errors.New("bench: the benchmark holds no case of the class")

// Open decides whether org's class may be taken over under its recorded gate (the default when
// none is recorded), from the recorded cases and replays: the check takeover makes before it takes
// a class over.
func Open(ctx context.Context, q Querier, org, class string) (bool, string, error) {
	_, _, open, why, err := Judged(ctx, q, org, class)
	return open, why, err
}

// Judged is Open with the class report and the gate it judged: the gate is returned with
// ErrNoCases too.
func Judged(ctx context.Context, q Querier, org, class string) (ClassReport, Gate, bool, string, error) {
	cases, err := List(ctx, q, org)
	if err != nil {
		return ClassReport{}, Gate{}, false, "", err
	}
	replays, err := Replays(ctx, q, org)
	if err != nil {
		return ClassReport{}, Gate{}, false, "", err
	}
	gates, err := RecordedGates(ctx, q, org)
	if err != nil {
		return ClassReport{}, Gate{}, false, "", err
	}
	g := DefaultGate
	if r, ok := gates[org]; ok {
		g = r.Gate
	}
	for _, cr := range Report(cases, replays) {
		if cr.Class == class {
			open, why := Judge(cr, g)
			return cr, g, open, why, nil
		}
	}
	return ClassReport{}, g, false, "no case of the class in the benchmark", ErrNoCases
}

// RoutingEvidenceSeq is the last change to the class's ordinary benchmark evidence, including a
// gate change that was later reversed. New comparisons leave this evidence alone.
func RoutingEvidenceSeq(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, org, class string) (int64, error) {
	var seq int64
	err := q.QueryRowContext(ctx, `
		SELECT max(
			coalesce((SELECT max(seq) FROM bench_cases WHERE org = ? AND class = ?), 0),
			coalesce((SELECT max(r.seq) FROM bench_replays r JOIN bench_cases c ON c.org = r.org AND c.id = r.id
				WHERE r.org = ? AND c.class = ? AND r.configuration = ''), 0),
			coalesce((SELECT seq FROM bench_gates WHERE org = ?), 0)
		)`, org, class, org, class, org).Scan(&seq)
	return seq, err
}
