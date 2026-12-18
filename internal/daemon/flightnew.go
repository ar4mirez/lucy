package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/config"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/flightnew"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/takeover"
)

// FlightCreated is appended when the owner writes a Flight with flights.new (lucy flight new, the
// MCP tool flight_new), under the caller's name, before the reload that loads it.
type FlightCreated struct {
	Org       string `json:"org"`
	Flight    string `json:"flight"`
	File      string `json:"file"`   // relative to the config directory
	SHA256    string `json:"sha256"` // of the file as written
	By        string `json:"by"`
	FromIssue int    `json:"from_issue,omitempty"`
}

// EventType implements eventstore.Payload.
func (FlightCreated) EventType() string { return "config.flight_created" }

// EventVersion implements eventstore.Payload.
func (FlightCreated) EventVersion() int { return 1 }

// issueReader reads a forge issue of a Runway's repository, named org/runway.
type issueReader func(ctx context.Context, repo string, number int) (flightnew.Issue, error)

// newFlight serves flights.new (docs/tech/flight-new.md): it builds the Flight, checks it against
// the config directory as lucy config validate does, and, unless p asks for a dry run or anything
// is refused, writes it, records FlightCreated under by and reloads. It holds reloadMu throughout,
// so no reload (lucy config reload, SIGHUP) runs between the check and the write.
func (h *hostedTower) newFlight(ctx context.Context, store *eventstore.Store, dir string, p api.FlightNewParams, by string, issue issueReader,
	enabled bool, gate func(ctx context.Context, a takeover.Ask) error, refresh func(set spec.Set) error) (api.FlightNewResult, error) {
	r := flightnew.Request{Org: p.Org, Name: p.Name, Runway: p.Runway, Class: p.Class, Closes: p.Closes, Goal: p.Goal,
		Acceptance: p.Acceptance, Autonomy: p.Autonomy, Delivery: p.Delivery, Shape: p.Shape, FromIssue: p.FromIssue}
	out := api.FlightNewResult{Org: p.Org, DryRun: p.DryRun}
	if p.FromIssue > 0 {
		iss, err := issue(ctx, p.Org+"/"+p.Runway, p.FromIssue)
		if err != nil {
			out.Refused = []string{fmt.Sprintf("issue #%d of Runway %s/%s cannot be read through the org's forge: %v", p.FromIssue, p.Org, p.Runway, err)}
			return out, nil
		}
		var problems []string
		r, problems = flightnew.Prefill(r, iss)
		out.Refused = problems
	}
	dir, err := resourcesDir(dir)
	if err != nil {
		return api.FlightNewResult{}, err
	}
	h.reloadMu.Lock()
	defer h.reloadMu.Unlock()
	d := flightnew.Build(dir, r, h.nameInUse)
	out.Flight, out.File, out.YAML, out.Posture, out.Inherits = d.Name, d.Rel, string(d.YAML), string(d.Posture), d.Inherits
	out.Refused = append(out.Refused, d.Problems...)
	if len(out.Refused) > 0 || p.DryRun {
		return out, nil
	}
	ctx = context.WithoutCancel(ctx) // from here on, the write, its record and the reload finish together
	if err := flightnew.Write(dir, d); err != nil {
		if errors.Is(err, flightnew.ErrExists) {
			out.Refused = []string{fmt.Sprintf("file %s already exists in the config directory; lucy flight new never overwrites one", d.Rel)}
			return out, nil
		}
		return api.FlightNewResult{}, fmt.Errorf("daemon: write the Flight: %w", err)
	}
	sum := sha256.Sum256(d.YAML)
	if _, err := store.Append(ctx, DaemonStream, eventstore.AnyVersion, by, FlightCreated{Org: d.Org, Flight: d.Name, File: d.Rel,
		SHA256: hex.EncodeToString(sum[:]), By: by, FromIssue: p.FromIssue}); err != nil {
		if rmErr := flightnew.Remove(dir, d); rmErr != nil {
			h.log.Error("a written Flight could not be recorded nor removed", "file", d.Rel, "err", rmErr)
		}
		return api.FlightNewResult{}, fmt.Errorf("daemon: record the Flight: %w", err)
	}
	out.Written, out.By = true, by
	h.log.Info("flight written by the owner", "org", d.Org, "flight", d.Name, "file", d.Rel, "by", by)
	rel, err := h.reloadLocked(ctx, store, dir, enabled, gate, refresh)
	if err != nil {
		return out, fmt.Errorf("daemon: the Flight %s/%s is written, but the reload failed: %w", d.Org, d.Name, err)
	}
	out.Reload = &rel
	return out, nil
}

// resourcesDir is dir, or the default config directory when it is empty.
func resourcesDir(dir string) (string, error) {
	if dir != "" {
		return dir, nil
	}
	return config.ResourcesDir()
}

// nameInUse says where the Tower already has a flight of that name, in any org and any state: the
// Tower's flight names are one namespace, and a finished flight keeps its name.
func (h *hostedTower) nameInUse(name string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	st, ok := h.tw.Flight(name)
	if !ok {
		return ""
	}
	return fmt.Sprintf("the Tower has flight %s of org %s (%s) under it", st.ID, st.Org, st.State)
}

// readIssue reads an issue through the org's verified forge, as the Tower's reads go.
func (f *hostedForge) readIssue(ctx context.Context, repo string, number int) (flightnew.Issue, error) {
	if s, ok := f.forRepo(ctx, repo).(stubForge); ok {
		return flightnew.Issue{}, s.err
	}
	iss, err := f.client.Issue(ctx, repo, number)
	if err != nil {
		return flightnew.Issue{}, err
	}
	return flightnew.Issue{Number: iss.Number, Title: iss.Title, Body: iss.Body, Open: iss.Open}, nil
}
