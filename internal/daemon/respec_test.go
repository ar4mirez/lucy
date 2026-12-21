package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/tower"
)

// writeReady replaces the Ready Flight fix-login's file with a Flight whose spec is the given
// fields, after the fixed ones, and reloads the config, which must apply.
func writeReady(t *testing.T, o Options, c *client.Client, fields string) {
	t.Helper()
	doc := "apiVersion: lucy/v1alpha1\nkind: Flight\nmetadata: { name: fix-login, namespace: acme }\nspec: { runway: web, " + fields + " }\n"
	if err := os.WriteFile(filepath.Join(o.ResourcesDir, "ready.yaml"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	var r api.ReloadResult
	if err := c.Call(context.Background(), api.MethodReload, api.NoParams{}, &r); err != nil || !r.Applied {
		t.Fatalf("reload %+v, %v", r, err)
	}
}

func listedFlight(t *testing.T, c *client.Client) api.FlightInfo {
	t.Helper()
	for _, f := range flightList(t, c) {
		if f.Org == "acme" && f.Name == "fix-login" {
			return f
		}
	}
	t.Fatal("flights.list does not list acme/fix-login")
	return api.FlightInfo{}
}

func respecEvents(t *testing.T, c *client.Client) []api.EventInfo {
	t.Helper()
	page, err := c.Events(context.Background(), api.EventsParams{})
	if err != nil {
		t.Fatal(err)
	}
	var out []api.EventInfo
	for _, e := range page.Events {
		if e.Type == "task.respecified" {
			out = append(out, e)
		}
	}
	return out
}

// An edited Flight file changes nothing in flight, not even through config.reload: only lucy respec
// (flights.respec) takes its goal and acceptance, recorded under the caller, and flights.list then
// shows them. A second call, with nothing new in the file, records nothing.
func TestRespecTakesTheReloadedFlightFile(t *testing.T) {
	o := opts(shortTempDir(t))
	o.TowerPollInterval = 20 * time.Millisecond
	o.Dispatch = true
	writeFlights(t, o, "spec: {}")
	c := startClient(t, o)
	if d := dispatched(t, c, "acme", "fix-login"); d.Reason != ReasonDispatched {
		t.Fatalf("the Dispatched condition %+v", d)
	}
	before := listedFlight(t, c)
	if before.Goal != "fix the login page" || before.Acceptance != "the login test passes" || before.RespecBy != "" {
		t.Fatalf("flights.list before: %+v", before)
	}
	writeReady(t, o, c, `shape: ship, goal: "fix the login page, and the logout", delivery: pull-request, autonomy: owner, acceptance: the login and logout tests pass`)
	if got := listedFlight(t, c); got.Goal != before.Goal || got.Acceptance != before.Acceptance || len(respecEvents(t, c)) != 0 {
		t.Fatalf("a reload changed the flight in flight: %+v", got)
	}
	var res api.RespecResult
	if err := c.Call(context.Background(), api.MethodRespec, api.RespecParams{Org: "acme", Flight: "fix-login"}, &res); err != nil {
		t.Fatal(err)
	}
	if !res.Changed || res.Goal != "fix the login page, and the logout" || res.Acceptance != "the login and logout tests pass" ||
		!strings.HasPrefix(res.By, "local/uid/") || res.State == "" {
		t.Fatalf("respec: %+v", res)
	}
	after := listedFlight(t, c)
	if after.Goal != res.Goal || after.Acceptance != res.Acceptance || after.RespecBy != res.By || after.RespecAt.IsZero() || after.Autonomy != before.Autonomy {
		t.Fatalf("flights.list after: %+v", after)
	}
	evs := respecEvents(t, c)
	if len(evs) != 1 || evs[0].Actor != res.By {
		t.Fatalf("task.respecified events %+v", evs)
	}
	var ev tower.Respecified
	if err := json.Unmarshal(evs[0].Payload, &ev); err != nil || ev.By != res.By || ev.Acceptance != res.Acceptance || ev.Goal != res.Goal {
		t.Fatalf("event payload %s, %v", evs[0].Payload, err)
	}
	if err := c.Call(context.Background(), api.MethodRespec, api.RespecParams{Org: "acme", Flight: "fix-login"}, &res); err != nil || res.Changed || res.By != "" {
		t.Fatalf("a second respec: %+v, %v", res, err)
	}
	if n := len(respecEvents(t, c)); n != 1 {
		t.Fatalf("%d task.respecified events, want 1", n)
	}
}

// A Flight file that differs from the flight in anything but its goal and acceptance is refused,
// naming what differs, and nothing is recorded: no autonomy, delivery, closes, class or shape
// change gets in through lucy respec, and a looser autonomy never does.
func TestRespecRefusesAnythingButGoalAndAcceptance(t *testing.T) {
	o := opts(shortTempDir(t))
	o.TowerPollInterval = 20 * time.Millisecond
	o.Dispatch = true
	writeFlights(t, o, "spec: {}")
	c := startClient(t, o)
	if d := dispatched(t, c, "acme", "fix-login"); d.Reason != ReasonDispatched {
		t.Fatalf("the Dispatched condition %+v", d)
	}
	const goalAndAcceptance = "goal: a new goal, acceptance: a new acceptance, "
	for name, c2 := range map[string]struct{ fields, want string }{
		"a looser autonomy": {"shape: ship, delivery: pull-request, autonomy: green", `autonomy is "green", the flight's is "owner"`},
		"a class":           {"shape: ship, delivery: pull-request, autonomy: owner, class: docs", `class is "docs", the flight's is ""`},
		"closes":            {"shape: ship, delivery: pull-request, autonomy: owner, closes: [5]", "closes is [5], the flight's is []"},
		"a shape":           {"shape: research, delivery: report, autonomy: owner", `shape is "research", the flight's is "ship"`},
	} {
		t.Run(name, func(t *testing.T) {
			writeReady(t, o, c, goalAndAcceptance+c2.fields)
			var res api.RespecResult
			err := c.Call(context.Background(), api.MethodRespec, api.RespecParams{Org: "acme", Flight: "fix-login"}, &res)
			var ae *api.Error
			if !errors.As(err, &ae) || ae.Code != api.CodeInvalidParams || ae.Data.Field != "flight" ||
				!strings.Contains(ae.Data.Help, c2.want) || !strings.Contains(ae.Data.Help, "changes only the goal and the acceptance") {
				t.Fatalf("respec: %+v, %v; want a refusal naming %q", res, err, c2.want)
			}
			if got := listedFlight(t, c); got.Goal != "fix the login page" || got.Acceptance != "the login test passes" || len(respecEvents(t, c)) != 0 {
				t.Fatalf("a refused respec changed the flight: %+v", got)
			}
		})
	}
	// A flight the Tower does not fly, and one that is not Ready, are refused.
	for name, p := range map[string]api.RespecParams{
		"a draft":   {Org: "acme", Flight: "draft"},
		"unknown":   {Org: "acme", Flight: "nope"},
		"other org": {Org: "other", Flight: "fix-login"},
	} {
		var res api.RespecResult
		err := c.Call(context.Background(), api.MethodRespec, p, &res)
		var ae *api.Error
		if !errors.As(err, &ae) || ae.Code != api.CodeInvalidParams || ae.Data.Field != "flight" {
			t.Errorf("%s: %+v, %v", name, res, err)
		}
	}
}
