package bench

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// ComparisonResults holds the latest replay for each configuration and "org/case".
type ComparisonResults map[Configuration]map[string]Compared

// Comparisons reads the named replays for org, or for every org when org is empty.
func Comparisons(ctx context.Context, q Querier, org string) (ComparisonResults, error) {
	query, args := `SELECT org, id, record FROM bench_replays WHERE configuration <> ''`, []any{}
	if org != "" {
		query, args = query+` AND org = ?`, append(args, org)
	}
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	out := ComparisonResults{}
	for rows.Next() {
		var org, id, record string
		if err := rows.Scan(&org, &id, &record); err != nil {
			return nil, err
		}
		var r Compared
		if err := json.Unmarshal([]byte(record), &r); err != nil {
			return nil, err
		}
		byCase := out[r.Configuration]
		if byCase == nil {
			byCase = map[string]Compared{}
			out[r.Configuration] = byCase
		}
		byCase[org+"/"+id] = r
	}
	return out, rows.Err()
}

// Configurations returns the recorded configurations in name, family and harness order.
func (results ComparisonResults) Configurations() []Configuration {
	return slices.SortedFunc(maps.Keys(results), func(a, b Configuration) int {
		return strings.Compare(a.Key(), b.Key())
	})
}

// ComparisonReport uses the ordinary scoring for one named configuration and class.
type ComparisonReport struct {
	Configuration Configuration
	ClassReport
	CostTokens int64
}

// Reports scores the classes with a recorded comparison, counting cases in each class
// that still need a replay as pending. Failed attempts may also have a token cost.
func (results ComparisonResults) Reports(cases []Case) []ComparisonReport {
	var out []ComparisonReport
	for _, config := range results.Configurations() {
		byCase := results[config]
		replays := make(map[string]Replayed, len(byCase))
		costs := map[string]int64{}
		for _, c := range cases {
			id := c.Org + "/" + c.ID
			if r, ok := byCase[id]; ok {
				replays[id] = r.Replayed
				class := c.Org + "/" + c.Class
				cost := int64(0)
				if Current(c, r.Replayed, true) {
					cost = r.CostTokens
				}
				costs[class] += cost
			}
		}
		for _, r := range Report(cases, replays) {
			if cost, ok := costs[r.Org+"/"+r.Class]; ok {
				out = append(out, ComparisonReport{Configuration: config, ClassReport: r, CostTokens: cost})
			}
		}
	}
	return out
}
