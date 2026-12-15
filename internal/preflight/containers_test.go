package preflight_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/preflight"
	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth"
	"github.com/ar4mirez/lucy/internal/sandbox/berth/berthtest"
)

// The oracle is LUCY-CRED-005 and m1's exit test 2: no token inside any container. A credential
// flag, a credential-like name, a secret value kind or a daemon socket fails; anything not seen is
// unknown, never a pass; a finding names the variable or mount and its kind only; the check only
// reads.

// containerCheck runs lucy preflight's checks with one org "acme" on a fake berth and returns the
// containers area.
func containerCheck(t *testing.T, f *berthtest.Server, edit func(*preflight.Env, *preflight.Container)) []preflight.Result {
	t.Helper()
	client, err := berth.New(berth.Options{Socket: f.Socket})
	if err != nil {
		t.Fatal(err)
	}
	env := fakeEnv(t, "linux", nil, nil)
	env.Dirs = preflight.Dirs{Data: "/home/o/.local/share/lucy", State: "/home/o/.local/state/lucy", Config: "/home/o/.config/lucy",
		Runtime: "/run/user/1000/lucy", Socket: "/run/user/1000/lucy/lucy.sock", DB: "/home/o/.local/state/lucy/lucy.db",
		Vault: "/home/o/.local/share/lucy/vault", Backups: "/home/o/.local/share/lucy/backups", Remotes: "/home/o/.config/lucy/remotes"}
	c := preflight.Container{Org: "acme", Inspector: client, Secrets: []string{"deploy-thing"}}
	if edit != nil {
		edit(&env, &c)
	}
	env.Containers = func() (preflight.Containers, error) {
		return preflight.Containers{Dir: "/cfg", Orgs: []preflight.Container{c}}, nil
	}
	var out []preflight.Result
	for _, r := range preflight.Check(context.Background(), env) {
		if r.Area == "containers" {
			out = append(out, r)
		}
	}
	if changes := f.Changes(); len(changes) != 0 {
		t.Errorf("the check changed something: %+v", changes)
	}
	return out
}

func running(t *testing.T, i berthtest.Inspection) *berthtest.Server {
	t.Helper()
	f := berthtest.Start(t, "acme")
	f.SetRunning("acme", true)
	f.SetInspection("acme", i)
	return f
}

func clean() berthtest.Inspection {
	return berthtest.Inspection{
		Environment: []berthtest.Var{
			{Name: "PATH", Source: "image", Kind: "none"},
			{Name: "ORG", Source: "compose", Kind: "none"},
			{Name: "CLAUDE_CODE_MAX_OUTPUT_TOKENS", Source: "org", Kind: "none"},
			{Name: "CCENV_ENV_KEYS", Source: "org", Kind: "none"},
		},
		Mounts: []berthtest.Mounted{{Kind: "bind", Target: "/workspace"}, {Kind: "tmpfs", Target: "/tmp"}},
	}
}

func TestContainerClean(t *testing.T) {
	f := running(t, clean())
	f.AddMount("acme", "lucy", "/srv/lucy-runs/acme/anchor.sock", "/run/berth-mounts/lucy/anchor.sock", true)
	i := clean()
	i.Mounts = append(i.Mounts, berthtest.Mounted{Kind: "socket", Target: "/run/berth-mounts/lucy"})
	f.SetInspection("acme", i)
	rs := containerCheck(t, f, nil)
	if len(rs) != 1 || rs[0].ID != "acme" || rs[0].Status != preflight.Pass {
		t.Fatalf("a clean container: %+v", rs)
	}
}

