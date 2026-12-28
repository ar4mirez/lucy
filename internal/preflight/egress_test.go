package preflight_test

import (
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/preflight"
	"github.com/ar4mirez/lucy/internal/sandbox/berth"
	"github.com/ar4mirez/lucy/internal/sandbox/berth/berthtest"
)

func TestPreflightShowsEgressHoldEvenWhenContainerIsDown(t *testing.T) {
	f := berthtest.Start(t, "acme")
	c, err := berth.New(berth.Options{Socket: f.Socket})
	if err != nil {
		t.Fatal(err)
	}
	env := fakeEnv(t, "linux", nil, nil)
	env.Containers = func() (preflight.Containers, error) {
		return preflight.Containers{Orgs: []preflight.Container{{Org: "acme", Egress: c}}}, nil
	}
	want := func(status preflight.Status, detail string) {
		t.Helper()
		result := byID(preflight.Check(t.Context(), env))["egress/acme"]
		if result.Status != status || !strings.Contains(result.Detail, detail) {
			t.Fatalf("preflight egress = %+v, want %s %q", result, status, detail)
		}
	}
	want(preflight.Warn, "does not serve")
	f.SetRunning("acme", true)
	f.SetEgress("acme", false)
	want(preflight.Warn, "running image does not support")
	f.SetEgress("acme", true, "proxy.golang.org")
	want(preflight.Pass, "allowlist")
	if err := c.NarrowEgress(t.Context(), "acme", "lucy-0123456789abcdefghijklmnopqrstuvwxyzABCDEFG", []string{"proxy.golang.org"}); err != nil {
		t.Fatal(err)
	}
	want(preflight.Warn, "held by lucy-0123456789abcdefghijklmnopqrstuvwxyzABCDEFG to proxy.golang.org")
	f.SetRunning("acme", false)
	want(preflight.Warn, "held by lucy-0123456789abcdefghijklmnopqrstuvwxyzABCDEFG to proxy.golang.org (enforcement unconfirmed, container state: down)")
	if changes := f.Changes(); len(changes) != 1 {
		t.Fatalf("preflight changed berth: %+v", changes)
	}
}
