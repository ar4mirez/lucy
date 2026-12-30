package preflight_test

import (
	"context"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/preflight"
	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth"
	"github.com/ar4mirez/lucy/internal/sandbox/berth/berthtest"
)

// The checkouts area: one result per container Runway, saying whether the org's container will
// leave that Runway's checkouts be under berth's REPO_POLICY. It only reads.

func checkoutsCheck(t *testing.T, f *berthtest.Server) preflight.Result {
	t.Helper()
	client, err := berth.New(berth.Options{Socket: f.Socket})
	if err != nil {
		t.Fatal(err)
	}
	env := fakeEnv(t, "linux", nil, nil)
	env.Containers = func() (preflight.Containers, error) {
		return preflight.Containers{Dir: "/cfg", Orgs: []preflight.Container{{Org: "acme", Inspector: client, Checkouts: client,
			Runways: []preflight.ContainerRunway{{Name: "web", Repository: "Acme/Web"}}}}}, nil
	}
	before := len(f.Changes())
	var out []preflight.Result
	for _, r := range preflight.Check(context.Background(), env) {
		if r.Area == "checkouts" {
			out = append(out, r)
		}
	}
	if len(f.Changes()) != before {
		t.Errorf("the check changed something: %+v", f.Changes()[before:])
	}
	if len(out) != 1 || out[0].ID != "acme/web" {
		t.Fatalf("results %+v, want one for acme/web", out)
	}
	return out[0]
}

func TestContainerCheckouts(t *testing.T) {
	prefix := sandbox.CheckoutPrefix("acme", "web")
	start := func(t *testing.T, mounted bool) (*berthtest.Server, *berth.Client) {
		f := berthtest.Start(t, "acme")
		if mounted {
			f.AddMount("acme", "lucy", "/srv/runs/anchor.sock", "/run/berth-mounts/lucy/anchor.sock", true)
		}
		client, err := berth.New(berth.Options{Socket: f.Socket})
		if err != nil {
			t.Fatal(err)
		}
		return f, client
	}
	register := func(t *testing.T, f *berthtest.Server, c *berth.Client, repo, socketDir string) {
		t.Helper()
		f.RegisterRepo("acme", repo)
		if err := c.SetCheckout(context.Background(), "acme", sandbox.Checkout{Prefix: prefix, Repo: repo,
			Relay: "/usr/local/bin/lucy", SocketDir: socketDir}); err != nil {
			t.Fatal(err)
		}
	}
	want := func(t *testing.T, r preflight.Result, st preflight.Status, detail, fix string) {
		t.Helper()
		if r.Status != st || !strings.Contains(r.Detail, detail) || !strings.Contains(r.Fix, fix) {
			t.Fatalf("%+v, want %s with detail %q and fix %q", r, st, detail, fix)
		}
	}

	t.Run("an older berth", func(t *testing.T) {
		f, _ := start(t, true)
		f.SetVersion("0.16.0")
		want(t, checkoutsCheck(t, f), preflight.Fail, "need 0.17.0 or newer", "lucy sandbox restart acme")
	})
	t.Run("an unregistered repository", func(t *testing.T) {
		f, _ := start(t, true)
		want(t, checkoutsCheck(t, f), preflight.Fail, "not a registered repo", "berth repo add acme github.com/Acme/Web --no-clone")
	})
	t.Run("no entry yet", func(t *testing.T) {
		f, _ := start(t, true)
		f.RegisterRepo("acme", "github.com/acme/web")
		want(t, checkoutsCheck(t, f), preflight.Warn, "no managed checkout", "lucy runner")
	})
	t.Run("a valid entry on the minimum checkout version", func(t *testing.T) {
		f, c := start(t, true)
		f.SetVersion("0.17.0")
		register(t, f, c, "github.com/acme/web", "/run/berth-mounts/lucy")
		want(t, checkoutsCheck(t, f), preflight.Pass, "is a managed checkout of github.com/Acme/Web", "")
	})
	t.Run("another repository's entry", func(t *testing.T) {
		f, c := start(t, true)
		f.RegisterRepo("acme", "github.com/acme/web")
		register(t, f, c, "github.com/acme/other", "/run/berth-mounts/lucy")
		want(t, checkoutsCheck(t, f), preflight.Fail, "not the Runway's", "repo checkouts acme rm "+prefix)
	})
	t.Run("a socket directory in no mount", func(t *testing.T) {
		g, gc := start(t, false)
		g.AddMount("acme", "other", "/srv/o.sock", "/run/berth-mounts/other/o.sock", true)
		register(t, g, gc, "github.com/acme/web", "/run/berth-mounts/other")
		want(t, checkoutsCheck(t, g), preflight.Pass, "managed checkout", "")
		g.ClearMounts("acme")
		want(t, checkoutsCheck(t, g), preflight.Fail, "none of the org's socket mounts", "--mount-dir")
	})
}
