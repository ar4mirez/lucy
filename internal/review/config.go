// Package review is lucy's review of a run's work before it is pushed (LUCY-VAL-003, LUCY-SEC-008):
// diff-scoped, from a context pack the daemon builds from the run's own worktree slot, by a model
// of another family than the implementer's (or recorded as same-family), with a security lens when
// the diff touches a security-sensitive path. The daemon runs it, never the runner or the Pilot, so
// its result cannot be forged; the push gate requires a review of the exact commit with no blocker.
//
// A Runway's reviewer is an ai-sdlc AdapterBinding, interface CodeAnalysis, type lucy-review, one
// per Runway in its org's namespace:
//
//	apiVersion: ai-sdlc.io/v1alpha1
//	kind: AdapterBinding
//	metadata: { name: web-review, namespace: acme }
//	spec:
//	  interface: CodeAnalysis
//	  type: lucy-review
//	  version: 1.0.0
//	  config:
//	    runway: web
//	    route: models          # the org's gateway route for model calls; the gateway holds the key
//	    model: <model>
//	    family: openai         # the model's family; the implementer's is the harness's
//	    dailyTokens: 400000    # with the supervisor's, the org's model tokens for a UTC day
//	    securityPaths: ["internal/auth/**"]
//	    maxContextBytes: 200000
//	    docs:                  # the docs check (LUCY-VAL-004); optional
//	      model: <a cheaper model on the same route>
//	      surfaces:
//	        - name: cli
//	          paths: ["cmd/lucy/**"]               # the code a surface's documents describe
//	          docs: ["README.md", "docs/cli/**"]   # those documents
//	          enforcement: soft                    # stale docs recorded, not blocking; hard by default
//
// It is read through an allowlist, as lucy-check is: anything else refuses the binding, a refused
// binding is not used, and a Runway named by more than one has none. A Runway without a reviewer
// fails the review gate, and its work waits for the owner.
package review

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/ar4mirez/lucy/internal/pathguard"
	"github.com/ar4mirez/lucy/internal/spec"
)

// The binding lucy reads.
const (
	Interface   = "CodeAnalysis"
	BindingType = "lucy-review"
	ConfigMajor = 1
)

// Limits.
const (
	DefaultContextBytes = 200_000
	MaxContextBytes     = 1_000_000
	MaxSecurityPaths    = 64
	MaxSurfaces         = 32
	maxSurfaceGlobs     = 32
)

// Enforcement of a documented surface: stale documentation of a hard surface is a blocker; of a
// soft one it is recorded and shown, never blocking.
const (
	Hard = "hard"
	Soft = "soft"
)

// Docs is a Runway's docs check: the documented surfaces, and the cheaper model that checks them.
type Docs struct {
	Model    string
	Surfaces []Surface
}

// Surface is one documented surface: the code, by globs from the repository's root, and the
// documents that describe it.
type Surface struct {
	Name        string
	Paths, Docs []string
	Enforcement string
}

// Config is one Runway's reviewer.
type Config struct {
	Org, Runway   string
	Route, Model  string
	Family        string
	DailyTokens   int64
	SecurityPaths []string
	ContextBytes  int
	Docs          *Docs // nil: no docs check
}

var (
	nameRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	modelRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)
	familyRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
)

// BindingFrom reads one Runway's reviewer from an admitted AdapterBinding: ok false for another
// binding; the Runway's id it names even when it refuses it, so a refused second binding still
// leaves the Runway with none.
func BindingFrom(r spec.Resource) (c Config, id string, ok bool, err error) {
	if r.APIVersion != spec.CoreAPIVersion || r.Kind != "AdapterBinding" {
		return Config{}, "", false, nil
	}
	if iface, _ := r.Spec["interface"].(string); iface != Interface {
		return Config{}, "", false, nil
	}
	if typ, _ := r.Spec["type"].(string); typ != BindingType {
		return Config{}, "", false, nil
	}
	cfg, _ := r.Spec["config"].(map[string]any)
	runway, _ := cfg["runway"].(string)
	if runway != "" {
		id = r.Metadata.Namespace + "/" + runway
	}
	fail := func(format string, a ...any) (Config, string, bool, error) {
		return Config{}, id, true, fmt.Errorf("review: binding %s: "+format, append([]any{r.ID()}, a...)...)
	}
	for k := range r.Spec {
		if !slices.Contains([]string{"interface", "type", "version", "config"}, k) {
			return fail("spec.%s is not read by lucy-review", k)
		}
	}
	version, _ := r.Spec["version"].(string)
	if m, _, _ := strings.Cut(version, "."); m != fmt.Sprint(ConfigMajor) {
		return fail("version %q; this lucy reads %d.x", version, ConfigMajor)
	}
	if cfg == nil {
		return fail("has no config")
	}
	for k := range cfg {
		if !slices.Contains([]string{"runway", "route", "model", "family", "dailyTokens", "securityPaths", "maxContextBytes", "docs"}, k) {
			return fail("config.%s is not read by lucy-review", k)
		}
	}
	c = Config{Org: r.Metadata.Namespace, Runway: runway, ContextBytes: DefaultContextBytes}
	c.Route, _ = cfg["route"].(string)
	c.Model, _ = cfg["model"].(string)
	c.Family, _ = cfg["family"].(string)
	switch {
	case !nameRE.MatchString(c.Runway):
		return fail("config.runway must name a Runway")
	case !nameRE.MatchString(c.Route):
		return fail("config.route must name a route of the org's gateway")
	case !modelRE.MatchString(c.Model):
		return fail("config.model must name a model")
	case !familyRE.MatchString(c.Family):
		return fail("config.family must name the model's family, such as openai")
	}
	n, ok := number(cfg["dailyTokens"])
	if !ok || n < 1 || n > 100_000_000 {
		return fail("config.dailyTokens must be 1 to 100000000")
	}
	c.DailyTokens = n
	if v, set := cfg["maxContextBytes"]; set {
		n, ok := number(v)
		if !ok || n < 1000 || n > MaxContextBytes {
			return fail("config.maxContextBytes must be 1000 to %d", MaxContextBytes)
		}
		c.ContextBytes = int(n)
	}
	if v, set := cfg["securityPaths"]; set {
		list, ok := v.([]any)
		if !ok || len(list) > MaxSecurityPaths {
			return fail("config.securityPaths must list at most %d globs", MaxSecurityPaths)
		}
		for i, g := range list {
			s, _ := g.(string)
			if !pathguard.ValidGlob(s) {
				return fail("config.securityPaths[%d] is not a glob", i)
			}
			c.SecurityPaths = append(c.SecurityPaths, s)
		}
	}
	if v, set := cfg["docs"]; set {
		d, err := docsFrom(v)
		if err != nil {
			return fail("config.docs: %v", err)
		}
		c.Docs = d
	}
	return c, id, true, nil
}

