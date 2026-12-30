// Package resourcepolicy resolves the owner's dispatch and session limits.
package resourcepolicy

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/ar4mirez/lucy/internal/spec"
)

const (
	Kind  = "ResourcePolicy"
	Full  = "full"
	Light = "light"
)

// Settings holds partial owner settings. Zero means the field was absent.
type Settings struct {
	Concurrency          int               `json:"concurrency,omitempty"`
	MaxTurns             int               `json:"maxTurns,omitempty"`
	MaxContextTokens     int64             `json:"maxContextTokens,omitempty"`
	MaxWallSeconds       int               `json:"maxWallSeconds,omitempty"`
	MaxHandoffs          int               `json:"maxHandoffs,omitempty"`
	HandoffSeconds       int               `json:"handoffSeconds,omitempty"`
	DailyTokens          int64             `json:"dailyTokens,omitempty"`
	WeeklyTokens         int64             `json:"weeklyTokens,omitempty"`
	PaceConcurrency      int               `json:"paceConcurrency,omitempty"`
	PaceThresholdPercent int               `json:"paceThresholdPercent,omitempty"`
	ChecksByClass        map[string]string `json:"checksByClass,omitempty"`
}

type orgConfig struct {
	Limits   Settings            `json:"limits"`
	Projects map[string]Settings `json:"projects"`
}

// Config is immutable after loading.
type Config struct {
	Machine     Settings             `json:"machine"`
	Defaults    Settings             `json:"defaults"`
	Orgs        map[string]orgConfig `json:"orgs"`
	flights     map[[3]string]spec.Resource
	routing     map[[2]string]*spec.Routing
	routingOnly bool
	scopes      map[[2]string]bool
}

// Load returns nil when there is no policy. A refused policy must never disable its limits.
func Load(set spec.Set) (*Config, error) {
	for _, r := range set.Results {
		if (r.Kind == Kind || r.Source.File == spec.ResourcePolicyFile) && !r.Valid() {
			c, _ := r.Condition(spec.ConditionValid)
			return nil, fmt.Errorf("resource policy %s: %s", r.Source, c.Message)
		}
	}
	cfg := &Config{routingOnly: true, scopes: map[[2]string]bool{}, flights: map[[3]string]spec.Resource{},
		routing: map[[2]string]*spec.Routing{}}
	for _, r := range set.Admitted() {
		org, name := r.Metadata.Namespace, r.Metadata.Name
		switch r.Kind {
		case Kind:
			data, err := json.Marshal(r.Spec)
			if err != nil {
				return nil, fmt.Errorf("encode resource policy: %w", err)
			}
			if err := json.Unmarshal(data, cfg); err != nil {
				return nil, fmt.Errorf("decode resource policy: %w", err)
			}
			cfg.routingOnly = false
		case "Airspace":
			cfg.scopes[[2]string{org, ""}] = true
		case "Runway":
			cfg.scopes[[2]string{org, ""}] = true
			cfg.scopes[[2]string{org, name}] = true
			table, err := spec.ReadRouting(r)
			if err != nil {
				return nil, fmt.Errorf("routing on %s/%s: %w", org, name, err)
			}
			if table != nil {
				cfg.routing[[2]string{org, name}] = table
			}
		case "Flight":
			project, _ := r.Spec["runway"].(string)
			cfg.flights[[3]string{org, project, name}] = r
		}
	}
	for org, c := range cfg.Orgs {
		cfg.scopes[[2]string{org, ""}] = true
		for project := range c.Projects {
			cfg.scopes[[2]string{org, project}] = true
		}
	}
	if cfg.routingOnly && len(cfg.routing) == 0 {
		return nil, nil
	}
	return cfg, nil
}

// HasLimits distinguishes a Runway table from an independently configured ResourcePolicy.
func (c *Config) HasLimits() bool { return c != nil && !c.routingOnly }

// overlay inherits absent settings and replaces the defaults of named classes.
func overlay(base, override Settings) Settings {
	base.Concurrency = prefer(override.Concurrency, base.Concurrency)
	base.MaxTurns = prefer(override.MaxTurns, base.MaxTurns)
	base.MaxContextTokens = prefer(override.MaxContextTokens, base.MaxContextTokens)
	base.MaxWallSeconds = prefer(override.MaxWallSeconds, base.MaxWallSeconds)
	base.MaxHandoffs = prefer(override.MaxHandoffs, base.MaxHandoffs)
	base.HandoffSeconds = prefer(override.HandoffSeconds, base.HandoffSeconds)
	base.DailyTokens = prefer(override.DailyTokens, base.DailyTokens)
	base.WeeklyTokens = prefer(override.WeeklyTokens, base.WeeklyTokens)
	base.PaceConcurrency = prefer(override.PaceConcurrency, base.PaceConcurrency)
	base.PaceThresholdPercent = prefer(override.PaceThresholdPercent, base.PaceThresholdPercent)
	if len(override.ChecksByClass) != 0 {
		classes := make(map[string]string, len(base.ChecksByClass)+len(override.ChecksByClass))
		maps.Copy(classes, base.ChecksByClass)
		maps.Copy(classes, override.ChecksByClass)
		base.ChecksByClass = classes
	}
	return base
}

