package check

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/eventstore"
)

// StreamPrefix starts each org's check stream.
const StreamPrefix = "check/"

// Stream is org's check stream.
func Stream(org string) string { return StreamPrefix + org }

// Ran records one stage's result on one tree, by whoever ran it (the actor).
type Ran struct {
	Runway string `json:"runway"`
	Result
}

// EventType and EventVersion implement eventstore.Payload.
func (Ran) EventType() string { return "check.stage_ran" }
func (Ran) EventVersion() int { return 1 }

// Payloads are lucy check's events, for an eventstore.Registry.
func Payloads() []eventstore.Payload { return []eventstore.Payload{Ran{}} }

// Projector keeps the latest result of each stage key: the cache.
type Projector struct{}

// Name implements eventstore.Projector.
func (Projector) Name() string { return "check_results" }

// Version implements eventstore.Projector.
func (Projector) Version() int { return 1 }

// Reset implements eventstore.Projector.
func (Projector) Reset(ctx context.Context, tx eventstore.Execer) error {
	for _, q := range []string{
		`DROP TABLE IF EXISTS check_results`,
		`CREATE TABLE check_results (org TEXT NOT NULL, key TEXT NOT NULL, runway TEXT NOT NULL, result TEXT NOT NULL,
			actor TEXT NOT NULL, seq INTEGER NOT NULL, PRIMARY KEY (org, key))`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// Apply implements eventstore.Projector.
func (Projector) Apply(ctx context.Context, tx eventstore.Execer, e eventstore.Event) error {
	if e.Type != (Ran{}).EventType() {
		return nil
	}
	org, ok := strings.CutPrefix(e.Stream, StreamPrefix)
	if !ok || org == "" {
		return fmt.Errorf("check: %s on stream %q", e.Type, e.Stream)
	}
	var p Ran
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		return err
	}
	res, err := json.Marshal(p.Result)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO check_results (org, key, runway, result, actor, seq) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (org, key) DO UPDATE SET runway = excluded.runway, result = excluded.result, actor = excluded.actor, seq = excluded.seq`,
		org, p.Key, p.Runway, string(res), e.Actor, e.Seq)
	return err
}

// Querier reads the store.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Recorded is a kept result and who recorded it.
type Recorded struct {
	Result
	Actor string
	Seq   int64
}

// Lookup returns the kept results of org's keys, by key.
func Lookup(ctx context.Context, q Querier, org string, keys []string) (map[string]Recorded, error) {
	out := map[string]Recorded{}
	for _, k := range keys {
		rows, err := q.QueryContext(ctx, `SELECT result, actor, seq FROM check_results WHERE org = ? AND key = ?`, org, k)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var res string
			var r Recorded
			if err := rows.Scan(&res, &r.Actor, &r.Seq); err != nil {
				_ = rows.Close() // the scan error is what matters
				return nil, err
			}
			if err := json.Unmarshal([]byte(res), &r.Result); err != nil {
				_ = rows.Close()
				return nil, err
			}
			out[k] = r
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Valid checks a result as the daemon accepts it for the cache: a known outcome and enforcement,
// hashes of the right shape, the key matching its tree and config, and a capped tail.
func Valid(r Result) error {
	hex := func(s string, n int) bool {
		if len(s) != n {
			return false
		}
		for _, c := range s {
			if !strings.ContainsRune("0123456789abcdef", c) {
				return false
			}
		}
		return true
	}
	switch {
	case !nameRE.MatchString(r.Stage):
		return fmt.Errorf("stage %q is not a stage name", r.Stage)
	case r.Outcome != Pass && r.Outcome != Fail:
		return fmt.Errorf("only a pass or a fail is kept, not %q", r.Outcome)
	case r.Enforcement != Hard && r.Enforcement != Soft:
		return fmt.Errorf("enforcement is hard or soft")
	case !hex(r.Tree, 40) && !hex(r.Tree, 64):
		return fmt.Errorf("tree is not a git tree hash")
	case !hex(r.Config, 64) || !hex(r.Key, 64):
		return fmt.Errorf("config and key are SHA-256 hashes")
	case r.Key != (Stage{}).keyOf(r.Tree, r.Config):
		return fmt.Errorf("key does not match the tree and config")
	case len(r.Tail) > TailBytes:
		return fmt.Errorf("tail is over %d bytes", TailBytes)
	case r.Duration < 0 || r.Duration > MaxTimeout+time.Minute:
		return fmt.Errorf("duration is out of bounds")
	}
	return nil
}
