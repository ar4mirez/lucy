// Package check is lucy check (LUCY-VAL-001, LUCY-VAL-006): a Runway's build, test and lint run as
// plain processes, with no agent driving them and only their failures shown, each stage's result
// cached by the work tree's hash and the stage's own config hash.
//
// A Runway's checks are an ai-sdlc AdapterBinding (LUCY-SPEC-016): interface CodeAnalysis, type
// lucy-check, one per Runway, in its org's namespace.
//
//	apiVersion: ai-sdlc.io/v1alpha1
//	kind: AdapterBinding
//	metadata: { name: web-checks, namespace: acme }
//	spec:
//	  interface: CodeAnalysis
//	  type: lucy-check
//	  version: 1.0.0
//	  config:
//	    runway: web
//	    stages:
//	      - { name: build, run: [go, build, ./...] }
//	      - { name: test, run: [go, test, ./...], timeout: 20m }
//	      - { name: lint, run: [golangci-lint, run], enforcement: soft }
//
// Each stage runs an argv array, never a shell string. The config is read through an allowlist:
// anything else refuses the binding, and a refused binding is not used, so its Runway has no checks.
// A Runway without checks never has its pull requests pushed unchecked: they wait for the owner.
package check

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/spec"
)

// The binding lucy reads.
const (
	Interface   = "CodeAnalysis"
	BindingType = "lucy-check"
	ConfigMajor = 1 // the binding versions this lucy reads: 1.x
)

// Limits.
const (
	MaxStages      = 16
	MaxArgs        = 64
	MaxArgBytes    = 1024
	DefaultTimeout = 10 * time.Minute
	MaxTimeout     = time.Hour
)

// Enforcements: a hard stage that fails fails the check; a soft one is reported only.
const (
	Hard = "hard"
	Soft = "soft"
)

// Stage is one check: a program and its arguments, run in the work tree.
type Stage struct {
	Name        string        `json:"name"`
	Run         []string      `json:"run"`
	Timeout     time.Duration `json:"timeout"`
	Enforcement string        `json:"enforcement"`
}

// ConfigHash is the stage's own config hash: a result is reused only for the same stage config.
func (s Stage) ConfigHash() string {
	b, _ := json.Marshal(s) // a Stage always encodes
	d := sha256.Sum256(b)
	return hex.EncodeToString(d[:])
}

// Key is the cache key of the stage's result on tree: the tree's hash and the stage's config hash.
func (s Stage) Key(tree string) string { return s.keyOf(tree, s.ConfigHash()) }

func (Stage) keyOf(tree, config string) string {
	d := sha256.Sum256([]byte(tree + "\x00" + config))
	return hex.EncodeToString(d[:])
}