func TestContainerFindings(t *testing.T) {
	v := func(name, kind string) func(*berthtest.Inspection) {
		return func(i *berthtest.Inspection) {
			i.Environment = append(i.Environment, berthtest.Var{Name: name, Source: "org", Kind: kind})
		}
	}
	m := func(target string, flags ...string) func(*berthtest.Inspection) {
		return func(i *berthtest.Inspection) {
			i.Mounts = append(i.Mounts, berthtest.Mounted{Kind: "bind", Target: target, Flags: flags})
		}
	}
	cases := []struct {
		name string
		edit func(*berthtest.Inspection)
		want []string
	}{
		{"github token", v("WHATEVER", "github-token"), []string{"variable WHATEVER (github-token; org)"}},
		{"app key", v("GH_APP_PEM", "github-app-key"), []string{"GH_APP_PEM (github-app-key"}},
		{"model key", v("ANTHROPIC_API_KEY", "anthropic-key"), []string{"ANTHROPIC_API_KEY (anthropic-key, credential-like name"}},
		{"a kind added later", v("X", "some-new-kind"), []string{"X (some-new-kind"}},
		{"name alone", v("GH_TOKEN", "none"), []string{"GH_TOKEN (credential-like name"}},
		{"run-together name", v("PGPASSWORD", "none"), []string{"PGPASSWORD (credential-like name"}},
		{"gateway secret", v("DEPLOY_THING", "none"), []string{"DEPLOY_THING (named in the gateway binding"}},
		{"process variable", func(i *berthtest.Inspection) {
			i.Environment = append(i.Environment, berthtest.Var{Name: "W", Source: "processes", Process: "worker", Kind: "other"})
		}, []string{"W (other; process worker)"}},
		{"claude login", m("/home/node/.claude", "credentials"), []string{"mount /home/node/.claude (credentials)"}},
		{"secrets", m("/opt/claude-secrets/ssh", "credentials"), []string{"mount /opt/claude-secrets/ssh (credentials)"}},
		{"engine socket", m("/var/run/docker.sock", "daemon-socket"), []string{"/var/run/docker.sock (daemon-socket)"}},
		{"host root", m("/host", "host-root"), []string{"/host (host-root)"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			i := clean()
			c.edit(&i)
			rs := containerCheck(t, running(t, i), nil)
			if len(rs) != 1 || rs[0].Status != preflight.Fail || rs[0].Fix == "" {
				t.Fatalf("want one fail with a fix: %+v", rs)
			}
			// berth's own token variables have their own way out; nothing else is told it.
			if got, want := strings.Contains(rs[0].Fix, "berth env migrate "), c.name == "model key" || c.name == "name alone"; got != want {
				t.Errorf("fix %q: names berth env migrate = %v, want %v", rs[0].Fix, got, want)
			}
			for _, w := range c.want {
				if !strings.Contains(rs[0].Detail, w) {
					t.Errorf("detail %q does not say %q", rs[0].Detail, w)
				}
			}
		})
	}
}

// berth's BERTH_CREDENTIALS is its mode word, not a credential: alone it passes; it exempts nothing
// else, and only its exact name.
func TestContainerBerthModeVariable(t *testing.T) {
	add := func(vs ...berthtest.Var) berthtest.Inspection {
		i := clean()
		i.Environment = append(i.Environment, vs...)
		return i
	}
	mode := berthtest.Var{Name: "BERTH_CREDENTIALS", Source: "compose", Kind: "none"}
	t.Run("alone passes", func(t *testing.T) {
		rs := containerCheck(t, running(t, add(mode)), nil)
		if len(rs) != 1 || rs[0].Status != preflight.Pass {
			t.Fatalf("BERTH_CREDENTIALS alone: %+v", rs)
		}
	})
	for _, c := range []struct {
		name string
		in   berthtest.Inspection
		want string
	}{
		{"with a real credential name", add(mode, berthtest.Var{Name: "GH_TOKEN", Source: "org", Kind: "none"}), "GH_TOKEN (credential-like name"},
		{"with a secret kind", add(berthtest.Var{Name: "BERTH_CREDENTIALS", Source: "compose", Kind: "github-token"}), "BERTH_CREDENTIALS (github-token; compose)"},
		{"another name", add(berthtest.Var{Name: "OTHER_CREDENTIALS", Source: "compose", Kind: "none"}), "OTHER_CREDENTIALS (credential-like name"},
		{"another case", add(berthtest.Var{Name: "berth_credentials", Source: "compose", Kind: "none"}), "berth_credentials (credential-like name"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rs := containerCheck(t, running(t, c.in), nil)
			if len(rs) != 1 || rs[0].Status != preflight.Fail || !strings.Contains(rs[0].Detail, c.want) {
				t.Fatalf("want a fail saying %q: %+v", c.want, rs)
			}
		})
	}
	t.Run("not named as the mode", func(t *testing.T) {
		rs := containerCheck(t, running(t, add(mode)), nil)
		if strings.Contains(rs[0].Detail, "BERTH_CREDENTIALS") {
			t.Errorf("detail names it: %q", rs[0].Detail)
		}
	})
}

// A socket mount of lucy's own crosses with its whole directory.
func TestContainerLucySockets(t *testing.T) {
	for _, c := range []struct{ source, want string }{
		{"/run/user/1000/lucy/lucy.sock", "lucy's daemon socket"},
		{"/run/user/1000/lucy/other.sock", "lucy's daemon socket"},
		{"/home/o/.local/share/lucy/vault/x.sock", "lucy's vault"},
		{"/home/o/.local/share/lucy/vault/orgs/acme/x.sock", "lucy's vault"},
		{"/home/o/.local/share/lucy/x.sock", "lucy's vault"},
		{"/home/o/.local/state/lucy/x.sock", "lucy's database"},
		{"/home/o/.config/lucy/remotes/x.sock", "lucy's remote credentials"},
		{"/run/user/1000/lucy/runs/acme/x.sock", ""},
	} {
		f := running(t, clean())
		f.AddMount("acme", "m", c.source, "/run/berth-mounts/m/x.sock", false)
		rs := containerCheck(t, f, nil)
		if c.want == "" {
			if rs[0].Status != preflight.Pass {
				t.Errorf("%s: %+v, want pass", c.source, rs[0])
			}
			continue
		}
		if rs[0].Status != preflight.Fail || !strings.Contains(rs[0].Detail, "mount m ("+c.want+")") {
			t.Errorf("%s: %+v, want a fail naming %s", c.source, rs[0], c.want)
		}
	}
}

