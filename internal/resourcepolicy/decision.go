package resourcepolicy

import (
	"fmt"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/eventstore"
)

// Session is the daemon's immutable policy for a leased Pilot.
type Session struct {
	Turns          int   `json:"max_turns,omitempty"`
	ContextTokens  int64 `json:"max_context_tokens,omitempty"`
	WallSeconds    int   `json:"max_wall_seconds,omitempty"`
	HandoffSeconds int   `json:"handoff_seconds,omitempty"`
}

// Active reports whether a session can reach a configured limit.
func (s Session) Active() bool {
	return s.Turns > 0 || s.ContextTokens > 0 || s.WallSeconds > 0
}

// Session returns the executable session limits.
func (s Settings) Session() Session {
	handoff := s.HandoffSeconds
	if s.MaxTurns != 0 || s.MaxContextTokens != 0 || s.MaxWallSeconds != 0 {
		handoff = prefer(handoff, 30)
	}
	return Session{Turns: s.MaxTurns, ContextTokens: s.MaxContextTokens, WallSeconds: s.MaxWallSeconds, HandoffSeconds: handoff}
}

// LeasePolicy is fixed when the daemon grants a lease.
type LeasePolicy struct {
	Session    Session       `json:"session,omitzero"`
	CheckLevel string        `json:"check_level,omitempty"`
	Routing    RouteDecision `json:"routing,omitzero"`
}

// Decision records a changed admission or pacing decision for a queued run.
type Decision struct {
	Usage    *Usage    `json:"usage,omitempty"`
	Capacity *Capacity `json:"capacity,omitempty"`

	Org        string        `json:"org"`
	Project    string        `json:"project"`
	Run        string        `json:"run"`
	Reason     string        `json:"reason"`
	Routing    RouteDecision `json:"routing,omitzero"`
	NonUrgent  bool          `json:"defer_non_urgent,omitempty"`
	Concurrent int           `json:"paced_concurrency,omitempty"`
	CheckLevel string        `json:"check_level,omitempty"`
}

func (Decision) EventType() string { return "resource.decision" }
func (Decision) EventVersion() int { return 2 }

type decisionV1 struct {
	Usage      *Usage    `json:"usage,omitempty"`
	Capacity   *Capacity `json:"capacity,omitempty"`
	Org        string    `json:"org"`
	Project    string    `json:"project"`
	Run        string    `json:"run"`
	Reason     string    `json:"reason"`
	NonUrgent  bool      `json:"defer_non_urgent,omitempty"`
	Concurrent int       `json:"paced_concurrency,omitempty"`
	CheckLevel string    `json:"check_level,omitempty"`
}

func (decisionV1) EventType() string { return "resource.decision" }
func (decisionV1) EventVersion() int { return 1 }

// DecisionPayloads returns every version of the resource decision event.
func DecisionPayloads() []eventstore.Payload { return []eventstore.Payload{decisionV1{}, Decision{}} }

// Payload keeps the original event format for decisions without routing.
func (d Decision) Payload() eventstore.Payload {
	if d.Routing.Reason != "" {
		return d
	}
	return decisionV1{Usage: d.Usage, Capacity: d.Capacity, Org: d.Org, Project: d.Project, Run: d.Run, Reason: d.Reason,
		NonUrgent: d.NonUrgent, Concurrent: d.Concurrent, CheckLevel: d.CheckLevel}
}

// Scope shows the usage and effective limits for a project or org.
type Scope struct {
	Org              string   `json:"org"`
	Project          string   `json:"project,omitempty"`
	Leased           int      `json:"leased"`
	Queued           int      `json:"queued"`
	OrgConcurrency   int      `json:"org_concurrency"`
	Limits           Settings `json:"limits"`
	Usage            Usage    `json:"usage"`
	DeferNonUrgent   bool     `json:"defer_non_urgent"`
	PacedConcurrency int      `json:"paced_concurrency,omitempty"`
	HardStop         string   `json:"hard_stop,omitempty"`
}

// Snapshot is the resource policy portion of daemon status.
type Snapshot struct {
	MachineConcurrency int        `json:"machine_concurrency"`
	MachineLeased      int        `json:"machine_leased"`
	At                 time.Time  `json:"at"`
	Scopes             []Scope    `json:"scopes"`
	Decisions          []Decision `json:"decisions,omitempty"`
}

// PacedConcurrency lowers the org's effective cap where that cap is above one.
// One slot remains available for urgent work until a hard allowance is spent.
func PacedConcurrency(orgConcurrency, requested int) int {
	requested = max(1, requested)
	if orgConcurrency == 0 {
		return requested
	}
	return min(requested, max(1, orgConcurrency-1))
}

// Capacity reports the counts and limits considered when deciding admission.
type Capacity struct {
	MachineLeased      int `json:"machine_leased"`
	MachineConcurrency int `json:"machine_concurrency"`
	OrgLeased          int `json:"org_leased"`
	OrgConcurrency     int `json:"org_concurrency"`
	ProjectLeased      int `json:"project_leased"`
	ProjectConcurrency int `json:"project_concurrency"`
}

// SameAction ignores the changing measurements behind an unchanged decision.
func (d Decision) SameAction(old Decision) bool {
	d.Usage, old.Usage = nil, nil
	d.Capacity, old.Capacity = nil, nil
	return d == old
}

// Summary is the action taken, rendered for any of the owner views.
func (d Decision) Summary() string {
	text := strings.ReplaceAll(d.Reason, "_", " ")
	if d.NonUrgent {
		text += ", defer non-urgent"
	}
	if d.Concurrent > 0 {
		text += fmt.Sprintf(", pace to %d concurrent", d.Concurrent)
	}
	if d.CheckLevel != "" {
		text += ", checks " + d.CheckLevel
	}
	if d.Routing.Reason != "" {
		text += ", Pilot " + d.Routing.String()
	}
	return text
}
