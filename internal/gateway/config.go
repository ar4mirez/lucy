package gateway

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/ar4mirez/lucy/internal/spec"
)

// An org's gateway is configured by an ai-sdlc AdapterBinding (LUCY-SPEC-016): the gateway is the
// SecretStore binding, of type lucy-gateway, and its config lists the routes.
//
//	apiVersion: ai-sdlc.io/v1alpha1
//	kind: AdapterBinding
//	metadata: { name: gateway, namespace: acme }
//	spec:
//	  interface: SecretStore
//	  type: lucy-gateway
//	  version: 1.0.0
//	  config:
//	    routes:
//	      - name: github
//	        upstream: https://api.github.com
//	        credential: github
//	        scope: repo:acme/web
//	        prefix: "Bearer "
//	        allow:
//	          - { methods: [GET], path: /repos/acme/web }
//
// The config holds no credential, only its name; credentials live in the org's vault.
const (
	Interface    = "SecretStore"
	BindingType  = "lucy-gateway"
	ConfigMajor  = 1 // the binding versions this lucy reads: 1.x
	maxRoutes    = 64
	maxRules     = 64
	maxRuleVerbs = 9
)

// Binding describes the gateway routes and optional GitHub forge for one org.
type Binding struct {
	Routes   []Route
	Forge    string
	Identity string
}

