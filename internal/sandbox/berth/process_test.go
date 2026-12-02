package berth_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth/berthtest"
)

// berth#216's operations (D16), checked against berth's documented schemas as the org operations are:
// every answer of the fake fits its response schema, and every request the client sends fits its
// request schema.
func TestFakeProcessAnswersFitBerthSchemas(t *testing.T) {
	f := berthtest.Start(t, "acme")
	f.SetRunning("acme", true)
	f.AddMount("acme", "lucy", "/run/lucy-runs/acme/lucy.sock", "/run/berth-mounts/lucy/lucy.sock", true)
	f.PinTool("acme", "lucy", "github:ar4mirez/lucy", "0.16.0", true)
	errSchema := schema(t, "/components/schemas/Error")
	for _, c := range []struct {
		method, path, body, docPath string
		status                      int
	}{
		{"POST", "/v1/orgs/acme/processes/pilot-1", `{"argv":["lucy","pilot-io"],"env":{"A":"b"},"placement":true,"restart":"never","stop_grace_seconds":30}`, "/v1/orgs/{org}/processes/{name}", 200},
		{"GET", "/v1/orgs/acme/processes/pilot-1", "", "/v1/orgs/{org}/processes/{name}", 200},
		{"POST", "/v1/orgs/acme/processes/pilot-1", `{"argv":["x"]}`, "", 409},
		{"DELETE", "/v1/orgs/acme/processes/pilot-1", "", "/v1/orgs/{org}/processes/{name}", 200},
		{"GET", "/v1/orgs/acme/processes/pilot-1", "", "", 404},
		{"POST", "/v1/orgs/acme/processes/Bad_Name", `{"argv":["x"]}`, "", 400},
		{"POST", "/v1/orgs/acme/processes/p", `{"argv":["x"],"shell":"sh"}`, "", 400},
		{"GET", "/v1/orgs/acme/mounts", "", "/v1/orgs/{org}/mounts", 200},
		{"GET", "/v1/orgs/acme/tools", "", "/v1/orgs/{org}/tools", 200},
		{"GET", "/v1/placement/keys", "", "/v1/placement/keys", 200},
		{"GET", "/v1/orgs/nope/mounts", "", "", 404},
	} {
		status, raw := get(t, f.Socket, c.method, c.path, c.body)
		if status != c.status {
			t.Errorf("%s %s: status %d, want %d: %s", c.method, c.path, status, c.status, raw)
			continue
		}
		if c.status == 200 {
			validate(t, schema(t, response(c.docPath, strings.ToLower(c.method), "200")), c.method+" "+c.path, raw)
		} else {
			validate(t, errSchema, c.method+" "+c.path, raw)
		}
	}
}

func TestProcessesThroughTheClient(t *testing.T) {
	f := berthtest.Start(t, "acme")
	c := client(t, f)
	ctx := context.Background()
	spec := sandbox.ProcessSpec{Argv: []string{"lucy", "pilot-io", "--socket", "/run/berth-mounts/lucy/r.io"}, Cwd: "/workspace",
		Env: map[string]string{"LUCY_RUN": "f1#1"}, Placement: true, StopGrace: 10 * time.Second}
	if _, err := c.StartProcess(ctx, "acme", "pilot-f1-1", spec); !errors.Is(err, sandbox.ErrState) {
		t.Fatalf("a start in a stopped org: %v, want ErrState", err)
	}
	f.SetRunning("acme", true)
	p, err := c.StartProcess(ctx, "acme", "pilot-f1-1", spec)
	if err != nil || p.State != "running" || p.PID == 0 || p.Exited || p.StartedAt.IsZero() || !f.Placement("acme", "pilot-f1-1") {
		t.Fatalf("started %+v, %v", p, err)
	}
	ch := f.Changes()
	validate(t, schema(t, requestBody("/v1/orgs/{org}/processes/{name}")), "the start's body", []byte(ch[len(ch)-1].Body))
	if !strings.Contains(ch[len(ch)-1].Body, `"restart":"never"`) {
		t.Errorf("a Pilot's process is never restarted: %s", ch[len(ch)-1].Body)
	}
	f.Exit("acme", "pilot-f1-1", 3)
	if p, err := c.Process(ctx, "acme", "pilot-f1-1"); err != nil || !p.Exited || p.ExitCode != 3 || p.PID != 0 {
		t.Fatalf("exited %+v, %v", p, err)
	}
	if _, err := c.StopProcess(ctx, "acme", "pilot-f1-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Process(ctx, "acme", "pilot-f1-1"); !errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("a stopped process: %v, want ErrNotFound", err)
	}
	for _, bad := range []string{"", "Pilot", "-x", strings.Repeat("a", 33), "a/b"} {
		if _, err := c.Process(ctx, "acme", bad); err == nil {
			t.Errorf("process name %q was asked for", bad)
		}
	}
	if _, err := c.StartProcess(ctx, "acme", "p", sandbox.ProcessSpec{}); err == nil {
		t.Error("a process with no command was started")
	}
	f.AddMount("acme", "lucy", "/run/lucy-runs/acme/lucy.sock", "/run/berth-mounts/lucy/lucy.sock", false)
	f.PinTool("acme", "lucy", "github:ar4mirez/lucy", "0.16.0", true)
	ms, pending, err := c.Mounts(ctx, "acme")
	if err != nil || len(ms) != 1 || ms[0].Applied || !pending || ms[0].Target != "/run/berth-mounts/lucy/lucy.sock" {
		t.Fatalf("mounts %+v %v %v", ms, pending, err)
	}
	ts, err := c.Tools(ctx, "acme")
	if err != nil || len(ts) != 1 || ts[0].Version != "0.16.0" || !ts[0].Installed {
		t.Fatalf("tools %+v %v", ts, err)
	}
	st, err := c.Status(ctx, "acme")
	if err != nil || st.StartedAt != berthtest.StartedAt {
		t.Fatalf("status %+v %v; want the container's start", st, err)
	}
}

