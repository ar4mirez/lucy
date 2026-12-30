package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/ar4mirez/lucy/internal/bench"
	"github.com/ar4mirez/lucy/internal/eventstore"
)

// routingBenchEvidence binds proof to the case contents, current replays and threshold.
func routingBenchEvidence(ctx context.Context, tx *eventstore.Tx, org, runway, class string) (string, bool, error) {
	cases, err := bench.List(ctx, tx, org)
	if err != nil {
		return "", false, err
	}
	replays, err := bench.Replays(ctx, tx, org)
	if err != nil {
		return "", false, err
	}
	gates, err := bench.RecordedGates(ctx, tx, org)
	if err != nil {
		return "", false, err
	}
	gate := bench.DefaultGate
	if g, ok := gates[org]; ok {
		gate = g.Gate
	}
	type item struct {
		ID, Digest string
		Replay     bench.Replayed
	}
	var inputs []item
	var classCases []bench.Case
	inRunway := false
	for _, c := range cases {
		if c.Class != class {
			continue
		}
		inRunway = inRunway || c.Runway == runway
		classCases = append(classCases, c)
		inputs = append(inputs, item{c.ID, bench.Digest(c), replays[c.Org+"/"+c.ID]})
	}
	if !inRunway {
		return "", false, nil
	}
	slices.SortFunc(inputs, func(a, b item) int { return strings.Compare(a.ID, b.ID) })
	rows := bench.Report(classCases, replays)
	if len(rows) != 1 {
		return "", false, nil
	}
	passed, _ := bench.Judge(rows[0], gate)
	revision, err := bench.RoutingEvidenceSeq(ctx, tx, org, class)
	if err != nil {
		return "", false, err
	}
	data, err := json.Marshal(struct {
		Revision int64
		Gate     bench.Gate
		Cases    []item
	}{revision, gate, inputs})
	if err != nil {
		return "", false, err
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), passed, nil
}