var botLogin = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,99}\[bot\]$`)

// BindingFrom reads one org's gateway routes from an admitted AdapterBinding resource. It
// returns ok false for a binding of another interface or type, and an error for a gateway binding
// it cannot read: an unknown or misspelt key, a value of the wrong type, a route that does not
// check. Nothing in a refused binding is used.
func BindingFrom(r spec.Resource) (org string, binding Binding, ok bool, err error) {
	if r.APIVersion != spec.CoreAPIVersion || r.Kind != "AdapterBinding" {
		return "", Binding{}, false, nil
	}
	if iface, _ := r.Spec["interface"].(string); iface != Interface {
		return "", Binding{}, false, nil
	}
	if typ, _ := r.Spec["type"].(string); typ != BindingType {
		return "", Binding{}, false, nil
	}
	org = r.Metadata.Namespace
	fail := func(format string, a ...any) (string, Binding, bool, error) {
		return "", Binding{}, true, fmt.Errorf("gateway: binding %s: "+format, append([]any{r.ID()}, a...)...)
	}
	version, _ := r.Spec["version"].(string)
	if m, _, _ := strings.Cut(version, "."); m != fmt.Sprint(ConfigMajor) {
		return fail("version %q; this lucy reads %d.x", version, ConfigMajor)
	}
	cfg, _ := r.Spec["config"].(map[string]any)
	if cfg == nil {
		return fail("has no config")
	}
	if err := onlyKeys(cfg, "routes", "forge", "identity"); err != nil {
		return fail("config: %v", err)
	}
	list, ok := cfg["routes"].([]any)
	if !ok || len(list) == 0 || len(list) > maxRoutes {
		return fail("config.routes must list 1 to %d routes", maxRoutes)
	}
	for i, item := range list {
		rt, err := routeFrom(item)
		if err != nil {
			return fail("config.routes[%d]: %v", i, err)
		}
		if checked, err := checkRoute(rt); err != nil {
			return fail("config.routes[%d]: %w", i, err)
		} else if rt.For == PushOnly && checked.upstream.Host != "github.com" {
			return fail("config.routes[%d]: a push-only route must point to https://github.com", i)
		}
		if slices.ContainsFunc(binding.Routes, func(o Route) bool { return o.Name == rt.Name }) {
			return fail("config.routes[%d]: route %q is defined twice", i, rt.Name)
		}
		binding.Routes = append(binding.Routes, rt)
	}
	if err := binding.readForge(cfg); err != nil {
		return fail("config: %w", err)
	}
	return org, binding, true, nil
}

func (b *Binding) readForge(cfg map[string]any) error {
	forge, hasForge := cfg["forge"]
	identity, hasIdentity := cfg["identity"]
	if !hasForge && !hasIdentity {
		return nil
	}
	b.Forge, _ = forge.(string)
	b.Identity, _ = identity.(string)
	if b.Forge == "" || !botLogin.MatchString(b.Identity) {
		return fmt.Errorf("forge and its GitHub App bot identity are required together")
	}
	for _, rt := range b.Routes {
		if rt.Name != b.Forge {
			continue
		}
		// The route has already passed checkRoute.
		checked, _ := checkRoute(rt)
		if rt.For != DaemonOnly || checked.upstream.Host != "api.github.com" || checked.upstream.Path != "" ||
			checked.upstream.ForceQuery || !checked.allowed(http.MethodPost, "/graphql") {
			return fmt.Errorf("forge route must be daemon-only and allow POST /graphql at https://api.github.com")
		}
		return nil
	}
	return fmt.Errorf("forge names an undefined route")
}

func routeFrom(item any) (Route, error) {
	m, ok := item.(map[string]any)
	if !ok {
		return Route{}, fmt.Errorf("not a mapping")
	}
	if err := onlyKeys(m, "name", "upstream", "credential", "githubApp", "scope", "header", "prefix", "for", "allow"); err != nil {
		return Route{}, err
	}
	var r Route
	for key, dst := range map[string]*string{"name": &r.Name, "upstream": &r.Upstream, "credential": &r.Credential,
		"scope": &r.Scope, "header": &r.Header, "prefix": &r.Prefix, "for": &r.For} {
		v, present := m[key]
		if !present {
			continue
		}
		s, ok := v.(string)
		if !ok {
			return Route{}, fmt.Errorf("%s is not a string", key)
		}
		*dst = s
	}
	if app, present := m["githubApp"]; present {
		for _, key := range []string{"credential", "header", "prefix"} {
			if _, mixed := m[key]; mixed {
				return Route{}, fmt.Errorf("githubApp cannot be combined with %s", key)
			}
		}
		m, ok := app.(map[string]any)
		if !ok {
			return Route{}, fmt.Errorf("githubApp must be a mapping")
		}
		if err := onlyKeys(m, "appIdEntry", "privateKeyEntry", "installation", "identityRepository"); err != nil {
			return Route{}, fmt.Errorf("githubApp: %w", err)
		}
		r.GitHubApp = &GitHubApp{}
		for key, dst := range map[string]*string{"appIdEntry": &r.GitHubApp.AppIDEntry, "privateKeyEntry": &r.GitHubApp.PrivateKeyEntry,
			"installation": &r.GitHubApp.Installation, "identityRepository": &r.GitHubApp.IdentityRepository} {
			if val, present := m[key]; present {
				s, ok := val.(string)
				if !ok {
					return Route{}, fmt.Errorf("githubApp.%s is not a string", key)
				}
				*dst = s
			}
		}
	}
	rules, ok := m["allow"].([]any)
	if !ok || len(rules) == 0 || len(rules) > maxRules {
		return Route{}, fmt.Errorf("allow must list 1 to %d rules", maxRules)
	}
	for j, ri := range rules {
		rm, ok := ri.(map[string]any)
		if !ok {
			return Route{}, fmt.Errorf("allow[%d] is not a mapping", j)
		}
		if err := onlyKeys(rm, "methods", "path"); err != nil {
			return Route{}, fmt.Errorf("allow[%d]: %v", j, err)
		}
		var rule Rule
		rule.Path, _ = rm["path"].(string)
		verbs, ok := rm["methods"].([]any)
		if !ok || len(verbs) == 0 || len(verbs) > maxRuleVerbs {
			return Route{}, fmt.Errorf("allow[%d].methods must list 1 to %d methods", j, maxRuleVerbs)
		}
		for _, v := range verbs {
			s, _ := v.(string)
			if !slices.Contains(Methods, s) {
				return Route{}, fmt.Errorf("allow[%d].methods: %q is not an HTTP method lucy forwards", j, v)
			}
			rule.Methods = append(rule.Methods, s)
		}
		r.Allow = append(r.Allow, rule)
	}
	return r, nil
}

func onlyKeys(m map[string]any, allowed ...string) error {
	for k := range m {
		if !slices.Contains(allowed, k) {
			return fmt.Errorf("unknown key %q", k)
		}
	}
	return nil
}

// Bindings reads every org's gateway routes from admitted resources. An org with two gateway
// bindings, or a binding that does not read, is reported and left out whole: its gateway has no
// routes, so it forwards nothing (fail closed).
func Bindings(rs []spec.Resource) (map[string]Binding, []error) {
	out := map[string]Binding{}
	seen := map[string]bool{}
	var errs []error
	for _, r := range rs {
		org, binding, ok, err := BindingFrom(r)
		if !ok {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			delete(out, r.Metadata.Namespace)
			seen[r.Metadata.Namespace] = true
			continue
		}
		if seen[org] {
			errs = append(errs, fmt.Errorf("gateway: org %s has more than one gateway binding; none is used", org))
			delete(out, org)
			continue
		}
		seen[org] = true
		out[org] = binding
	}
	return out, errs
}
