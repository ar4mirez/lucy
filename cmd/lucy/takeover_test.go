package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/daemon"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/takeover"
)

// The oracle is D17: lucy takeover is refused with every failing check listed and nothing
// recorded; lucy takeover ls lists the records the daemon rebuilt from its log, and --json writes
// them as the versioned contract the existing supervisor reads. The daemon has no forge route, so
// its forge is the stub: it reports no required checks, and no class can be taken over.
func TestTakeover(t *testing.T) {
	sock := startDaemonWith(t, func(db string) {
		res := filepath.Join(filepath.Dir(filepath.Dir(db)), "config", "lucy", "resources")
		if err := os.MkdirAll(res, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, doc := range map[string]string{
			"airspace.yaml": "apiVersion: lucy/v1alpha1\nkind: Airspace\nmetadata: { name: acme, namespace: acme }\nspec: {}\n",
			"web.yaml":      "apiVersion: lucy/v1alpha1\nkind: Runway\nmetadata: { name: web, namespace: acme }\nspec: { repository: acme/web, defaultBranch: main }\n",
			"bare.yaml":     "apiVersion: lucy/v1alpha1\nkind: Runway\nmetadata: { name: bare, namespace: acme }\nspec: {}\n",
		} {
			if err := os.WriteFile(filepath.Join(res, name), []byte(doc), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// Records written before the daemon starts: it rebuilds them from the log.
		ctx := context.Background()
		reg, err := daemon.Registry()
		if err != nil {
			t.Fatal(err)
		}
		st, err := eventstore.Open(ctx, db, eventstore.Options{Registry: reg, Projectors: daemon.Projectors(),
			SnapshotDir: filepath.Join(filepath.Dir(db), "snapshots")})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		taken := func(class string) takeover.Taken {
			return takeover.Taken{Org: "acme", Class: class, Shape: "ship", Posture: "owner", Reason: "agreed, at last",
				Runways: []takeover.Runway{{Name: "web", Repository: "acme/web", Remote: "https://github.com/acme/web.git", Branch: "main", RequiredChecks: []string{"ci"}}}}
		}
		if _, err := st.Append(ctx, takeover.Stream("acme", "docs"), eventstore.AnyVersion, "local/uid/1000", taken("docs")); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Append(ctx, takeover.Stream("acme", "old"), eventstore.AnyVersion, "local/uid/1000", taken("old"),
			takeover.HandedBackEvent{Reason: "back to the supervisor"}); err != nil {
			t.Fatal(err)
		}
	})

	code, out, errOut := lucy("takeover", "ls", "--socket", sock)
	lines := strings.Split(out, "\n")
	if code != 0 || len(lines) != 4 || lines[0] != "takeovers[2]{org,class,state,posture,runways,taken_by,taken_at,why}:" ||
		!strings.HasPrefix(lines[1], "  acme,docs,held,owner,web,local/uid/1000,") || !strings.HasSuffix(lines[1], "Z,") ||
		!strings.HasPrefix(lines[2], "  acme,old,handed_back,owner,web,local/uid/1000,") || !strings.HasSuffix(lines[2], ",back to the supervisor") {
		t.Fatalf("ls: %d %q %q", code, out, errOut)
	}
	code, out, errOut = lucy("takeover", "ls", "--socket", sock, "--json", "--org", "acme")
	var list api.TakeoverList
	if code != 0 || json.Unmarshal([]byte(out), &list) != nil || list.Version != 1 || len(list.Takeovers) != 2 ||
		list.Takeovers[0].State != "held" || list.Takeovers[1].State != "handed_back" || list.Takeovers[1].Why != "back to the supervisor" ||
		list.Takeovers[0].Runways[0].Remote != "https://github.com/acme/web.git" || list.Takeovers[0].TakenAt.IsZero() {
		t.Fatalf("ls --json: %d %q %q", code, out, errOut)
	}
	for _, key := range []string{`"version":1`, `"takeovers":[`, `"state":"held"`, `"taken_at":"`, `"changed_at":"`, `"required_checks":["ci"]`} {
		if !strings.Contains(out, key) {
			t.Errorf("ls --json lacks %s: %s", key, out)
		}
	}
	if code, out, _ := lucy("takeover", "ls", "--socket", sock, "--org", "beta", "--json"); code != 0 || out != "{\"version\":1,\"takeovers\":[]}\n" {
		t.Fatalf("an org with none, as JSON: %d %q", code, out)
	}
	if code, out, _ := lucy("takeover", "ls", "--socket", sock, "--org", "beta"); code != 0 || out != "takeovers[0]: none\n" {
		t.Fatalf("an org with none: %d %q", code, out)
	}

	// Refused: every failing check is listed, flags after the org and class as before them.
	code, out, errOut = lucy("takeover", "acme", "ship-lucy", "--socket", sock, "--repo", "web", "--repo", "bare", "--repo", "gone", "--reason", "go")
	want := "taken: false\nrefused[6]{check,runway,why}:\n" +
		"  shadow,,the shadow class is blocked: shadow mode holds no task of the class; import the existing supervisor's tasks of it\n" +
		"  bench,,the bench gate has no cases: the benchmark holds no case of the class\n" +
		"  sandbox,,\"the org has no Sandbox binding that opens, so no run's placement in its container can be proven\"\n" +
		"  required_checks,web,\"the Runway's forge reports no required checks on main: the org has no forge route, so its forge is a stub that reads nothing\"\n" +
		"  repository,bare,the Runway names no repository: a local fixture is never taken over\n" +
		"  runway,gone,the org has no Runway gone\n"
	if code != 1 || out != want || !strings.Contains(errOut, "the takeover is refused; nothing was recorded") {
		t.Fatalf("refused: %d\n%s\nwant\n%s\n%q", code, out, want, errOut)
	}
	// A held class is refused as held; a handed-back one is checked again like any other.
	if code, out, _ := lucy("takeover", "--socket", sock, "--repo", "web", "--reason", "again", "acme", "docs"); code != 1 || !strings.Contains(out, "  held,,\"lucy holds the class already, taken at ") {
		t.Fatalf("held: %d %q", code, out)
	}
	if code, out, _ := lucy("takeover", "--socket", sock, "--repo", "web", "--reason", "again", "acme", "old"); code != 1 || strings.Contains(out, "held,") ||
		!strings.Contains(out, "  shadow,,") {
		t.Fatalf("handed back: %d %q", code, out)
	}
	// A research class is refused with the reason.
	if code, out, _ := lucy("takeover", "--socket", sock, "acme", "ship-lucy", "--repo", "web", "--reason", "r", "--shape", "research"); code != 1 ||
		!strings.Contains(out, "  shape,,\"the shape is research, not ship") {
		t.Fatalf("research: %d %q", code, out)
	}
	if code, out, _ := lucy("takeover", "ls", "--socket", sock); code != 0 || !strings.HasPrefix(out, "takeovers[2]") {
		t.Fatalf("a refusal recorded something: %q", out)
	}
	// The daemon checks what the client did not.
	if code, _, errOut := lucy("takeover", "--socket", sock, "acme", "Ship", "--repo", "web", "--reason", "r"); code != 1 || !strings.Contains(errOut, "invalid_params") {
		t.Fatalf("a bad class: %d %q", code, errOut)
	}

	// Usage.
	for _, args := range [][]string{{"takeover"}, {"takeover", "acme"}, {"takeover", "acme", "c", "--reason", "r"}, {"takeover", "acme", "c", "--repo", "web"},
		{"takeover", "ls", "extra"}, {"takeover", "--bogus"}} {
		if code, out, errOut := lucy(args...); code != 2 || out != "" || !strings.Contains(errOut, "help: run `lucy takeover --help`") {
			t.Errorf("%v: %d %q %q", args, code, out, errOut)
		}
	}
	if code, out, _ := lucy("takeover", "--help"); code != 0 || !strings.HasPrefix(out, "Usage:\n  lucy takeover") {
		t.Fatalf("help: %d %q", code, out)
	}
}
