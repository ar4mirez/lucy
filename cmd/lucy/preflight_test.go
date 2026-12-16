package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/ar4mirez/lucy/internal/preflight"
	"github.com/ar4mirez/lucy/internal/sandbox/berth/berthtest"
	"github.com/ar4mirez/lucy/internal/testenv"
)

// --socket names the daemon preflight checks: its lock and runtime directory are the ones beside
// that socket, not the default daemon's.
func TestPreflightSocketFlagChecksItsOwnLock(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the lock is read from /proc/locks on Linux only")
	}
	dir := t.TempDir()
	t.Setenv("PATH", filepath.Join(dir, "bin"))
	t.Setenv("HOME", dir)
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(dir, "run"))
	// The default runtime directory's lock is held by a live process: this test.
	def := filepath.Join(dir, "run", "lucy")
	if err := os.MkdirAll(def, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(def, "lucy.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(other, 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	runPreflight([]string{"--check", "--json", "--socket", filepath.Join(other, "lucy.sock")}, &out, &errb)
	var rs []preflight.Result
	if err := json.Unmarshal(out.Bytes(), &rs); err != nil {
		t.Fatalf("%v: %s %s", err, out.String(), errb.String())
	}
	m := map[string]preflight.Result{}
	for _, r := range rs {
		m[r.Area+"/"+r.ID] = r
	}
	if r := m["incidents/daemon-lock"]; r.Status == preflight.Fail || r.Status == "" {
		t.Errorf("another directory's lock failed the check: %+v", r)
	}
	if r := m["invariants/runtime-dir"]; r.Status != preflight.Fail {
		t.Errorf("the --socket directory (0755) was not the one checked: %+v", r)
	}
}

// lucy preflight --check inspects each org container through the binding in the daemon's resources
// (LUCY-CRED-005): a token fails it, naming the variable and its kind, and it changes nothing.
func TestPreflightChecksBoundContainers(t *testing.T) {
	testenv.Isolate(t)
	fake := berthtest.Start(t, "acme")
	fake.SetRunning("acme", true)
	fake.SetInspection("acme", berthtest.Inspection{
		Environment: []berthtest.Var{{Name: "DEPLOY", Source: "org", Kind: "none"}, {Name: "GH_TOKEN", Source: "org", Kind: "github-token"}},
	})
	resources := t.TempDir()
	for name, doc := range map[string]string{
		"sandbox.yaml": "apiVersion: ai-sdlc.io/v1alpha1\nkind: AdapterBinding\nmetadata: { name: berth, namespace: acme }\n" +
			"spec: { interface: Sandbox, type: berth, version: 1.0.0, config: { socket: " + fake.Socket + " } }\n",
		"gateway.yaml": "apiVersion: ai-sdlc.io/v1alpha1\nkind: AdapterBinding\nmetadata: { name: gateway, namespace: acme }\n" +
			"spec:\n  interface: SecretStore\n  type: lucy-gateway\n  version: 1.0.0\n  config:\n    routes:\n" +
			"      - { name: deploy, upstream: \"https://forge.invalid\", credential: deploy, allow: [ { methods: [GET], path: /x } ] }\n",
		"runway.yaml": "apiVersion: lucy/v1alpha1\nkind: Runway\nmetadata: { name: web, namespace: acme }\nspec: { repository: acme/web }\n",
	} {
		if err := os.WriteFile(filepath.Join(resources, name), []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var out, errb bytes.Buffer
	code := runPreflight([]string{"--check", "--json", "--resources", resources}, &out, &errb)
	var rs []preflight.Result
	if err := json.Unmarshal(out.Bytes(), &rs); err != nil {
		t.Fatalf("%v: %s %s", err, out.String(), errb.String())
	}
	var got, checkouts []preflight.Result
	for _, r := range rs {
		switch r.Area {
		case "containers":
			got = append(got, r)
		case "checkouts":
			checkouts = append(checkouts, r)
		}
	}
	// The org's Runway has its own check: its repository is not registered with berth yet.
	if len(checkouts) != 1 || checkouts[0].ID != "acme/web" || checkouts[0].Status != preflight.Fail ||
		checkouts[0].Fix != "berth repo add acme github.com/acme/web --no-clone" {
		t.Errorf("checkouts: %+v", checkouts)
	}
	if code != 1 || len(got) != 1 || got[0].ID != "acme" || got[0].Status != preflight.Fail {
		t.Fatalf("code %d: %+v", code, got)
	}
	for _, want := range []string{"GH_TOKEN (github-token, credential-like name; org)", "DEPLOY (named in the gateway binding; org)"} {
		if !strings.Contains(got[0].Detail, want) {
			t.Errorf("detail %q does not say %q", got[0].Detail, want)
		}
	}
	if changes := fake.Changes(); len(changes) != 0 {
		t.Errorf("preflight changed berth: %+v", changes)
	}
}