// A placement token berth signed verifies with berth's published keys and places the process in
// the org's running container; a forged, expired, misplaced or stale one does not (berth's decision
// 216 is the oracle for the format).
func TestPlacementTokens(t *testing.T) {
	f := berthtest.Start(t, "acme", "globex")
	f.SetRunning("acme", true)
	c := client(t, f)
	ctx := context.Background()
	keys, err := c.PlacementKeys(ctx)
	if err != nil || len(keys) != 1 || keys[0].ID != berthtest.KeyID {
		t.Fatalf("keys %+v %v", keys, err)
	}
	st, err := c.Status(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	good := berthtest.PlacementToken("acme", "pilot-f1-1", now, nil)
	claims, err := sandbox.VerifyPlacement(good, keys, now)
	if err != nil || sandbox.CheckPlacement(claims, "acme", "pilot-f1-1", st) != nil {
		t.Fatalf("a good token: %+v %v %v", claims, err, sandbox.CheckPlacement(claims, "acme", "pilot-f1-1", st))
	}
	parts := strings.Split(good, ".")
	for name, tok := range map[string]string{
		"a changed claim": parts[0] + "." + strings.Split(berthtest.PlacementToken("globex", "pilot-f1-1", now, nil), ".")[1] + "." + parts[2],
		"no signature":    parts[0] + "." + parts[1] + ".",
		"not a JWS":       "abc",
		"expired":         berthtest.PlacementToken("acme", "pilot-f1-1", now.Add(-20*time.Minute), nil),
		"from the future": berthtest.PlacementToken("acme", "pilot-f1-1", now.Add(10*time.Minute), nil),
		"too long": berthtest.PlacementToken("acme", "pilot-f1-1", now, func(m map[string]any) {
			m["exp"] = now.Add(2 * time.Hour).Unix()
		}),
		"another issuer": berthtest.PlacementToken("acme", "pilot-f1-1", now, func(m map[string]any) { m["iss"] = "elsewhere" }),
	} {
		if _, err := sandbox.VerifyPlacement(tok, keys, now); !errors.Is(err, sandbox.ErrPlacement) {
			t.Errorf("%s: %v, want ErrPlacement", name, err)
		}
	}
	if _, err := sandbox.VerifyPlacement(good, nil, now); !errors.Is(err, sandbox.ErrPlacement) {
		t.Error("a token verified with no keys")
	}
	retired := []sandbox.PlacementKey{{ID: keys[0].ID, PublicKey: keys[0].PublicKey, NotAfter: now.Add(-time.Minute)}}
	if _, err := sandbox.VerifyPlacement(good, retired, now); !errors.Is(err, sandbox.ErrPlacement) {
		t.Error("a token verified with a key past its not_after")
	}
	for name, c := range map[string]struct {
		claims  sandbox.PlacementClaims
		org     string
		process string
		st      sandbox.Status
	}{
		"another org":           {claims, "globex", "pilot-f1-1", st},
		"another process":       {claims, "acme", "pilot-f2-1", st},
		"a stopped container":   {claims, "acme", "pilot-f1-1", sandbox.Status{Org: "acme"}},
		"a recreated container": {claims, "acme", "pilot-f1-1", sandbox.Status{Org: "acme", Running: true, StartedAt: "2026-12-02T10:00:00Z"}},
	} {
		if err := sandbox.CheckPlacement(c.claims, c.org, c.process, c.st); !errors.Is(err, sandbox.ErrPlacement) {
			t.Errorf("%s: %v, want ErrPlacement", name, err)
		}
	}
}
