package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/spec"
)

// flights.new writes a checked Flight into the config directory, records it under the caller and
// reloads, so the Flight is loaded at once; a dry run, a taken name and an issue the org's forge
// cannot read write nothing.
func TestFlightNewWritesRecordsAndReloads(t *testing.T) {
	o := opts(shortTempDir(t))
	writeFlights(t, o, "spec: { autonomyPolicy: standard, autonomyLevel: 1 }")
	if err := os.WriteFile(filepath.Join(o.ResourcesDir, "policy.yaml"), []byte(standardPolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	c := startClient(t, o)
	ctx := context.Background()
	call := func(p api.FlightNewParams) api.FlightNewResult {
		t.Helper()
		var res api.FlightNewResult
		if err := c.Call(ctx, api.MethodFlightNew, p, &res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	file := filepath.Join(o.ResourcesDir, "acme", "flights", "fix-signup.yaml")
	p := api.FlightNewParams{Org: "acme", Runway: "web", Name: "fix-signup", Goal: "fix the signup page", Acceptance: "the signup test passes", Closes: []int{4}, DryRun: true}
	dry := call(p)
	if dry.Written || !dry.DryRun || len(dry.Refused) > 0 || dry.Posture != "green" || !dry.Inherits || !strings.Contains(dry.YAML, "name: fix-signup") {
		t.Fatalf("dry run %+v", dry)
	}
	if _, err := os.Stat(file); err == nil {
		t.Fatal("a dry run wrote the file")
	}
	p.DryRun = false
	res := call(p)
	if !res.Written || res.By == "" || res.Reload == nil || !res.Reload.Applied || res.File != "acme/flights/fix-signup.yaml" || res.YAML != dry.YAML {
		t.Fatalf("write %+v", res)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != res.YAML {
		t.Fatalf("the file %q, %v", data, err)
	}
	page, err := c.Resources(ctx, api.ResourcesParams{})
	if err != nil {
		t.Fatal(err)
	}
	loaded := false
	for _, r := range page.Resources {
		if r.Kind == "Flight" && r.Namespace == "acme" && r.Name == "fix-signup" {
			for _, cond := range r.Conditions {
				loaded = loaded || cond.Type == spec.ConditionReady && cond.Status == string(spec.True)
			}
		}
	}
	if !loaded {
		t.Fatalf("the reload did not load the Flight Ready: %+v", page.Resources)
	}
	events, err := c.Events(ctx, api.EventsParams{Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	var created []FlightCreated
	for _, e := range events.Events {
		if e.Type == (FlightCreated{}).EventType() {
			var fc FlightCreated
			if err := json.Unmarshal(e.Payload, &fc); err != nil {
				t.Fatal(err)
			}
			created = append(created, fc)
		}
	}
	if len(created) != 1 || created[0].By != res.By || created[0].Flight != "fix-signup" || created[0].File != res.File || len(created[0].SHA256) != 64 {
		t.Fatalf("recorded %+v", created)
	}
	for name, tc := range map[string]struct {
		edit func(*api.FlightNewParams)
		want string
	}{
		"its own name again":  {func(*api.FlightNewParams) {}, "already has it"},
		"an existing Flight":  {func(p *api.FlightNewParams) { p.Name = "fix-login" }, "Flight acme/fix-login already has it"},
		"an unreadable issue": {func(p *api.FlightNewParams) { p.Name, p.FromIssue = "", 7 }, "issue #7 of Runway acme/web cannot be read through the org's forge"},
		"no goal":             {func(p *api.FlightNewParams) { p.Name, p.Goal = "other", "" }, "goal: give one"},
	} {
		q := p
		tc.edit(&q)
		res := call(q)
		if res.Written || !strings.Contains(strings.Join(res.Refused, "\n"), tc.want) {
			t.Errorf("%s: %+v", name, res)
		}
	}
	entries, _ := os.ReadDir(filepath.Dir(file))
	if len(entries) != 1 {
		t.Fatalf("the flights directory holds %d files", len(entries))
	}
}
