package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/check"
)

// The oracle is LUCY-VAL-001 and LUCY-VAL-006: lucy check runs a Runway's stages as plain processes,
// shows only failures, keeps each stage's result by tree and stage config so the same passing stage
// on the same tree does not run again (a fail is never reused), and says so when a Runway has no
// checks.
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
			// Two bindings for api, one of them refused: api has no checks. docs's one binding is refused.
			"api.yaml": "apiVersion: ai-sdlc.io/v1alpha1\nkind: AdapterBinding\nmetadata: { name: api-checks, namespace: acme }\n" +
				"spec:\n  interface: CodeAnalysis\n  type: lucy-check\n  version: 1.0.0\n  config:\n    runway: api\n    stages: [ { name: b, run: [make] } ]\n" +
				"---\napiVersion: ai-sdlc.io/v1alpha1\nkind: AdapterBinding\nmetadata: { name: api-new, namespace: acme }\n" +
				"spec:\n  interface: CodeAnalysis\n  type: lucy-check\n  version: 1.0.0\n  config:\n    runway: api\n    stages: [ { name: b, run: [make], timeout: 500ms } ]\n",
			"docs.yaml": "apiVersion: ai-sdlc.io/v1alpha1\nkind: AdapterBinding\nmetadata: { name: docs-checks, namespace: acme }\n" +
				"spec:\n  interface: CodeAnalysis\n  type: lucy-check\n  version: 1.0.0\n  config:\n    runway: docs\n    stages: [ { name: b, run: ['make all'] } ]\n",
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
	// The same tree: the pass is reused and does not run again; a fail is never reused, so the failing
	// stages run again (and show their output again).
	if code, out, _ := lucy("check", "--socket", sock, "acme/web", dir); code != 1 || !strings.Contains(out, ": 1 passed, 1 failed, 1 soft failures, 1 reused\n") ||
		!strings.Contains(out, "FAIL test (exit 2)\n  TestLogin failed\n") {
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
	if code, out, _ := lucy("events", "--socket", sock); code != 0 || strings.Count(out, "check.stage_ran") != 8 {
		t.Fatalf("events: %q", out)
	}
	// A Runway without a lucy-check binding in use has no checks: none at all, two (one of them
	// refused), or one refused.
	for _, runway := range []string{"acme/none", "acme/api", "acme/docs"} {
		if code, _, errOut := lucy("check", "--socket", sock, runway, dir); code != 1 || !strings.Contains(errOut, "has no checks") || !strings.Contains(errOut, "wait for the owner") {
			t.Fatalf("%s: no checks: %d %q", runway, code, errOut)
		}
	}
	code, out, errOut = lucy("config", "status", "--socket", sock)
	for _, want := range []string{
		"acme,AdapterBinding,web-checks,checks.yaml#1,Checks,True,Applied,",
		"acme,AdapterBinding,api-checks,api.yaml#1,Checks,False,Conflict,",
		"acme,AdapterBinding,api-new,api.yaml#2,Checks,False,Conflict,",
		"acme,AdapterBinding,docs-checks,docs.yaml#1,Checks,False,Refused,",
	} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("config status lacks %q: %d %q %q", want, code, out, errOut)
		}
	}
	if code, _, errOut := lucy("check", "--socket", sock, "acme"); code != 2 || !strings.Contains(errOut, "<org>/<runway>") {
		t.Fatalf("bad args: %d %q", code, errOut)
	}
}

// When the daemon refuses to keep the results (here, the binding went away mid-run), lucy check
// still shows the failures it found, then the error, and exits 1.
func TestLucyCheckShowsFailuresWhenRecordFails(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	marks := t.TempDir()
	started, proceed := filepath.Join(marks, "started"), filepath.Join(marks, "proceed")
	var binding string
	sock := startDaemonWith(t, func(db string) {
		res := filepath.Join(filepath.Dir(filepath.Dir(db)), "config", "lucy", "resources")
		if err := os.MkdirAll(res, 0o700); err != nil {
			t.Fatal(err)
		}
		binding = filepath.Join(res, "checks.yaml")
		doc := "apiVersion: ai-sdlc.io/v1alpha1\nkind: AdapterBinding\nmetadata: { name: web-checks, namespace: acme }\n" +
			"spec:\n  interface: CodeAnalysis\n  type: lucy-check\n  version: 1.0.0\n  config:\n    runway: web\n    stages:\n" +
			"      - { name: test, run: [sh, -c, 'touch " + started + "; i=0; while [ ! -f " + proceed + " ] && [ $i -lt 200 ]; do sleep 0.05; i=$((i+1)); done; echo TestLogin failed; exit 2'] }\n"
		if err := os.WriteFile(binding, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	type result struct {
		code     int
		out, err string
	}
	done := make(chan result, 1)
	go func() {
		code, out, errOut := lucy("check", "--socket", sock, "acme/web", dir)
		done <- result{code, out, errOut}
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the stage did not start")
		}
	}
	if err := os.Remove(binding); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := lucy("config", "reload", "--socket", sock); code != 0 {
		t.Fatalf("reload: %d %q %q", code, out, errOut)
	}
	if err := os.WriteFile(proceed, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.code != 1 || !strings.Contains(r.out, "FAIL test (exit 2)\n  TestLogin failed\n") || !strings.Contains(r.err, "error: ") || !strings.Contains(r.err, "has no checks") {
		t.Fatalf("a refused record: %d %q %q", r.code, r.out, r.err)
	}
}

// A run whose cache was bypassed says so, once.
func TestPrintCheckShowsACacheBypass(t *testing.T) {
	var out strings.Builder
	rs := []check.Result{
		{Stage: "build", Enforcement: check.Hard, Outcome: check.Pass, CacheBypassed: "dirty submodule lib"},
		{Stage: "test", Enforcement: check.Hard, Outcome: check.Pass, CacheBypassed: "dirty submodule lib"},
	}
	if code := printCheck(rs, &out); code != 0 || strings.Count(out.String(), "cache bypassed: dirty submodule lib\n") != 1 {
		t.Fatalf("%d %q", code, out.String())
	}
}

// A failure shows its failing lines before the end of the output, and its tabs as the terminal shows
// them, not as the text \u0009.
func TestPrintCheckShowsTheFailingLinesFirstAndNoEscapedTabs(t *testing.T) {
	var log strings.Builder
	log.WriteString("--- FAIL: TestTimingFlake (0.01s)\n    flake_test.go:12: took 3s\nFAIL\nFAIL\texample.com/sandbox\t0.30s\n")
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&log, "ok  \texample.com/pkg%d\t0.01s\n", i)
	}
	log.WriteString("FAIL\n")
	rs := []check.Result{{Stage: "test", Enforcement: check.Hard, Tree: strings.Repeat("a", 40), Outcome: check.Fail, Exit: 1, Tail: check.Tail([]byte(log.String()))}}
	var out strings.Builder
	if code := printCheck(rs, &out); code != 1 {
		t.Fatalf("exit %d", code)
	}
	got := out.String()
	fail, end := strings.Index(got, "--- FAIL: TestTimingFlake"), strings.Index(got, "example.com/pkg99")
	if fail < 0 || end < fail || strings.Contains(got, `\u0009`) || !strings.Contains(got, "FAIL    example.com/sandbox") {
		t.Fatalf("the failing lines are not first, or a tab is escaped:\n%s", got)
	}
}
