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
	MaxSessions          int               `json:"maxSessions,omitempty"`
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
	Machine  Settings             `json:"machine"`
	Defaults Settings             `json:"defaults"`
	Orgs     map[string]orgConfig `json:"orgs"`
	flights  map[[3]string]spec.Metadata
	scopes   map[[2]string]bool
}

// Load returns nil when there is no policy. A refused policy must never disable its limits.
func Load(set spec.Set) (*Config, error) {
	for _, r := range set.Results {
		if (r.Kind == Kind || r.Source.File == spec.ResourcePolicyFile) && !r.Valid() {
			c, _ := r.Condition(spec.ConditionValid)
			return nil, fmt.Errorf("resource policy %s: %s", r.Source, c.Message)
		}
	}
	for _, r := range set.Admitted() {
		if r.Kind != Kind {
			continue
		}
		data, err := json.Marshal(r.Spec)
		if err != nil {
			return nil, fmt.Errorf("encode resource policy: %w", err)
		}
		var cfg Config
		if err := json.Unmarshal(data, &cfg); err != nil {
			return nil, fmt.Errorf("decode resource policy: %w", err)
		}
		cfg.scopes = map[[2]string]bool{}
		cfg.flights = map[[3]string]spec.Metadata{}
		for org, c := range cfg.Orgs {
			cfg.scopes[[2]string{org, ""}] = true
			for project := range c.Projects {
				cfg.scopes[[2]string{org, project}] = true
			}
		}
		for _, resource := range set.Admitted() {
			org, name := resource.Metadata.Namespace, resource.Metadata.Name
			switch resource.Kind {
			case "Airspace":
				cfg.scopes[[2]string{org, ""}] = true
			case "Runway":
				cfg.scopes[[2]string{org, ""}] = true
				cfg.scopes[[2]string{org, name}] = true
			case "Flight":
				project, _ := resource.Spec["runway"].(string)
				cfg.flights[[3]string{org, project, name}] = resource.Metadata
			}
		}
		return &cfg, nil
	}
	return nil, nil
}

// overlay inherits absent settings and replaces the defaults of named classes.
func overlay(base, override Settings) Settings {
	base.Concurrency = prefer(override.Concurrency, base.Concurrency)
	base.MaxTurns = prefer(override.MaxTurns, base.MaxTurns)
	base.MaxContextTokens = prefer(override.MaxContextTokens, base.MaxContextTokens)
	base.MaxWallSeconds = prefer(override.MaxWallSeconds, base.MaxWallSeconds)
	base.MaxSessions = prefer(override.MaxSessions, base.MaxSessions)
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
	limits.MaxSessions = ceiling(limits.MaxSessions, c.Machine.MaxSessions)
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
		limits.MaxSessions = prefer(limits.MaxSessions, 8)
		limits.HandoffSeconds = session.HandoffSeconds
	}
	return orgConcurrency, limits
}

// CheckLevel resolves the Flight's class and its owner's risk labels.
func (c *Config) CheckLevel(limits Settings, class string, risks []string) string {
	if class == "" || c.Machine.ChecksByClass[class] == Full {
		return Full
	}
	for _, risk := range risks {
		switch strings.ToLower(strings.TrimSpace(risk)) {
		case "security", "credential", "credentials", "isolation", "merge", "push", "merge-path", "push-path",
			"migration", "migrations", "billing", "auth", "production-deploy", "production-deploys":
			return Full
		}
	}
	if level := limits.ChecksByClass[class]; level != "" {
		return level
	}
	if c.Machine.ChecksByClass[class] == Light {
		return Light
	}
	return Full
}

// FlightLabels reads trusted metadata from the daemon's Flight resource.
func FlightLabels(labels map[string]string) (urgent bool, risks []string) {
	urgent = labels["urgency"] == "urgent"
	risks = strings.FieldsFunc(labels["risk"], func(r rune) bool { return r == ',' || r == ' ' })
	for key := range labels {
		risk := strings.TrimPrefix(strings.TrimPrefix(key, "risk/"), "risk.")
		risks = append(risks, risk)
	}
	return urgent, risks
}

// Labels resolves the owner-controlled Flight labels at admission.
func (c *Config) Labels(org, project, flight string) (bool, []string) {
	return FlightLabels(c.flights[[3]string{org, project, flight}].Labels)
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
