package harness

import "fmt"

// Selection is an explicit, pinned harness setting. A zero selection uses the runner's defaults.
type Selection struct {
	Harness string `json:"harness,omitempty"`
	Version string `json:"version,omitempty"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
}

func (s Selection) String() string {
	if s == (Selection{}) {
		return "unknown"
	}
	return fmt.Sprintf("%s %s / %s / %s", s.Harness, s.Version, s.Model, s.Effort)
}

// Selector validates settings an adapter knows how to execute.
type Selector interface {
	ValidateSelection(Selection) error
}
