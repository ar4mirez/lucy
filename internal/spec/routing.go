package spec

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/ar4mirez/lucy/internal/harness"
	"github.com/ar4mirez/lucy/internal/harness/claudecode"
)

// Routing is the owner-declared Pilot policy for one Runway.
type Routing struct {
	Default       string                `json:"default"`
	Settings      []RoutingSetting      `json:"settings"`
	Classes       map[string]ClassRoute `json:"classes,omitempty"`
	RaiseOnLabels []string              `json:"raiseOnLabels,omitempty"`
}

type RoutingSetting struct {
	Name string `json:"name"`
	harness.Selection
}

type ClassRoute struct {
	Setting  string `json:"setting"`
	Revision string `json:"revision"`
}

// ReadRouting returns the table on a Runway. Admit validates it before returning the resource.
func ReadRouting(r Resource) (*Routing, error) {
	raw, present := r.Spec["routing"]
	if !present {
		return nil, nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var t Routing
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, err
	}
	if len(t.Settings) == 0 || t.Default != t.Settings[0].Name {
		return nil, fmt.Errorf("routing.default must name the first (strongest) setting")
	}
	names := map[string]bool{}
	selections := map[harness.Selection]bool{}
	for i := range t.Settings {
		s := &t.Settings[i]
		if s.Version == "" && s.Harness == claudecode.Name {
			s.Version = claudecode.Pinned
		}
		if err := claudecode.ValidateSelection(s.Selection); err != nil {
			return nil, fmt.Errorf("routing setting %q: %w", s.Name, err)
		}
		if names[s.Name] || selections[s.Selection] {
			return nil, fmt.Errorf("routing setting %q repeats a name or execution setting", s.Name)
		}
		names[s.Name], selections[s.Selection] = true, true
	}
	for _, class := range slices.Sorted(maps.Keys(t.Classes)) {
		if !names[t.Classes[class].Setting] {
			return nil, fmt.Errorf("routing class %q names an unknown setting", class)
		}
	}
	return &t, nil
}
