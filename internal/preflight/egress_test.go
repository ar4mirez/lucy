package preflight_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ar4mirez/lucy/internal/preflight"
	"github.com/ar4mirez/lucy/internal/sandbox"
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
	want(preflight.Warn, "held by lucy-0123456789abcdefghijklmnopqrstuvwxyzABCDEFG to proxy.golang.org (each name includes every name under it) (enforcement unconfirmed, container state: down)")
	if changes := f.Changes(); len(changes) != 1 {
		t.Fatalf("preflight changed berth: %+v", changes)
	}
}

func egressResult(t *testing.T, r sandbox.EgressReader) preflight.Result {
	t.Helper()
	env := fakeEnv(t, "linux", nil, nil)
	env.Containers = func() (preflight.Containers, error) {
		return preflight.Containers{Orgs: []preflight.Container{{Org: "acme", Egress: r}}}, nil
	}
	return byID(preflight.Check(t.Context(), env))["egress/acme"]
}

// berth's firewall guide: fw off gives the container full access, on an older image too, and a held
// narrowing still holds while the firewall is off.
func TestPreflightWarnsWhenTheFirewallIsOff(t *testing.T) {
	f := berthtest.Start(t, "acme")
	c, err := berth.New(berth.Options{Socket: f.Socket})
	if err != nil {
		t.Fatal(err)
	}
	f.SetRunning("acme", true)
	for _, supported := range []bool{false, true} {
		f.SetEgress("acme", supported, "proxy.golang.org")
		f.SetFirewall("acme", false)
		if r := egressResult(t, c); r.Status != preflight.Warn || !strings.Contains(r.Detail, "unrestricted outbound network") || r.Fix != "berth fw on acme" {
			t.Fatalf("firewall off, held narrowings supported %v: %+v", supported, r)
		}
	}
	if err := c.NarrowEgress(t.Context(), "acme", "run-1", []string{"proxy.golang.org"}); err != nil {
		t.Fatal(err)
	}
	if r := egressResult(t, c); r.Status != preflight.Warn || !strings.Contains(r.Detail, "held by run-1") || strings.Contains(r.Detail, "unrestricted") {
		t.Fatalf("held while the firewall is off: %+v", r)
	}
}

type fixedEgress sandbox.EgressStatus

func (s fixedEgress) EgressStatus(context.Context, string) (sandbox.EgressStatus, error) {
	return sandbox.EgressStatus(s), nil
}

func TestPreflightTellsAnEnforcedHoldFromAnOpenFirewall(t *testing.T) {
	yes := true
	for _, applied := range []bool{true, false} {
		r := egressResult(t, fixedEgress{State: "off", Supported: &yes,
			Narrowing: &sandbox.EgressNarrowing{Holder: "run-1", Entries: []string{"proxy.golang.org"}, Applied: applied}})
		if r.Status != preflight.Warn || !strings.Contains(r.Detail, "held by run-1") || !strings.Contains(r.Fix, "berth fw on acme") ||
			strings.Contains(r.Detail, "still enforced") != applied || strings.Contains(r.Detail, "unrestricted") == applied {
			t.Errorf("applied %v: %+v", applied, r)
		}
	}
}

// A state lucy does not know is named in a warning, whatever berth says of the image, also with a hold.
func TestPreflightWarnsOfAnUnknownEgressState(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "b.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var rest atomic.Value
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"schema":"berth.egress/v1","org":"acme","state":"sideways",%s,"hosts":[],"live":null}`, rest.Load())
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	c, err := berth.New(berth.Options{Socket: sock})
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`"supported":true,"narrowing":null`, `"supported":false,"narrowing":null`, `"supported":null,"narrowing":null`,
		`"supported":true,"narrowing":{"holder":"run-1","entries":[],"applied":true}`} {
		rest.Store(body)
		if r := egressResult(t, c); r.Status != preflight.Warn || !strings.Contains(r.Detail, "sideways") {
			t.Errorf("%s: %+v", body, r)
		}
	}
}