// Config is one Runway's checks.
type Config struct {
	Org, Runway string
	Stages      []Stage
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// BindingFrom reads one Runway's checks from an admitted AdapterBinding. It returns ok false for a
// binding of another interface or type, and an error for a lucy-check binding it cannot read.
func BindingFrom(r spec.Resource) (c Config, ok bool, err error) {
	if r.APIVersion != spec.CoreAPIVersion || r.Kind != "AdapterBinding" {
		return Config{}, false, nil
	}
	if iface, _ := r.Spec["interface"].(string); iface != Interface {
		return Config{}, false, nil
	}
	if typ, _ := r.Spec["type"].(string); typ != BindingType {
		return Config{}, false, nil
	}
	fail := func(format string, a ...any) (Config, bool, error) {
		return Config{}, true, fmt.Errorf("check: binding %s: "+format, append([]any{r.ID()}, a...)...)
	}
	for k := range r.Spec {
		if !slices.Contains([]string{"interface", "type", "version", "config"}, k) {
			return fail("spec.%s is not read by lucy-check", k)
		}
	}
	version, _ := r.Spec["version"].(string)
	if m, _, _ := strings.Cut(version, "."); m != fmt.Sprint(ConfigMajor) {
		return fail("version %q; this lucy reads %d.x", version, ConfigMajor)
	}
	cfg, _ := r.Spec["config"].(map[string]any)
	if cfg == nil {
		return fail("has no config")
	}
	for k := range cfg {
		if k != "runway" && k != "stages" {
			return fail("config.%s is not read by lucy-check", k)
		}
	}
	c.Org = r.Metadata.Namespace
	c.Runway, _ = cfg["runway"].(string)
	if !nameRE.MatchString(c.Runway) {
		return fail("config.runway must name a Runway")
	}
	list, ok := cfg["stages"].([]any)
	if !ok || len(list) == 0 || len(list) > MaxStages {
		return fail("config.stages must list 1 to %d stages", MaxStages)
	}
	for i, item := range list {
		s, err := stageFrom(item)
		if err != nil {
			return fail("config.stages[%d]: %v", i, err)
		}
		if slices.ContainsFunc(c.Stages, func(o Stage) bool { return o.Name == s.Name }) {
			return fail("config.stages[%d]: stage %q appears twice", i, s.Name)
		}
		c.Stages = append(c.Stages, s)
	}
	return c, true, nil
}

func stageFrom(item any) (Stage, error) {
	m, ok := item.(map[string]any)
	if !ok {
		return Stage{}, fmt.Errorf("not a mapping")
	}
	for k := range m {
		if !slices.Contains([]string{"name", "run", "timeout", "enforcement"}, k) {
			return Stage{}, fmt.Errorf("%s is not read by lucy-check", k)
		}
	}
	s := Stage{Timeout: DefaultTimeout, Enforcement: Hard}
	s.Name, _ = m["name"].(string)
	if !nameRE.MatchString(s.Name) {
		return Stage{}, fmt.Errorf("name: lower-case letters, digits and '-', at most 32")
	}
	args, ok := m["run"].([]any)
	if !ok || len(args) == 0 || len(args) > MaxArgs {
		return Stage{}, fmt.Errorf("run is a list of 1 to %d strings: the program and its arguments, never a shell string", MaxArgs)
	}
	for i, a := range args {
		str, ok := a.(string)
		if !ok || len(str) > MaxArgBytes || strings.ContainsRune(str, 0) || (i == 0 && strings.TrimSpace(str) == "") {
			return Stage{}, fmt.Errorf("run[%d] is not a string of at most %d bytes", i, MaxArgBytes)
		}
		s.Run = append(s.Run, str)
	}
	if strings.ContainsAny(s.Run[0], " \t\n") && len(s.Run) == 1 {
		return Stage{}, fmt.Errorf("run[0] %q looks like a shell command line: list the program and each argument separately", s.Run[0])
	}
	if v, ok := m["timeout"]; ok {
		str, _ := v.(string)
		d, err := time.ParseDuration(str)
		if err != nil || d <= 0 || d > MaxTimeout {
			return Stage{}, fmt.Errorf("timeout is a duration such as 20m, at most %s", MaxTimeout)
		}
		s.Timeout = d
	}
	if v, ok := m["enforcement"]; ok {
		s.Enforcement, _ = v.(string)
		if s.Enforcement != Hard && s.Enforcement != Soft {
			return Stage{}, fmt.Errorf("enforcement is hard or soft")
		}
	}
	return s, nil
}

// Bindings reads every Runway's checks from the admitted resources, by "org/runway". A Runway
// named by more than one lucy-check binding has none: none of them is used.
func Bindings(rs []spec.Resource) (map[string]Config, []error) {
	out := map[string]Config{}
	dup := map[string]bool{}
	var errs []error
	for _, r := range rs {
		c, ok, err := BindingFrom(r)
		if !ok {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		id := c.Org + "/" + c.Runway
		if _, seen := out[id]; seen || dup[id] {
			errs = append(errs, fmt.Errorf("check: runway %s has more than one lucy-check binding; none is used", id))
			delete(out, id)
			dup[id] = true
			continue
		}
		out[id] = c
	}
	return out, errs
}
