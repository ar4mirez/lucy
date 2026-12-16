package runner

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth"
	"github.com/ar4mirez/lucy/internal/sandbox/berth/berthtest"
)

// Before a run makes a directory in its org's container, the runner registers its Runway there as
// a managed checkout, with berth's fields: the prefix of the run's directories, the Runway's
// repository, the container's lucy as the relay and lucy's mount as the socket directory. It
// writes only when the entry is missing or differs, and registers no repository.
func TestARunsRunwayIsRegisteredAsAManagedCheckout(t *testing.T) {
	f := berthtest.Start(t, "acme")
	f.AddMount("acme", "lucy", "/srv/runs/anchor.sock", "/run/berth-mounts/lucy/anchor.sock", true)
	client, err := berth.New(berth.Options{Socket: f.Socket})
	if err != nil {
		t.Fatal(err)
	}
	c := &ContainerPlacement{Provider: client, MountDir: "/run/berth-mounts/lucy/",
		Repository: func(org, project string) (string, error) {
			if project == "fixture" {
				return "", nil
			}
			return "acme/web", nil
		}}
	ctx := context.Background()
	l := procLease("g")
	l.Relay = "/usr/local/bin/lucy"

	// The repository is not registered: the run is refused with berth's own command.
	err = c.register(ctx, l)
	if err == nil || !strings.Contains(err.Error(), "berth repo add acme github.com/acme/web --no-clone") {
		t.Fatalf("an unregistered repository: %v", err)
	}
	f.RegisterRepo("acme", "github.com/acme/web")
	prefix := sandbox.CheckoutPrefix(l.Org, l.Project)
	want := []berthtest.Checkout{{Prefix: prefix, Repo: "github.com/acme/web", Relay: "/usr/local/bin/lucy", SocketDir: "/run/berth-mounts/lucy", Active: true}}
	for range 2 { // the second finds it registered and writes nothing
		if err := c.register(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	if have := f.Checkouts("acme"); !slices.Equal(have, want) {
		t.Fatalf("registered %+v, want %+v", have, want)
	}
	writes := func() (n int) {
		for _, ch := range f.Changes() {
			if ch.Path == "/v1/orgs/acme/checkouts/"+prefix {
				n++
			}
		}
		return n
	}
	if n := writes(); n != 2 { // the refused one and the one that registered it
		t.Fatalf("%d writes, want 2", n)
	}
	// Every directory the run makes there starts with the registered prefix.
	for _, dir := range []string{PilotCheckoutName(l.Org, l.Project, l.Run, 1), CheckDirName(l.Org, l.Project, l.Run, 1)} {
		if !strings.HasPrefix(dir, prefix) || len(dir) == len(prefix) {
			t.Errorf("%q does not start with the prefix %q", dir, prefix)
		}
	}

	// An upgrade moves the container's lucy: the entry is replaced.
	l.Relay = "/opt/lucy-2/lucy"
	if err := c.register(ctx, l); err != nil {
		t.Fatal(err)
	}
	if have := f.Checkouts("acme"); len(have) != 1 || have[0].Relay != l.Relay {
		t.Fatalf("after an upgrade: %+v", have)
	}

	// A lucy that does not say where it is cannot be named as the relay.
	l.Relay = ""
	if err := c.register(ctx, l); err == nil || !strings.Contains(err.Error(), "did not say where it is") {
		t.Fatalf("no relay: %v", err)
	}
	// A Runway with no repository has nothing to register.
	l.Project = "fixture"
	before := len(f.Changes())
	if err := c.register(ctx, l); err != nil || len(f.Changes()) != before {
		t.Fatalf("a Runway with no repository: %v, %d changes", err, len(f.Changes())-before)
	}
}

// The placement probe says where the container's lucy is, which the runner registers as the relay.
func TestThePlacementProbeSaysWhereLucyIs(t *testing.T) {
	pf, _ := containerFixture(t, nil)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := pf.ex.Container
	c.Shim = []string{exe}
	c.Placer = &fakePlacer{c: c, goal: "g", worktree: "slot-1"}
	l := procLease("")
	l.Deferred = true
	got, err := pf.ex.Place(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	if got.Relay != exe {
		t.Fatalf("the relay is %q, want %q", got.Relay, exe)
	}
}
