package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// lucy flight new, end to end on a real daemon: --dry-run prints YAML that lucy config validate
// admits, and writes nothing; the write lands the Flight, which lucy flights then lists; the same
// name again, or an autonomy looser than the Runway's, writes nothing and lists why.
func TestFlightNewWritesAValidFlight(t *testing.T) {
	var res string
	sock := startDaemonWith(t, func(db string) {
		res = filepath.Join(filepath.Dir(filepath.Dir(db)), "config", "lucy", "resources")
		if err := os.MkdirAll(res, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, doc := range map[string]string{
			"airspace.yaml": "apiVersion: lucy/v1alpha1\nkind: Airspace\nmetadata: { name: acme, namespace: acme }\nspec: {}\n",
			"runway.yaml":   "apiVersion: lucy/v1alpha1\nkind: Runway\nmetadata: { name: web, namespace: acme }\nspec: { clientConfirms: true }\n",
		} {
			if err := os.WriteFile(filepath.Join(res, name), []byte(doc), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	})
	args := []string{"flight", "new", "--socket", sock, "--org", "acme", "--runway", "web", "--closes", "12", "--class", "web-fix",
		"--goal", "fix the login page\nand its \"error\" text", "--acceptance", "the login test passes"}
	code, out, errOut := lucy(append(args, "--dry-run")...)
	if code != 0 || !strings.Contains(errOut, "flight: acme/issue-12") || !strings.Contains(errOut, "posture: client (its Runway's)") ||
		!strings.Contains(errOut, "written: no (dry run)") {
		t.Fatalf("dry run: exit %d\n%s\n%s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(res, "acme")); err == nil {
		t.Fatal("a dry run wrote into the config directory")
	}
	check := t.TempDir()
	for name, data := range map[string]string{"flight.yaml": out} {
		if err := os.WriteFile(filepath.Join(check, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"airspace.yaml", "runway.yaml"} {
		data, _ := os.ReadFile(filepath.Join(res, name))
		_ = os.WriteFile(filepath.Join(check, name), data, 0o600)
	}
	if code, vout, verr := lucy("config", "validate", check); code != 0 || !strings.Contains(vout, "result: all 3 valid") {
		t.Fatalf("the printed YAML does not validate: exit %d\n%s%s\n%s", code, vout, verr, out)
	}
	code, out, errOut = lucy(args...)
	if code != 0 || !strings.Contains(out, "file: acme/flights/issue-12.yaml") || !strings.Contains(out, "written: yes") ||
		!strings.Contains(out, "by: local/uid/") || !strings.Contains(out, "reload: applied") {
		t.Fatalf("write: exit %d\n%s\n%s", code, out, errOut)
	}
	if code, out, _ := lucy("flights", "--socket", sock); code != 0 || !strings.Contains(out, "acme/issue-12,ship,True") {
		t.Fatalf("lucy flights does not list it:\n%s", out)
	}
	code, out, _ = lucy(append(args, "--autonomy", "green", "--name", "other")...)
	if code != 1 || !strings.Contains(out, `autonomy "green" is looser than Runway acme/web's client posture`) || !strings.Contains(out, "nothing was written") {
		t.Fatalf("a looser autonomy: exit %d\n%s", code, out)
	}
	code, out, _ = lucy(args...)
	if code != 1 || !strings.Contains(out, "Flight acme/issue-12 already has it") || !strings.Contains(out, "already exists") {
		t.Fatalf("the same name again: exit %d\n%s", code, out)
	}
	if code, _, errOut := lucy("flight", "new", "--closes", "x"); code != 2 || !strings.Contains(errOut, "issue number") {
		t.Fatalf("a bad --closes: exit %d %s", code, errOut)
	}
}
