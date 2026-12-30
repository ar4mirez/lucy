package berth_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth"
	"github.com/ar4mirez/lucy/internal/sandbox/berth/berthtest"
)

func TestEgressBerthContract(t *testing.T) {
	const readPath = "/v1/orgs/{org}/egress"
	const writePath = readPath + "/{holder}"
	f := berthtest.Start(t, "acme")
	f.SetEgress("acme", true, "proxy.golang.org", "registry.npmjs.org")
	f.SetRunning("acme", true)
	c := client(t, f)
	ctx := t.Context()
	if err := c.NarrowEgress(ctx, "acme", "previous", []string{"proxy.golang.org"}); err != nil {
		t.Fatal(err)
	}
	// A runner can lose its local state. Berth still reports the old hold after a restart.
	f.SetRunning("acme", false)
	state, err := c.EgressStatus(ctx, "acme")
	if err != nil || state.State != "down" || state.Supported != nil || state.Narrowing == nil ||
		state.Narrowing.Holder != "previous" || state.Narrowing.Applied {
		t.Fatalf("down: %+v, %v", state, err)
	}
	f.SetRunning("acme", true)
	if err := c.NarrowEgress(ctx, "acme", "next", nil); err != nil {
		t.Fatal(err)
	}
	if err := c.LiftEgress(ctx, "acme", "previous"); err != nil {
		t.Fatal(err)
	}
	state, err = c.EgressStatus(ctx, "acme")
	if err != nil || state.Narrowing == nil || state.Narrowing.Holder != "next" || !state.Narrowing.Applied || len(state.Narrowing.Entries) != 0 {
		t.Fatalf("after the old holder tried to lift: %+v, %v", state, err)
	}
	if err := c.LiftEgress(ctx, "acme", "next"); err != nil {
		t.Fatal(err)
	}
	state, err = c.EgressStatus(ctx, "acme")
	if err != nil || state.State != "allowlist" || state.Narrowing != nil {
		t.Fatalf("after lift: %+v, %v", state, err)
	}
	for _, call := range f.Changes() {
		if call.Method == http.MethodPut {
			validate(t, schema(t, "/paths/"+esc(writePath)+"/put/requestBody/content/application~1json/schema"), call.Path, []byte(call.Body))
		} else if call.Method != http.MethodDelete || call.Body != "" {
			t.Fatalf("unexpected egress request: %+v", call)
		}
	}
	for _, tc := range []struct {
		method, path, body, specPath string
	}{
		{"PUT", "/v1/orgs/acme/egress/next", `{"hosts":[]}`, writePath},
		{"GET", "/v1/orgs/acme/egress", "", readPath},
		{"DELETE", "/v1/orgs/acme/egress/next", "", writePath},
	} {
		code, raw := get(t, f.Socket, tc.method, tc.path, tc.body)
		if code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", tc.method, tc.path, code, raw)
		}
		validate(t, schema(t, response(tc.specPath, strings.ToLower(tc.method), "200")), tc.path, raw)
	}
}

