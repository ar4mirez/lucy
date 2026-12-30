package runner

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/ar4mirez/lucy/internal/harness"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
	"github.com/ar4mirez/lucy/internal/tower"
)

// RoutingUsage summarizes the existing run ledger for merged pull requests. Each setting on a PR
// gets its own contribution, including work spent before escalation.
func (b *Broker) RoutingUsage(ctx context.Context) ([]resourcepolicy.RoutingUsage, error) {
	rows, err := b.store.QueryContext(ctx, `
		WITH merged AS (
			SELECT f.org, f.flight, e.stream, min(e.seq) AS seq, json_extract(e.payload, '$.pr') AS pr
			FROM (SELECT DISTINCT org, flight FROM runner_runs) f
			CROSS JOIN events e ON e.stream = 'task/' || f.org || '/' || f.flight
			WHERE e.type IN ('task.takeoff', 'task.merged_outside')
			GROUP BY f.org, f.flight HAVING pr > 0
		)
		SELECT r.org, r.project, coalesce(json_extract(d.payload, '$.class'), ''), merged.pr,
			r.run_policy, r.input_tokens + r.output_tokens + r.cache_read_tokens + r.cache_write_tokens
		FROM runner_runs r
		JOIN merged ON merged.org = r.org AND merged.flight = r.flight
		JOIN events d ON d.stream = merged.stream AND d.stream_version = 1
		WHERE r.fence > 0 AND r.queued_seq < merged.seq AND r.delivery != ? AND r.continues != ?`,
		tower.DeliveryValidate, NeedReviewUnavailable)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	type group struct {
		org, runway, class string
		setting            harness.Selection
	}
	type total struct {
		count   int64
		unknown bool
	}
	groups := map[group]map[int]total{}
	for rows.Next() {
		var key group
		var pr int
		var tokens int64
		var data []byte
		var lease resourcepolicy.LeasePolicy
		if err := rows.Scan(&key.org, &key.runway, &key.class, &pr, &data, &tokens); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &lease); err != nil {
			return nil, err
		}
		key.setting = lease.Routing.Setting
		if groups[key] == nil {
			groups[key] = map[int]total{}
		}
		t := groups[key][pr]
		t.count += tokens
		t.unknown = t.unknown || tokens == 0
		groups[key][pr] = t
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var result []resourcepolicy.RoutingUsage
	for k, prs := range groups {
		r := resourcepolicy.RoutingUsage{Org: k.org, Runway: k.runway, Class: k.class, Setting: k.setting, PullRequests: len(prs)}
		var sum int64
		for _, pr := range prs {
			if pr.unknown {
				r.Unknown++
			} else {
				sum += pr.count
			}
		}
		if known := r.PullRequests - r.Unknown; known > 0 {
			mean := float64(sum) / float64(known)
			r.Average = &mean
		}
		result = append(result, r)
	}
	slices.SortFunc(result, func(a, b resourcepolicy.RoutingUsage) int {
		return strings.Compare(a.Org+"/"+a.Runway+"/"+a.Class+"/"+a.Setting.String(), b.Org+"/"+b.Runway+"/"+b.Class+"/"+b.Setting.String())
	})
	return result, nil
}
