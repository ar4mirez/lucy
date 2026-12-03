package gateway_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/spec"
)

const binding = `apiVersion: ai-sdlc.io/v1alpha1
kind: AdapterBinding
metadata: { name: gateway, namespace: acme }
spec:
  interface: SecretStore
  type: lucy-gateway
  version: 1.0.0
  config:
    routes:
      - name: github
        upstream: https://api.github.com
        credential: github
        scope: repo:acme/web
        prefix: "Bearer "
        allow:
          - { methods: [GET, POST], path: /repos/acme/web }
`

func admit(t *testing.T, doc string) spec.Resource {
	t.Helper()
	res := spec.LoadFile("gateway.yaml", []byte(doc))
	if len(res) != 1 || !res[0].Valid() {
		t.Fatalf("not admitted: %+v", res)
	}
	return *res[0].Resource
}

func TestBindingFrom(t *testing.T) {
	org, cfg, ok, err := gateway.BindingFrom(admit(t, binding))
	if err != nil || !ok || org != "acme" || len(cfg.Routes) != 1 {
		t.Fatalf("%q %+v %v %v", org, cfg.Routes, ok, err)
	}
	r := cfg.Routes[0]
	if r.Name != "github" || r.Upstream != "https://api.github.com" || r.Credential != "github" || r.Scope != "repo:acme/web" ||
		r.Prefix != "Bearer " || len(r.Allow) != 1 || strings.Join(r.Allow[0].Methods, ",") != "GET,POST" || r.Allow[0].Path != "/repos/acme/web" {
		t.Fatalf("route %+v", r)
	}
	// Another interface or type is not the gateway's.
	if _, _, ok, err := gateway.BindingFrom(admit(t, strings.Replace(binding, "SecretStore", "Sandbox", 1))); ok || err != nil {
		t.Errorf("a Sandbox binding was read: %v %v", ok, err)
	}
	daemonRoute := strings.Replace(binding, "credential: github", "credential: github\n        for: daemon", 1)
	_, cfg, _, err = gateway.BindingFrom(admit(t, daemonRoute))
	if err != nil || len(cfg.Routes) != 1 || cfg.Routes[0].For != gateway.DaemonOnly {
		t.Fatalf("daemon route: %+v, %v", cfg.Routes, err)
	}
	bad := map[string][2]string{
		"another major version": {"version: 1.0.0", "version: 2.0.0"},
		"a misspelt key":        {"credential: github", "credentail: github"},
		"an unknown config key": {"    routes:", "    token: x\n    routes:"},
		"an http upstream":      {"https://api.github.com", "http://api.github.com"},
		"an unknown method":     {"[GET, POST]", "[GET, TRACE]"},
		"no rules":              {"        allow:\n          - { methods: [GET, POST], path: /repos/acme/web }\n", "        allow: []\n"},
		"a relative path":       {"path: /repos/acme/web", "path: repos"},
		"a number for a string": {"scope: repo:acme/web", "scope: 7"},
		"an unknown principal":  {"scope: repo:acme/web", "for: runner"},
		"a git push path":       {"path: /repos/acme/web", "path: /acme/web.git/git-receive-pack"},
	}
	for name, c := range bad {
		doc := strings.Replace(binding, c[0], c[1], 1)
		if doc == binding {
			t.Fatalf("%s: the case changed nothing", name)
		}
		if _, _, ok, err := gateway.BindingFrom(admit(t, doc)); !ok || err == nil {
			t.Errorf("%s: read (%v, %v)", name, ok, err)
		}
	}
}

func TestABindingThatAllowsAPushIsRefused(t *testing.T) {
	doc := strings.Replace(binding, "path: /repos/acme/web", "path: /acme/web.git/git-receive-pack", 1)
	if _, _, ok, err := gateway.BindingFrom(admit(t, doc)); !ok || !errors.Is(err, gateway.ErrPush) {
		t.Fatalf("read (%v, %v), want ErrPush", ok, err)
	}
}

func TestPushBinding(t *testing.T) {
	doc := strings.NewReplacer("api.github.com", "github.com", "credential: github", "credential: github\n        for: push",
		"[GET, POST]", "[POST]", "/repos/acme/web", "/acme/web.git/git-receive-pack").Replace(binding)
	_, cfg, _, err := gateway.BindingFrom(admit(t, doc))
	if err != nil || len(cfg.Routes) != 1 || cfg.Routes[0].For != gateway.PushOnly {
		t.Fatalf("push binding = %+v, %v", cfg, err)
	}
	for _, alter := range [][2]string{{"github.com", "api.github.com"}, {"[POST]", "[GET, POST]"},
		{"/acme/web.git/git-receive-pack", "/acme/web.git"}} {
		if _, _, _, err := gateway.BindingFrom(admit(t, strings.Replace(doc, alter[0], alter[1], 1))); err == nil {
			t.Fatalf("push binding accepted %q", alter[1])
		}
	}
}