func TestEgressRefusals(t *testing.T) {
	const path = "/v1/orgs/{org}/egress/{holder}"
	for _, tc := range []struct {
		name, org, kind string
		status          int
		want            error
	}{
		{"legacy endpoint", "acme", "not-found", 404, sandbox.ErrUnsupported},
		{"unknown org", "missing", "not-found", 404, sandbox.ErrNotFound},
		{"old image", "acme", "unsupported", 501, sandbox.ErrUnsupported},
		{"outside allowlist", "acme", "usage", 400, nil},
		{"stopped org", "acme", "not-running", 409, sandbox.ErrState},
		{"busy org", "acme", "state", 409, sandbox.ErrState},
		{"apply failure", "acme", "command", 500, sandbox.ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := berthtest.Start(t, "acme")
			f.SetRunning("acme", tc.name != "stopped org")
			if tc.name == "legacy endpoint" {
				f.SetVersion("0.17.0")
			} else {
				f.SetEgress("acme", tc.name != "old image", "allowed.example.org")
			}
			host := "allowed.example.org"
			if tc.name == "outside allowlist" {
				host = "outside.example.org"
			}
			inject := func() {
				if tc.kind == "state" || tc.kind == "command" {
					f.FailNextEgress("acme", tc.kind)
				}
			}
			inject()
			c := client(t, f)
			err := c.NarrowEgress(t.Context(), tc.org, "holder", []string{host})
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) ||
				errors.Is(err, sandbox.ErrUnsupported) != (tc.want == sandbox.ErrUnsupported) {
				t.Fatalf("got %v, want error %v", err, tc.want)
			}
			if tc.name != "legacy endpoint" {
				var doc *berth.Error
				if !errors.As(err, &doc) || doc.Status != tc.status || doc.Kind != tc.kind {
					t.Fatalf("got %v, want HTTP %d %s", err, tc.status, tc.kind)
				}
			}
			inject()
			status, raw := get(t, f.Socket, "PUT", "/v1/orgs/"+tc.org+"/egress/holder", fmt.Sprintf(`{"hosts":[%q]}`, host))
			if status != tc.status {
				t.Fatalf("got HTTP %d, want %d: %s", status, tc.status, raw)
			}
			validate(t, schema(t, response(path, "put", fmt.Sprint(status))), "egress refusal", raw)
		})
	}
}

func TestEgressRequiresConfirmation(t *testing.T) {
	const good = `{"schema":"berth.egress/v1","org":"acme","state":"narrowed","supported":true,"narrowing":{"holder":"run-1","entries":["first.example.org","second.example.org"],"applied":true}}`
	for _, tc := range []struct{ name, key, value string }{
		{"another org", `"acme"`, `"beta"`},
		{"another holder", `"run-1"`, `"run-2"`},
		{"another set", `"second.example.org"`, `"outside.example.org"`},
		{"duplicate host", `"second.example.org"`, `"first.example.org"`},
		{"hold unapplied", `"applied":true`, `"applied":false`},
		{"allowlist in force", `"narrowed"`, `"allowlist"`},
		{"unsupported image", `"supported":true`, `"supported":false`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := serveRaw(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, strings.Replace(good, tc.key, tc.value, 1))
			})
			if err := c.NarrowEgress(t.Context(), "acme", "run-1", []string{"second.example.org", "first.example.org"}); !errors.Is(err, berth.ErrContract) {
				t.Fatalf("unconfirmed hold: %v", err)
			}
		})
	}
	c := serveRaw(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, good) })
	if err := c.NarrowEgress(t.Context(), "acme", "run-1", []string{"second.example.org", "first.example.org"}); err != nil {
		t.Fatalf("the same set in a different order: %v", err)
	}
	if err := c.LiftEgress(t.Context(), "acme", "run-1"); !errors.Is(err, berth.ErrContract) {
		t.Fatalf("unconfirmed lift: %v", err)
	}
}

func TestEgressLostReply(t *testing.T) {
	for _, applied := range []bool{false, true} {
		t.Run(fmt.Sprint(applied), func(t *testing.T) {
			var held atomic.Bool
			c := serveRaw(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					state, narrowing := "allowlist", "null"
					if held.Load() {
						state, narrowing = "narrowed", `{"holder":"holder","entries":[],"applied":true}`
					}
					_, _ = fmt.Fprintf(w, `{"schema":"berth.egress/v1","org":"acme","state":%q,"supported":true,"narrowing":%s}`, state, narrowing)
					return
				}
				if r.Method != http.MethodPut || r.URL.Path != "/v1/orgs/acme/egress/holder" {
					t.Errorf("wrong request: %s %s", r.Method, r.URL.Path)
				}
				held.Store(applied)
				// An incomplete response body models a disconnect after accepting the request.
				w.Header().Set("Content-Length", "100")
				_, _ = fmt.Fprint(w, "{")
			})
			err := c.NarrowEgress(t.Context(), "acme", "holder", nil)
			if !errors.Is(err, sandbox.ErrUnavailable) {
				t.Fatalf("lost reply: %v", err)
			}
			state, err := c.EgressStatus(t.Context(), "acme")
			if err != nil || (state.Narrowing != nil) != applied {
				t.Fatalf("egress after lost reply: %+v, %v; want hold %v", state, err, applied)
			}
		})
	}
}
