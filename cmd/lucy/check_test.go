package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The oracle is LUCY-VAL-001 and LUCY-VAL-006: lucy check runs a Runway's stages as plain processes,
// shows only failures, keeps each stage's result by tree and stage config so the same stage on the
// same tree does not run again, and says so when a Runway has no checks.
func TestLucyCheck(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	counter := filepath.Join(t.TempDir(), "builds")
	sock := startDaemonWith(t, func(db string) {
		res := filepath.Join(filepath.Dir(filepath.Dir(db)), "config", "lucy", "resources")
		if err := os.MkdirAll(res, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, doc := range map[string]string{
			"airspace.yaml": "apiVersion: lucy/v1alpha1\nkind: Airspace\nmetadata: { name: acme, namespace: acme }\nspec: {}\n",
			"checks.yaml": "apiVersion: ai-sdlc.io/v1alpha1\nkind: AdapterBinding\nmetadata: { name: web-checks, namespace: acme }\n" +
				"spec:\n  interface: CodeAnalysis\n  type: lucy-check\n  version: 1.0.0\n  config:\n    runway: web\n    stages:\n" +
				"      - { name: build, run: [sh, -c, 'echo built >> " + counter + "'] }\n" +
				"      - { name: test, run: [sh, -c, 'test -f ok.txt || { echo TestLogin failed; exit 2; }'] }\n" +
				"      - { name: lint, run: [sh, -c, 'echo style nit; exit 1'], enforcement: soft }\n",
		} {
			if err := os.WriteFile(filepath.Join(res, name), []byte(doc), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	})
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := lucy("check", "--socket", sock, "acme/web", dir)
	if code != 1 || !strings.Contains(out, "FAIL test (exit 2)\n  TestLogin failed\n") || !strings.Contains(out, "soft fail lint (exit 1)\n  style nit\n") ||
		strings.Contains(out, "build") || !strings.Contains(out, ": 1 passed, 1 failed, 1 soft failures, 0 reused\n") {
		t.Fatalf("a failing check: %d %q %q", code, out, errOut)
	}
	// The same tree: every result is reused, nothing runs again.
	if code, out, _ := lucy("check", "--socket", sock, "acme/web", dir); code != 1 || !strings.Contains(out, "3 reused") {
		t.Fatalf("again: %d %q", code, out)
	}
	if b, _ := os.ReadFile(counter); strings.Count(string(b), "built") != 1 {
		t.Fatalf("the build ran %q", b)
	}
	// Fixed: the tree changed, so each stage runs again, and the check passes.
	if err := os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := lucy("check", "--socket", sock, "acme/web", dir); code != 0 || !strings.Contains(out, ": 2 passed, 0 failed, 1 soft failures, 0 reused\n") || strings.Contains(out, "FAIL") {
		t.Fatalf("fixed: %d %q", code, out)
	}
	if code, out, _ := lucy("events", "--socket", sock); code != 0 || strings.Count(out, "check.stage_ran") != 6 {
		t.Fatalf("events: %q", out)
	}
	// A Runway without a lucy-check binding has no checks.
	if code, _, errOut := lucy("check", "--socket", sock, "acme/api", dir); code != 1 || !strings.Contains(errOut, "has no lucy-check binding") || !strings.Contains(errOut, "wait for the owner") {
		t.Fatalf("no checks: %d %q", code, errOut)
	}
	if code, _, errOut := lucy("check", "--socket", sock, "acme"); code != 2 || !strings.Contains(errOut, "<org>/<runway>") {
		t.Fatalf("bad args: %d %q", code, errOut)
	}
}
