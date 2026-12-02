package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/api"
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
				"spec: { shape: ship, goal: fix the login page, runway: web, delivery: pull-request, autonomy: owner, acceptance: the login test passes }\n",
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
	code, out, _ = lucy("flights", "--socket", sock)
	if code != 0 || !strings.Contains(out, "flights[2]") || !strings.Contains(out, "acme/fix-login,ship,True (Ready)") {
		t.Errorf("the table: %d %q", code, out)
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
	code, _, errOut := lucy("flights", "adopt", "--socket", sock, "acme/web", "5")
	if code == 0 || !strings.Contains(errOut, "--dispatch") {
		t.Fatalf("adopt on a daemon that dispatches nothing: exit %d, %q", code, errOut)
	}
}
