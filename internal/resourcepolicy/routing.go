package resourcepolicy

import (
	"slices"
	"strings"

	"github.com/ar4mirez/lucy/internal/harness"
	"github.com/ar4mirez/lucy/internal/spec"
)

// RouteDecision records the selected Pilot setting and the reason it was selected.
type RouteDecision struct {
	Reference harness.Selection `json:"reference,omitzero"`
	Setting   harness.Selection `json:"setting"`
	Class     string            `json:"class,omitempty"`
	Reason    string            `json:"reason"`
	Candidate bool              `json:"candidate,omitempty"`
	ProofSeq  int64             `json:"proof_seq,omitempty"`
}

func (d RouteDecision) String() string {
	return d.Setting.String() + " (" + strings.ReplaceAll(d.Reason, "_", " ") + ")"
}

// Routing returns the table for a Runway, if configured.
func (c *Config) Routing(org, runway string) *spec.Routing {
	if c == nil {
		return nil
	}
	return c.routing[[2]string{org, runway}]
}

// Route returns the strongest choice and, where applicable, a lower candidate to verify.
func (c *Config) Route(org, runway, flight, class, runGoal, runAcceptance string) (RouteDecision, harness.Selection, string) {
	table := c.Routing(org, runway)
	if table == nil {
		return RouteDecision{}, harness.Selection{}, ""
	}
	best := RouteDecision{Class: class, Setting: table.Settings[0].Selection, Reason: "runway_default"}
	r := c.flights[[3]string{org, runway, flight}]
	labels := r.Metadata.Labels
	_, risks := FlightLabels(labels)
	if len(risks) > 0 || protectedClass(class) {
		best.Reason = "protected_work"
		return best, harness.Selection{}, ""
	}
	declared, _ := r.Spec["class"].(string)
	goal, _ := r.Spec["goal"].(string)
	acceptance, _ := r.Spec["acceptance"].(string)
	if class == "" || class != declared || strings.TrimSpace(goal) == "" || strings.TrimSpace(goal) != strings.TrimSpace(runGoal) || strings.TrimSpace(acceptance) == "" || strings.TrimSpace(acceptance) != strings.TrimSpace(runAcceptance) {
		best.Reason = "unclassified_or_ambiguous"
		return best, harness.Selection{}, ""
	}
	for _, label := range append([]string{"routing/ambiguous", "routing/design"}, table.RaiseOnLabels...) {
		if _, ok := labels[label]; ok {
			best.Reason = "difficulty_label"
			return best, harness.Selection{}, ""
		}
	}
	rule, ok := table.Classes[class]
	if !ok || rule.Setting == table.Default {
		return best, harness.Selection{}, ""
	}
	for _, setting := range table.Settings[1:] {
		if setting.Name == rule.Setting {
			return best, setting.Selection, rule.Revision
		}
	}
	return best, harness.Selection{}, ""
}

func protectedClass(class string) bool {
	if slices.Contains(riskNames, class) {
		return true
	}
	for _, word := range strings.Split(class, "-") {
		if word == "design" || word == "architecture" || word == "ambiguous" || slices.Contains(riskNames, word) {
			return true
		}
	}
	return false
}

// RoutingUsage is one merged-PR token group. Average is over the PRs with known usage.
type RoutingUsage struct {
	Org          string            `json:"org"`
	Runway       string            `json:"runway"`
	Class        string            `json:"class,omitempty"`
	Setting      harness.Selection `json:"setting,omitzero"`
	PullRequests int               `json:"pull_requests"`
	Unknown      int               `json:"unknown_usage"`
	Average      *float64          `json:"average_tokens,omitempty"`
}