func docsFrom(v any) (*Docs, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("must be a map of model and surfaces")
	}
	for k := range m {
		if k != "model" && k != "surfaces" {
			return nil, fmt.Errorf("%s is not read by lucy-review", k)
		}
	}
	d := &Docs{}
	d.Model, _ = m["model"].(string)
	if !modelRE.MatchString(d.Model) {
		return nil, fmt.Errorf("model must name a model")
	}
	list, ok := m["surfaces"].([]any)
	if !ok || len(list) == 0 || len(list) > MaxSurfaces {
		return nil, fmt.Errorf("surfaces must list 1 to %d surfaces", MaxSurfaces)
	}
	seen := map[string]bool{}
	for i, v := range list {
		sm, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("surfaces[%d] must be a map", i)
		}
		for k := range sm {
			if !slices.Contains([]string{"name", "paths", "docs", "enforcement"}, k) {
				return nil, fmt.Errorf("surfaces[%d].%s is not read by lucy-review", i, k)
			}
		}
		s := Surface{Enforcement: Hard}
		s.Name, _ = sm["name"].(string)
		if !nameRE.MatchString(s.Name) || seen[s.Name] {
			return nil, fmt.Errorf("surfaces[%d].name must be a unique short name", i)
		}
		seen[s.Name] = true
		if e, set := sm["enforcement"]; set {
			s.Enforcement, _ = e.(string)
			if s.Enforcement != Hard && s.Enforcement != Soft {
				return nil, fmt.Errorf("surfaces[%d].enforcement must be hard or soft", i)
			}
		}
		for _, key := range []string{"paths", "docs"} {
			globs, ok := sm[key].([]any)
			if !ok || len(globs) == 0 || len(globs) > maxSurfaceGlobs {
				return nil, fmt.Errorf("surfaces[%d].%s must list 1 to %d globs", i, key, maxSurfaceGlobs)
			}
			for j, g := range globs {
				gs, _ := g.(string)
				if !pathguard.ValidGlob(gs) {
					return nil, fmt.Errorf("surfaces[%d].%s[%d] is not a glob", i, key, j)
				}
				if key == "paths" {
					s.Paths = append(s.Paths, gs)
				} else {
					s.Docs = append(s.Docs, gs)
				}
			}
		}
		d.Surfaces = append(d.Surfaces, s)
	}
	return d, nil
}

func number(v any) (int64, bool) {
	switch n := v.(type) {
	case interface{ Int64() (int64, error) }:
		i, err := n.Int64()
		return i, err == nil
	case int:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		return int64(n), n == float64(int64(n))
	}
	return 0, false
}

// Bindings reads every Runway's reviewer, by "org/runway". A Runway named by more than one
// lucy-review binding, refused or not, has none.
func Bindings(rs []spec.Resource) (map[string]Config, []error) {
	out := map[string]Config{}
	count := map[string]int{}
	var errs []error
	for _, r := range rs {
		c, id, ok, err := BindingFrom(r)
		if !ok {
			continue
		}
		if id != "" {
			count[id]++
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out[id] = c
	}
	for id, n := range count {
		if n > 1 {
			delete(out, id)
			errs = append(errs, fmt.Errorf("review: runway %s has more than one lucy-review binding; none is used", id))
		}
	}
	return out, errs
}
