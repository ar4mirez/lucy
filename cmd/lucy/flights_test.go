package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/backlog"
	"github.com/ar4mirez/lucy/internal/spec"
)

// lucy flights --json writes each Flight the daemon loaded as a BacklogTask document, one per line,
// that the spec's vendored BacklogTask schema accepts (LUCY-SPEC-017).
func TestFlightsAsBacklogTasks(t *testing.T) {
	sock := startDaemonWith(t, func(db string) {
		res := filepath.Join(filepath.Dir(filepath.Dir(db)), "config", "lucy", "resources")
		if err := os.MkdirAll(res, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, doc := range map[string]string{
			"airspace.yaml": "apiVersion: lucy/v1alpha1\nkind: Airspace\nmetadata: { name: acme, namespace: acme }\nspec: {}\n",
			"runway.yaml":   "apiVersion: lucy/v1alpha1\nkind: Runway\nmetadata: { name: web, namespace: acme }\nspec: {}\n",
			"ready.yaml": "apiVersion: lucy/v1alpha1\nkind: Flight\nmetadata: { name: fix-login, namespace: acme }\n" +
				"spec: { class: web-fix, shape: ship, goal: fix the login page, runway: web, delivery: pull-request, autonomy: owner, acceptance: the login test passes }\n",
			"draft.yaml": "apiVersion: lucy/v1alpha1\nkind: Flight\nmetadata: { name: draft, namespace: acme }\nspec: { goal: someday }\n",
		} {
			if err := os.WriteFile(filepath.Join(res, name), []byte(doc), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	})
	code, out, errOut := lucy("flights", "--json", "--socket", sock)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 BacklogTask lines, got %q", out)
	}
	byID := map[string]map[string]any{}
	for _, l := range lines {
		var doc map[string]any
		if err := json.Unmarshal([]byte(l), &doc); err != nil {
			t.Fatal(err)
		}
		if errs, err := spec.Validate(spec.BacklogTaskSchema, doc); err != nil || len(errs) > 0 {
			t.Fatalf("%s is not a BacklogTask: %v %v", l, err, errs)
		}
		byID[doc["id"].(string)] = doc
	}
	ready, draft := byID["acme/fix-login"], byID["acme/draft"]
	if ready["title"] != "fix the login page" || ready["status"] != "ready" || ready["dispatchable"] != true {
		t.Errorf("the ready Flight: %v", ready)
	}
	if draft["status"] != "not ready" || draft["dispatchable"] != false || draft["dispatchableReason"] == nil {
		t.Errorf("the draft Flight: %v", draft)
	}
	if ready["class"] != "web-fix" || draft["class"] != "" {
		t.Errorf("the classes: %v and %v", ready["class"], draft["class"])
	}
	code, out, _ = lucy("flights", "--socket", sock)
	if code != 0 || !strings.Contains(out, "flights[2]") || !strings.Contains(out, "acme/fix-login,ship,True (Ready)") {
		t.Errorf("the table: %d %q", code, out)
	}
	if !strings.Contains(out, "cost,class,goal}") || !strings.Contains(out, "$0.0000,web-fix,fix the login page\n") || !strings.Contains(out, "$0.0000,,someday\n") {
		t.Errorf("the table's classes: %q", out)
	}
}

// A research Flight is Ready like a ship one (LUCY-SPEC-012); lucy flights report prints a
// reported one's report line by line, every control character escaped, and refuses a Flight with
// none.
func TestFlightsReport(t *testing.T) {
	sock := startDaemonWith(t, func(db string) {
		res := filepath.Join(filepath.Dir(filepath.Dir(db)), "config", "lucy", "resources")
		if err := os.MkdirAll(res, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, doc := range map[string]string{
			"airspace.yaml": "apiVersion: lucy/v1alpha1\nkind: Airspace\nmetadata: { name: acme, namespace: acme }\nspec: {}\n",
			"runway.yaml":   "apiVersion: lucy/v1alpha1\nkind: Runway\nmetadata: { name: web, namespace: acme }\nspec: {}\n",
			"scout.yaml": "apiVersion: lucy/v1alpha1\nkind: Flight\nmetadata: { name: scout, namespace: acme }\n" +
				"spec: { shape: research, goal: why is the build slow, runway: web, delivery: report, autonomy: owner, acceptance: the cause is named }\n",
		} {
			if err := os.WriteFile(filepath.Join(res, name), []byte(doc), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	})
	code, out, _ := lucy("flights", "--socket", sock)
	if code != 0 || !strings.Contains(out, "acme/scout,research,True (Ready)") {
		t.Fatalf("the table: %d %q; want the research Flight ready", code, out)
	}
	code, _, errOut := lucy("flights", "report", "--socket", sock, "acme/scout")
	if code != 1 || !strings.Contains(errOut, "Flight acme/scout has no report (state not flown)") {
		t.Fatalf("a Flight with no report: exit %d, %q", code, errOut)
	}
	for _, args := range [][]string{{"flights", "report", "--socket", sock}, {"flights", "report", "--socket", sock, "scout"}} {
		if code, _, _ := lucy(args...); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
	if code, _, errOut := lucy("flights", "report", "--socket", sock, "acme/nope"); code != 1 || !strings.Contains(errOut, "no Flight acme/nope") {
		t.Errorf("an unknown Flight: exit %d, %q", code, errOut)
	}
	var b strings.Builder
	writeReport(&b, api.FlightInfo{Org: "acme", Name: "scout", State: "reported", Report: "the cache key\n\x1b[31mmisses\\ the lockfile\x1b[0m\nEvidence: runs 4 and 7 failed, in the \"nightly\" job.\n"})
	want := "report: acme/scout (reported)\nby: its research Pilot; untrusted text, escaped\n  the cache key\n  \\u001B[31mmisses\\\\ the lockfile\\u001B[0m\n" +
		"  Evidence: runs 4 and 7 failed, in the \"nightly\" job.\n"
	if b.String() != want {
		t.Fatalf("the report printed as\n%q\nwant\n%q", b.String(), want)
	}
}

// lucy flights adopt needs a Runway and a pull request number, and a daemon that dispatches: this
// one does not, so it says how to start one that does (D15).
func TestFlightsAdopt(t *testing.T) {
	sock := startDaemon(t)
	for _, args := range [][]string{
		{"flights", "adopt", "--socket", sock},
		{"flights", "adopt", "--socket", sock, "acme/web"},
		{"flights", "adopt", "--socket", sock, "web", "5"},
		{"flights", "adopt", "--socket", sock, "acme/web", "five"},
		{"flights", "adopt", "--socket", sock, "acme/web", "0"},
		{"flights", "adopt", "--socket", sock, "acme/web", "#5"},
	} {
		if code, _, _ := lucy(args...); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
	for _, class := range []string{"", "Deps", "-deps", "de ps", strings.Repeat("a", 33)} {
		code, _, errOut := lucy("flights", "adopt", "--socket", sock, "--class", class, "acme/web", "5")
		if code != 2 || !strings.Contains(errOut, spec.ClassRule) {
			t.Errorf("--class %q: exit %d, %q; want it refused with the rule", class, code, errOut)
		}
	}
	for _, args := range [][]string{
		{"flights", "adopt", "--socket", sock, "acme/web", "5"},
		{"flights", "adopt", "--socket", sock, "--class", "deps", "acme/web", "5"},
	} {
		if code, _, errOut := lucy(args...); code == 0 || !strings.Contains(errOut, "--dispatch") {
			t.Fatalf("%q on a daemon that dispatches nothing: exit %d, %q", args, code, errOut)
		}
	}
}

// lucy flights adopt --class sends the class with the adoption and prints it; without the flag it
// sends and prints none (D17).
func TestFlightsAdoptSendsTheClass(t *testing.T) {
	sock := filepath.Join(shortTempDir(t), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	sent := make(chan string, 1)
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     int64           `json:"id"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.Unmarshal(body, &req)
		sent <- string(req.Params)
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"flight":"adopt-acme-web-5","state":"review","pr":5,"author":"bot","head":"abc"}}`, req.ID)
	})}
	go srv.Serve(ln) //nolint:errcheck // returns ErrServerClosed at cleanup
	t.Cleanup(func() { _ = srv.Close() })
	for class, want := range map[string]string{
		"deps": `{"org":"acme","runway":"web","pr":5,"class":"deps"}`,
		"":     `{"org":"acme","runway":"web","pr":5}`,
	} {
		args := []string{"flights", "adopt", "--socket", sock}
		if class != "" {
			args = append(args, "--class", class)
		}
		code, out, errOut := lucy(append(args, "acme/web", "5")...)
		if code != 0 {
			t.Fatalf("exit %d: %s", code, errOut)
		}
		if got := <-sent; got != want {
			t.Errorf("sent %s, want %s", got, want)
		}
		if strings.Contains(out, "class:") != (class != "") || (class != "" && !strings.Contains(out, "class: deps\n")) {
			t.Errorf("class %q: printed %q", class, out)
		}
	}
}

func TestWriteFlightsShowsWarnings(t *testing.T) {
	var out strings.Builder
	writeFlights(&out, api.FlightList{Flights: []api.FlightInfo{{Org: "acme", Name: "f1", Warnings: []string{"unrecognized\x1b risk"}}}})
	if !strings.Contains(out.String(), "\n    warning: unrecognized\\u001B risk\n") {
		t.Fatalf("no warning under f1:\n%s", out.String())
	}
}

// A flight whose queued run has no runner says so under its row, so the owner reads that no runner
// is connected and how to start one (audit item D3).
func TestWriteFlightsSaysNoRunnerIsConnected(t *testing.T) {
	var out strings.Builder
	writeFlights(&out, api.FlightList{Flights: []api.FlightInfo{
		{Org: "acme", Name: "f1", Shape: "ship", State: "flying", Goal: "fix it", Waiting: "waiting on you: no runner is serving org acme, so run f1#1 stays queued."},
		{Org: "acme", Name: "f2", Shape: "ship", State: "flying", Goal: "other"},
	}})
	got := out.String()
	if !strings.Contains(got, "\n    \"waiting on you: no runner is serving org acme, so run f1#1 stays queued.\"\n") {
		t.Fatalf("no waiting line under f1:\n%s", got)
	}
	if strings.Count(got, "waiting on you") != 1 {
		t.Fatalf("a flight with a runner shows no notice:\n%s", got)
	}
}

// lucy flights shows each flight's newest run and that run's state, in the table and in --json
// (#229); a flight with no run shows neither.
func TestFlightsShowTheLatestRun(t *testing.T) {
	list := api.FlightList{Flights: []api.FlightInfo{
		{Org: "acme", Name: "fix", Shape: "ship", State: "flying", Runs: 2, LatestRun: "acme/fix#2", RunState: "leased", Goal: "fix it"},
		{Org: "acme", Name: "new", Shape: "ship", Goal: "not yet"},
	}}
	var out bytes.Buffer
	writeFlights(&out, list)
	got := out.String()
	for _, want := range []string{"runs,run,run_state,tokens,cost,class,goal}:", "acme/fix,ship,", ",2,acme/fix#2,leased,0,$0.0000,,fix it\n", ",0,,,0,$0.0000,,not yet\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("the table lacks %q:\n%s", want, got)
		}
	}
	task := backlog.Task(list.Flights[0])
	if task["latestRun"] != "acme/fix#2" || task["runState"] != "leased" {
		t.Errorf("the backlog task: %v", task)
	}
	if err := backlog.Validate(task); err != nil {
		t.Error(err)
	}
	if task := backlog.Task(list.Flights[1]); task["latestRun"] != nil || task["runState"] != nil {
		t.Errorf("a flight with no run: %v", task)
	}
}

// A run's id can be typed with @ instead of #, which a shell would read as a comment.
func TestParseFlightRefTakesAt(t *testing.T) {
	for ref, want := range map[string]int{"acme/f1#2": 2, "acme/f1@2": 2, "acme/f1": 0} {
		org, flight, run, ok := parseFlightRef(ref)
		if !ok || org != "acme" || flight != "f1" || run != want {
			t.Errorf("%s: %q %q %d %v", ref, org, flight, run, ok)
		}
	}
}
