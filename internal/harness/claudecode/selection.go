package claudecode

import (
	"fmt"

	"github.com/ar4mirez/lucy/internal/harness"
)

// ValidateSelection checks explicit native model IDs and effort combinations supported by the pin.
// An alias could resolve to a different model after qualification.
func ValidateSelection(s harness.Selection) error {
	if s.Harness != Name || s.Version != Pinned {
		return fmt.Errorf("supported harness: %s at %s", Name, Pinned)
	}
	switch s.Model {
	case "claude-opus-4-6", "claude-sonnet-4-6":
		if s.Effort == "xhigh" {
			return fmt.Errorf("model %s does not support xhigh effort", s.Model)
		}
	case "claude-opus-4-7", "claude-opus-4-8", "claude-opus-5", "claude-opus-5-5", "claude-opus-5-6",
		"claude-sonnet-5", "claude-sonnet-5-5", "claude-sonnet-5-6", "claude-haiku-5-5":
	default:
		return fmt.Errorf("unsupported native Claude model ID %q", s.Model)
	}
	switch s.Effort {
	case "low", "medium", "high", "xhigh", "max":
		return nil
	}
	return fmt.Errorf("unsupported Claude Code effort %q", s.Effort)
}

func (Adapter) ValidateSelection(s harness.Selection) error { return ValidateSelection(s) }