func TestContainerUnknownIsNeverPass(t *testing.T) {
	cases := map[string]func(*berthtest.Inspection){
		"an unknown source": func(i *berthtest.Inspection) { i.Unknown = map[string]string{"processes": "a spec couldn't be read"} },
		"an unknown kind": func(i *berthtest.Inspection) {
			i.Environment = append(i.Environment, berthtest.Var{Name: "X", Source: "org", Kind: "unknown"})
		},
		"an unknown mount": func(i *berthtest.Inspection) {
			i.Mounts = append(i.Mounts, berthtest.Mounted{Kind: "bind", Target: "/x", Flags: []string{"unknown"}})
		},
		"a flag added later": func(i *berthtest.Inspection) {
			i.Mounts = append(i.Mounts, berthtest.Mounted{Kind: "bind", Target: "/x", Flags: []string{"new-flag"}})
		},
		"an unaccounted socket": func(i *berthtest.Inspection) {
			i.Mounts = append(i.Mounts, berthtest.Mounted{Kind: "socket", Target: "/elsewhere"})
		},
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			i := clean()
			edit(&i)
			rs := containerCheck(t, running(t, i), nil)
			if len(rs) != 1 || rs[0].Status != preflight.Unknown {
				t.Fatalf("want unknown: %+v", rs)
			}
		})
	}
}

func TestContainerNotChecked(t *testing.T) {
	stopped := berthtest.Start(t, "acme")
	rs := containerCheck(t, stopped, nil)
	if rs[0].Status != preflight.Unknown || !strings.Contains(rs[0].Detail, "not checked") || preflight.Failed(rs) {
		t.Errorf("a stopped container: %+v", rs)
	}
	// An org berth does not know, or a berth without the endpoint.
	rs = containerCheck(t, berthtest.Start(t, "other"), nil)
	if rs[0].Status != preflight.Unknown || !strings.Contains(rs[0].Detail, "not checked") {
		t.Errorf("no inspect answer: %+v", rs)
	}
	rs = containerCheck(t, stopped, func(_ *preflight.Env, c *preflight.Container) { c.Inspector, c.Problem = nil, "no provider" })
	if rs[0].Status != preflight.Unknown {
		t.Errorf("no provider: %+v", rs)
	}
	rs = containerCheck(t, running(t, clean()), func(_ *preflight.Env, c *preflight.Container) { c.SecretsUnread = true })
	if rs[0].Status != preflight.Unknown {
		t.Errorf("a refused gateway binding: %+v", rs)
	}
	rs = containerCheck(t, running(t, clean()), func(_ *preflight.Env, c *preflight.Container) { c.Inspector = noMounts{c.Inspector} })
	if rs[0].Status != preflight.Unknown {
		t.Errorf("unreadable socket mounts: %+v", rs)
	}
}

type noMounts struct{ sandbox.Inspector }

func (noMounts) Mounts(context.Context, string) ([]sandbox.Mount, bool, error) {
	return nil, false, errors.New(http.StatusText(http.StatusInternalServerError))
}

// With nothing bound, or a refused resource, nothing is shown clean.
func TestContainerBindings(t *testing.T) {
	check := func(cs preflight.Containers, err error) []string {
		env := fakeEnv(t, "linux", nil, nil)
		env.Containers = func() (preflight.Containers, error) { return cs, err }
		var out []string
		for _, r := range preflight.Check(context.Background(), env) {
			if r.Area == "containers" {
				out = append(out, r.ID+" "+string(r.Status))
			}
		}
		return out
	}
	if got := check(preflight.Containers{Dir: "/cfg"}, nil); !slices.Equal(got, []string{"bindings unknown"}) {
		t.Errorf("no binding: %v", got)
	}
	if got := check(preflight.Containers{Dir: "/cfg", Refused: 1}, nil); !slices.Equal(got, []string{"resources unknown", "bindings unknown"}) {
		t.Errorf("a refused resource: %v", got)
	}
	if got := check(preflight.Containers{}, errors.New("unreadable")); !slices.Equal(got, []string{"bindings unknown"}) {
		t.Errorf("unreadable resources: %v", got)
	}
}

// A name or target that is itself a secret is not printed.
func TestContainerRedactsSecretLookingNames(t *testing.T) {
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	i := clean()
	i.Environment = append(i.Environment, berthtest.Var{Name: secret, Source: "org", Kind: "github-token"})
	i.Mounts = append(i.Mounts, berthtest.Mounted{Kind: "bind", Target: "/x/" + secret, Flags: []string{"credentials"}})
	rs := containerCheck(t, running(t, i), nil)
	if rs[0].Status != preflight.Fail || strings.Contains(rs[0].Detail, secret) || !strings.Contains(rs[0].Detail, "/x/<redacted>") {
		t.Fatalf("%+v", rs)
	}
}