func prefer[T ~int | ~int64](value, fallback T) T {
	if value == 0 {
		return fallback
	}
	return value
}

func ceiling[T ~int | ~int64](value, cap T) T {
	if value == 0 {
		return cap
	}
	if cap == 0 {
		return value
	}
	return min(value, cap)
}

// Effective returns the aggregate org limit and the project's effective settings. Machine
// concurrency is a separate aggregate ceiling, read directly from Config.Machine.
func (c *Config) Effective(org, project string) (orgConcurrency int, limits Settings) {
	orgCfg := c.Orgs[org]
	base := overlay(c.Defaults, orgCfg.Limits)
	orgConcurrency = ceiling(base.Concurrency, c.Machine.Concurrency)
	limits = overlay(base, orgCfg.Projects[project])
	limits.Concurrency = ceiling(limits.Concurrency, c.Machine.Concurrency)
	limits.MaxTurns = ceiling(limits.MaxTurns, c.Machine.MaxTurns)
	limits.MaxContextTokens = ceiling(limits.MaxContextTokens, c.Machine.MaxContextTokens)
	limits.MaxWallSeconds = ceiling(limits.MaxWallSeconds, c.Machine.MaxWallSeconds)
	limits.MaxHandoffs = ceiling(limits.MaxHandoffs, c.Machine.MaxHandoffs)
	limits.HandoffSeconds = ceiling(limits.HandoffSeconds, c.Machine.HandoffSeconds)
	limits.DailyTokens = ceiling(limits.DailyTokens, c.Machine.DailyTokens)
	limits.WeeklyTokens = ceiling(limits.WeeklyTokens, c.Machine.WeeklyTokens)
	limits.PaceConcurrency = ceiling(limits.PaceConcurrency, c.Machine.PaceConcurrency)
	limits.PaceThresholdPercent = max(limits.PaceThresholdPercent, c.Machine.PaceThresholdPercent)
	if len(c.Machine.ChecksByClass) != 0 {
		classes := make(map[string]string, len(limits.ChecksByClass)+len(c.Machine.ChecksByClass))
		maps.Copy(classes, c.Machine.ChecksByClass)
		maps.Copy(classes, limits.ChecksByClass)
		for class, level := range c.Machine.ChecksByClass {
			if level == Full {
				classes[class] = Full
			}
		}
		limits.ChecksByClass = classes
	}
	if session := limits.Session(); session.Active() {
		limits.MaxHandoffs = prefer(limits.MaxHandoffs, 8)
		limits.HandoffSeconds = session.HandoffSeconds
	}
	return orgConcurrency, limits
}

// riskNames are the risk labels that raise a Flight to full checks.
var riskNames = []string{
	"auth", "billing", "credential", "credentials", "isolation", "merge", "merge-path", "migration", "migrations",
	"production-deploy", "production-deploys", "push", "push-path", "security",
}

// CheckLevel resolves the Flight's class and its owner's risk labels. It is empty when neither a
// risk nor an applicable checksByClass chooses a level: the checks then run as without a policy.
func (c *Config) CheckLevel(limits Settings, class string, risks []string) string {
	for _, risk := range risks {
		if slices.Contains(riskNames, risk) {
			return Full
		}
	}
	if len(limits.ChecksByClass) == 0 {
		return ""
	}
	if level := limits.ChecksByClass[class]; class != "" && level != "" {
		return level
	}
	return Full
}

// FlightLabels reads trusted metadata from the daemon's Flight resource. A risk is the value of the
// label risk, or what follows risk/ in a label's key.
func FlightLabels(labels map[string]string) (urgent bool, risks []string) {
	urgent = labels["urgency"] == "urgent"
	for _, key := range slices.Sorted(maps.Keys(labels)) {
		if key == "risk" {
			risks = append(risks, labels[key])
		} else if risk, ok := strings.CutPrefix(key, "risk/"); ok {
			risks = append(risks, risk)
		}
	}
	return urgent, risks
}

// RiskWarnings names each risk label whose risk is not recognized: the class default applies to it.
func RiskWarnings(labels map[string]string) []string {
	_, risks := FlightLabels(labels)
	var out []string
	for _, risk := range risks {
		if !slices.Contains(riskNames, risk) {
			out = append(out, fmt.Sprintf("unrecognized risk label %q: the class default applies; the risks are %s",
				risk, strings.Join(riskNames, ", ")))
		}
	}
	return out
}

// Labels resolves the owner-controlled Flight labels at admission.
func (c *Config) Labels(org, project, flight string) (bool, []string) {
	return FlightLabels(c.flights[[3]string{org, project, flight}].Metadata.Labels)
}

// Scopes returns the configured orgs and projects, in order.
func (c *Config) Scopes() [][2]string {
	out := slices.Collect(maps.Keys(c.scopes))
	slices.SortFunc(out, func(a, b [2]string) int {
		if n := strings.Compare(a[0], b[0]); n != 0 {
			return n
		}
		return strings.Compare(a[1], b[1])
	})
	return out
}
