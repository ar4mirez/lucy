package bench

import (
	"encoding/json/v2"
	"io"
	"regexp"

	"github.com/ar4mirez/lucy/internal/shadow"
)

// ReviewerHarness is the daemon's existing review harness.
const ReviewerHarness = "lucy-review"

// MaxConfigurations bounds the list in one comparison.
const MaxConfigurations = 50

// Configuration selects a reviewer family and harness by name. The Runway supplies
// the route and all execution limits.
type Configuration struct {
	Name        string `json:"name"`
	ModelFamily string `json:"model_family"`
	Harness     string `json:"harness"`
}

// Key identifies a configuration across runs. The empty configuration is the ordinary replay.
func (c Configuration) Key() string {
	if c == (Configuration{}) {
		return ""
	}
	return c.Name + "/" + c.ModelFamily + "/" + c.Harness
}

var familyRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// ValidateConfigurations checks the comparison before any replay is queued.
func ValidateConfigurations(configs []Configuration) error {
	if len(configs) > MaxConfigurations {
		return refuse("a comparison accepts at most %d configurations", MaxConfigurations)
	}
	seen := make(map[string]bool, len(configs))
	for i, c := range configs {
		switch {
		case !nameRE.MatchString(c.Name) || shadow.LooksLikeCredential(c.Name):
			return refuse("configuration %d needs a short lowercase name", i+1)
		case seen[c.Name]:
			return refuse("duplicate configuration name %q", c.Name)
		case !familyRE.MatchString(c.ModelFamily) || shadow.LooksLikeCredential(c.ModelFamily):
			return refuse("configuration %q needs a short lowercase model_family", c.Name)
		case c.Harness != ReviewerHarness:
			return refuse("configuration %q has an unsupported harness; supported: %s", c.Name, ReviewerHarness)
		}
		seen[c.Name] = true
	}
	return nil
}

// ParseConfigurations reads a nonempty JSON list of named reviewer configurations.
func ParseConfigurations(r io.Reader) ([]Configuration, error) {
	const maxBytes = 16 << 10
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBytes {
		return nil, refuse("configuration file exceeds %d bytes", maxBytes)
	}
	var configs []Configuration
	// Decoder diagnostics can quote arbitrary untrusted field names.
	if err := json.Unmarshal(data, &configs, json.RejectUnknownMembers(true)); err != nil || len(configs) == 0 {
		return nil, refuse("use a nonempty JSON array with only name, model_family and harness in each configuration")
	}
	if err := ValidateConfigurations(configs); err != nil {
		return nil, err
	}
	return configs, nil
}