func TestBindingsFailClosed(t *testing.T) {
	good := admit(t, binding)
	other := admit(t, strings.Replace(binding, "namespace: acme", "namespace: beta", 1))
	broken := admit(t, strings.Replace(strings.Replace(binding, "namespace: acme", "namespace: gamma", 1), "https://", "http://", 1))
	second := admit(t, strings.Replace(binding, "name: gateway,", "name: gateway2,", 1))
	byOrg, errs := gateway.Bindings([]spec.Resource{good, other, broken})
	if len(byOrg) != 2 || byOrg["acme"].Routes == nil || byOrg["beta"].Routes == nil || len(errs) != 1 {
		t.Fatalf("%v %v", byOrg, errs)
	}
	byOrg, errs = gateway.Bindings([]spec.Resource{good, second, other})
	if _, ok := byOrg["acme"]; ok || byOrg["beta"].Routes == nil || len(errs) != 1 {
		t.Fatalf("two bindings for one org: %v %v", byOrg, errs)
	}
}

func TestForgeBinding(t *testing.T) {
	forge := strings.Replace(binding, "    routes:", "    forge: github\n    identity: example[bot]\n    routes:", 1)
	forge = strings.Replace(forge, "credential: github", "credential: github\n        for: daemon", 1)
	forge += "          - { methods: [POST], path: /graphql }\n"
	_, cfg, _, err := gateway.BindingFrom(admit(t, forge))
	if err != nil || cfg.Forge != "github" || cfg.Identity != "example[bot]" {
		t.Fatalf("forge binding = %+v, %v", cfg, err)
	}
	for name, doc := range map[string]string{
		"personal login": strings.Replace(forge, "example[bot]", "example", 1),
		"missing route":  strings.Replace(forge, "forge: github", "forge: missing", 1),
		"pilot route":    strings.Replace(forge, "        for: daemon\n", "", 1),
		"other host":     strings.Replace(forge, "api.github.com", "github.example", 1),
		"missing query":  strings.Replace(forge, "path: /graphql", "path: /user", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, _, err := gateway.BindingFrom(admit(t, doc)); err == nil {
				t.Fatal("invalid forge binding was accepted")
			}
		})
	}
}

func TestGitHubAppBinding(t *testing.T) {
	const app = "githubApp: {appIdEntry: app-id, privateKeyEntry: app-key, installation: repository, identityRepository: fixture/project}"
	forge := strings.NewReplacer("    routes:", "    forge: github\n    identity: example[bot]\n    routes:",
		"credential: github", app+"\n        for: daemon", "        prefix: \"Bearer \"\n", "",
		"/repos/acme/web", "/repos/fixture/project").Replace(binding)
	forge += "          - { methods: [POST], path: /graphql }\n"
	_, cfg, _, err := gateway.BindingFrom(admit(t, forge))
	if err != nil {
		t.Fatal(err)
	}
	want := gateway.GitHubApp{AppIDEntry: "app-id", PrivateKeyEntry: "app-key", Installation: "repository", IdentityRepository: "fixture/project"}
	if len(cfg.Routes) != 1 || cfg.Routes[0].GitHubApp == nil || *cfg.Routes[0].GitHubApp != want {
		t.Fatal("the forge route did not retain its App configuration")
	}
	for name, change := range map[string][2]string{
		"mixed":                  {app, app + "\n        credential: github"},
		"explicit static prefix": {app, app + "\n        prefix: \"\""},
		"one vault entry":        {"privateKeyEntry: app-key", "privateKeyEntry: app-id"},
		"missing key entry":      {"privateKeyEntry: app-key, ", ""},
		"lookup not specified":   {"installation: repository, ", ""},
		"identity outside route": {"identityRepository: fixture/project", "identityRepository: fixture/other"},
		"non-repository rule":    {"path: /repos/fixture/project", "path: /repos/fixture"},
	} {
		t.Run(name, func(t *testing.T) {
			doc := strings.Replace(forge, change[0], change[1], 1)
			if _, _, _, err := gateway.BindingFrom(admit(t, doc)); err == nil {
				t.Fatal("invalid GitHub App binding was accepted")
			}
		})
	}
}
