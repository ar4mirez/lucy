package telemetry_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/harness"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
	"github.com/ar4mirez/lucy/internal/review"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/telemetry"
	"github.com/ar4mirez/lucy/internal/tower"
)

// The oracle is LUCY-OPS-004's traces as decided: lucy's own OTLP/JSON, off unless turned on,
// written to 0600 files kept seven days and sent only to a loopback or tailnet collector; a span
// per flight, Pilot session, run, check stage and review, carrying ids, names, timings and states
// only. The OTLP/JSON shapes follow the OpenTelemetry protocol's JSON encoding: hex trace and span
// ids of 32 and 16 digits, nanosecond times as strings, status code 1 (ok) or 2 (error).

var ctx = context.Background()

// Text that must never reach a span.
const goal, pilotReason, runReason, finding, checkTail = "GOAL-TEXT-x1", "PILOT-REASON-x2", "RUN-REASON-x3", "FINDING-TEXT-x4", "CHECK-TAIL-x5"

func store(t *testing.T, clock *time.Time) *eventstore.Store {
	t.Helper()
	reg, err := eventstore.NewRegistry(append(append(append(tower.Payloads(), runner.Payloads()...), check.Payloads()...), review.Payloads()...)...)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	s, err := eventstore.Open(ctx, filepath.Join(dir, "lucy", "lucy.db"), eventstore.Options{Registry: reg, SnapshotDir: filepath.Join(dir, "state"),
		Now: func() time.Time { return *clock }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func appendAt(t *testing.T, s *eventstore.Store, clock *time.Time, at time.Time, stream string, p eventstore.Payload) {
	t.Helper()
	*clock = at
	if _, err := s.Append(ctx, stream, eventstore.AnyVersion, "daemon", p); err != nil {
		t.Fatal(err)
	}
}

type otlp struct {
	ResourceSpans []struct {
		ScopeSpans []struct {
			Spans []struct {
				TraceID, SpanID, ParentSpanID, Name string
				StartTimeUnixNano, EndTimeUnixNano  string
				Attributes                          []struct {
					Key   string
					Value map[string]any
				}
				Status struct{ Code int }
			}
		}
	}
}

func TestTraces(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	clock := t0
	s := store(t, &clock)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	appendAt(t, s, &clock, at(0), "task/acme/f1", tower.Dispatched{Org: "acme", Project: "web", Goal: goal})
	appendAt(t, s, &clock, at(1), "task/acme/f1", tower.PilotStarted{Session: "s1", Generation: 1})
	appendAt(t, s, &clock, at(5), "run/acme/f1#1", runner.Queued{Org: "acme", Project: "web", Flight: "f1", Generation: 1, Goal: goal})
	appendAt(t, s, &clock, at(9), "check/acme", check.Ran{Runway: "web", Result: check.Result{Stage: "test", Enforcement: check.Hard,
		Outcome: check.Pass, Tail: checkTail, Duration: 90 * time.Second, Tree: "tree1", Key: "k1"}})
	appendAt(t, s, &clock, at(10), "review/acme", review.Completed{Run: "f1#1", Commit: strings.Repeat("a", 40), Family: "openai",
		Findings: []review.Finding{{Severity: "blocker", Title: finding}}, Blockers: 1, Tokens: 350})
	appendAt(t, s, &clock, at(11), "run/acme/f1#1", runner.Finished{Outcome: runner.OutcomeFailed, Reason: runReason})
	appendAt(t, s, &clock, at(12), "task/acme/f1", tower.PilotExited{Session: "s1", Generation: 1, Exit: tower.ExitFailed, Reason: pilotReason})
	appendAt(t, s, &clock, at(20), "task/acme/f1", tower.Grounded{Reason: tower.GroundPilotFailed, Detail: pilotReason})
	appendAt(t, s, &clock, at(0), "task/acme/f2", tower.Dispatched{Org: "acme", Project: "web", Goal: goal})
	appendAt(t, s, &clock, at(30), "task/acme/f2", tower.Takeoff{PR: 2})

	var got []byte
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/traces" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("the collector got %s %s", r.URL.Path, r.Header.Get("Content-Type"))
		}
		got, _ = io.ReadAll(r.Body)
	}))
	defer collector.Close()
	dir := filepath.Join(t.TempDir(), "traces")
	x := &telemetry.Exporter{Store: s, Dir: dir, Collector: strings.TrimPrefix(collector.URL, "http://"), Version: "1.2.3",
		Now: func() time.Time { return t0 }}
	lease, err := s.Claim(ctx, telemetry.Consumer)
	if err != nil {
		t.Fatal(err)
	}
	n, err := x.Step(ctx, &lease)
	if err != nil || n != 6 {
		t.Fatalf("Step wrote %d spans, %v; want flight f1, its session, its run, the stage, the review, flight f2", n, err)
	}
	file := filepath.Join(dir, "traces-2026-12-02.jsonl")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]os.FileMode{dir: 0o700, file: 0o600} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v", p, fi, err)
		}
	}
	if strings.TrimSpace(string(got)) != strings.TrimSpace(string(raw)) {
		t.Errorf("the collector got %q, the file holds %q", got, raw)
	}
	for _, secret := range []string{goal, pilotReason, runReason, finding, checkTail} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("a span carries %q", secret)
		}
	}
	var req otlp
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &req); err != nil {
		t.Fatal(err)
	}
	spans := map[string]map[string]any{}
	ids := map[string][3]string{}
	for _, sp := range req.ResourceSpans[0].ScopeSpans[0].Spans {
		if len(sp.TraceID) != 32 || len(sp.SpanID) != 16 || sp.ParentSpanID != "" && len(sp.ParentSpanID) != 16 {
			t.Errorf("%s: ids %q %q %q", sp.Name, sp.TraceID, sp.SpanID, sp.ParentSpanID)
		}
		a := map[string]any{"status": sp.Status.Code, "start": sp.StartTimeUnixNano, "end": sp.EndTimeUnixNano}
		for _, kv := range sp.Attributes {
			for _, v := range kv.Value {
				a[kv.Key] = v
			}
		}
		key := sp.Name
		if f, ok := a["lucy.flight"]; ok && sp.Name == "flight" {
			key += " " + f.(string)
		}
		spans[key], ids[key] = a, [3]string{sp.TraceID, sp.SpanID, sp.ParentSpanID}
	}
	ns := func(m int) string {
		return strings.TrimSpace(func() string { b, _ := json.Marshal(at(m).UnixNano()); return string(b) }())
	}
	for key, want := range map[string]map[string]any{
		"flight f1":     {"lucy.outcome": "grounded", "lucy.reason": tower.GroundPilotFailed, "status": 2, "start": ns(0), "end": ns(20)},
		"flight f2":     {"lucy.outcome": "takeoff", "status": 1, "start": ns(0), "end": ns(30)},
		"pilot session": {"lucy.session": "s1", "lucy.exit": tower.ExitFailed, "lucy.generation": "1", "status": 2, "start": ns(1), "end": ns(12)},
		"run":           {"lucy.run": "f1#1", "lucy.outcome": string(runner.OutcomeFailed), "status": 2, "start": ns(5), "end": ns(11)},
		"check test":    {"lucy.stage": "test", "lucy.outcome": check.Pass, "status": 1, "end": ns(9)},
		"review":        {"lucy.run": "f1#1", "lucy.blockers": "1", "status": 2, "start": ns(10), "end": ns(10)},
	} {
		a, ok := spans[key]
		if !ok {
			t.Errorf("no %s span", key)
			continue
		}
		for k, v := range want {
			if a[k] != v && !(k == "status" && a[k] == v) {
				if f, ok := a[k].(int); !ok || f != v {
					t.Errorf("%s %s = %v, want %v", key, k, a[k], v)
				}
			}
		}
	}
	// The stage started its duration before it ended.
	if spans["check test"]["start"] != strings.Trim(func() string { b, _ := json.Marshal(at(9).Add(-90 * time.Second).UnixNano()); return string(b) }(), `"`) {
		t.Errorf("the stage's start: %v", spans["check test"]["start"])
	}
	// f1's session, run and review hang under its flight, in its trace.
	f1 := ids["flight f1"]
	if ids["pilot session"][0] != f1[0] || ids["pilot session"][2] != f1[1] || ids["run"][0] != f1[0] || ids["run"][2] != f1[1] ||
		ids["review"][0] != f1[0] || ids["review"][2] != ids["run"][1] || ids["flight f2"][0] == f1[0] {
		t.Errorf("trace tree: %v", ids)
	}
	// Exported once: the next step writes nothing.
	if n, err := x.Step(ctx, &lease); err != nil || n != 0 {
		t.Fatalf("a second step wrote %d, %v", n, err)
	}
}

func TestACollectorDownStillWritesTheFile(t *testing.T) {
	clock := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	s := store(t, &clock)
	appendAt(t, s, &clock, clock, "task/acme/f1", tower.Dispatched{Org: "acme", Project: "web"})
	appendAt(t, s, &clock, clock.Add(time.Minute), "task/acme/f1", tower.Takeoff{PR: 1})
	srv := httptest.NewServer(http.NotFoundHandler())
	addr := strings.TrimPrefix(srv.URL, "http://")
	srv.Close() // nothing listens there now
	dir := t.TempDir()
	x := &telemetry.Exporter{Store: s, Dir: dir, Collector: addr, Now: func() time.Time { return clock }}
	lease, _ := s.Claim(ctx, telemetry.Consumer)
	if n, err := x.Step(ctx, &lease); err != nil || n != 1 {
		t.Fatalf("%d, %v", n, err)
	}
	f, err := os.Open(filepath.Join(dir, "traces-2026-12-02.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	lines := 0
	for sc := bufio.NewScanner(f); sc.Scan(); {
		lines++
	}
	if lines != 1 {
		t.Fatalf("%d lines", lines)
	}
}

func TestOldTraceFilesArePruned(t *testing.T) {
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	clock := now
	s := store(t, &clock)
	appendAt(t, s, &clock, now, "task/acme/f1", tower.Dispatched{Org: "acme", Project: "web"})
	appendAt(t, s, &clock, now, "task/acme/f1", tower.Takeoff{PR: 1})
	dir := t.TempDir()
	for _, n := range []string{"traces-2026-12-01.jsonl", "traces-2026-12-13.jsonl", "traces-2026-12-14.jsonl", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	x := &telemetry.Exporter{Store: s, Dir: dir, Home: t.TempDir(), Now: func() time.Time { return now }}
	lease, _ := s.Claim(ctx, telemetry.Consumer)
	if _, err := x.Step(ctx, &lease); err != nil {
		t.Fatal(err)
	}
	for n, want := range map[string]bool{"traces-2026-12-01.jsonl": false, "traces-2026-12-13.jsonl": false, "traces-2026-12-14.jsonl": true,
		"notes.txt": true, "traces-2026-12-20.jsonl": true} {
		if _, err := os.Stat(filepath.Join(dir, n)); (err == nil) != want {
			t.Errorf("%s kept %v, want %v", n, err == nil, want)
		}
	}
}

// oneFlight is a store holding one flight that took off, so a step has one span to export.
func oneFlight(t *testing.T, clock *time.Time) *eventstore.Store {
	t.Helper()
	s := store(t, clock)
	appendAt(t, s, clock, *clock, "task/acme/f1", tower.Dispatched{Org: "acme", Project: "web"})
	appendAt(t, s, clock, clock.Add(time.Minute), "task/acme/f1", tower.Takeoff{PR: 1})
	return s
}

func traceLines(t *testing.T, file string) int {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(raw), "\n")
}

func TestARedirectIsNotFollowed(t *testing.T) {
	clock := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	s := oneFlight(t, &clock)
	elsewhere := 0
	outside := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere++ }))
	defer outside.Close()
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, outside.URL+"/v1/traces", http.StatusTemporaryRedirect)
	}))
	defer collector.Close()
	dir := t.TempDir()
	x := &telemetry.Exporter{Store: s, Dir: dir, Collector: strings.TrimPrefix(collector.URL, "http://"), Now: func() time.Time { return clock }}
	lease, _ := s.Claim(ctx, telemetry.Consumer)
	if n, err := x.Step(ctx, &lease); err != nil || n != 1 {
		t.Fatalf("%d, %v", n, err)
	}
	if elsewhere != 0 {
		t.Errorf("the redirect target was sent the traces %d times", elsewhere)
	}
	if n := traceLines(t, filepath.Join(dir, "traces-2026-12-02.jsonl")); n != 1 {
		t.Errorf("%d lines in the file", n)
	}
}

// The environment's proxy is read once per process, so the step runs in a child started with
// HTTP_PROXY already set, against a tailnet collector address a proxy would otherwise carry.
func TestTheEnvironmentProxyIsNotUsed(t *testing.T) {
	if os.Getenv("LUCY_TELEMETRY_PROXY_CHILD") == "1" {
		clock := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
		s := oneFlight(t, &clock)
		x := &telemetry.Exporter{Store: s, Dir: t.TempDir(), Collector: "100.64.0.1:4318", Now: func() time.Time { return clock }}
		lease, _ := s.Claim(ctx, telemetry.Consumer)
		c, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		_, _ = x.Step(c, &lease) // the unreachable collector times the step out; only the proxy matters
		return
	}
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { proxied.Add(1) }))
	defer proxy.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestTheEnvironmentProxyIsNotUsed$", "-test.count=1")
	cmd.Env = append(os.Environ(), "LUCY_TELEMETRY_PROXY_CHILD=1", "HTTP_PROXY="+proxy.URL, "http_proxy="+proxy.URL,
		"HTTPS_PROXY="+proxy.URL, "https_proxy="+proxy.URL, "NO_PROXY=", "no_proxy=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if n := proxied.Load(); n != 0 {
		t.Errorf("the environment's proxy was sent %d batches", n)
	}
}

func TestOneDefaultClientForEverySend(t *testing.T) {
	x := &telemetry.Exporter{}
	if a, b := x.DefaultClient(), x.DefaultClient(); a == nil || a != b {
		t.Errorf("two sends got clients %p and %p", a, b)
	}
	own := &http.Client{}
	if c := (&telemetry.Exporter{Client: own}).DefaultClient(); c != own {
		t.Errorf("an injected client was replaced")
	}
}

func TestAnIdleStepStillPrunes(t *testing.T) {
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	clock := now
	s := store(t, &clock)
	dir := t.TempDir()
	old := filepath.Join(dir, "traces-2026-12-01.jsonl")
	if err := os.WriteFile(old, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	x := &telemetry.Exporter{Store: s, Dir: dir, Home: t.TempDir(), Now: func() time.Time { return now }}
	lease, _ := s.Claim(ctx, telemetry.Consumer)
	if n, err := x.Step(ctx, &lease); err != nil || n != 0 {
		t.Fatalf("%d, %v", n, err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("an old file was kept by a step with no events: %v", err)
	}
}

func TestAStepBeforeTheDirectoryExistsWarnsNothing(t *testing.T) {
	clock := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	s := store(t, &clock)
	appendAt(t, s, &clock, clock, "task/acme/f1", tower.Dispatched{Org: "acme", Project: "web"}) // a flight still flying: no span
	var logs strings.Builder
	dir := filepath.Join(t.TempDir(), "traces")
	x := &telemetry.Exporter{Store: s, Dir: dir, Home: t.TempDir(), Now: func() time.Time { return clock },
		Log: slog.New(slog.NewTextHandler(&logs, nil))}
	lease, _ := s.Claim(ctx, telemetry.Consumer)
	if n, err := x.Step(ctx, &lease); err != nil || n != 0 {
		t.Fatalf("%d, %v", n, err)
	}
	if logs.Len() != 0 {
		t.Errorf("a step before traces/ exists logged: %s", logs.String())
	}
}

func TestCollectorAddresses(t *testing.T) {
	for _, ok := range []string{"", "127.0.0.1:4318", "[::1]:4318", "100.101.102.103:4318"} {
		if err := telemetry.CheckCollector(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"0.0.0.0:4318", "192.168.1.5:4318", "collector.example:4318", "8.8.8.8:4318", "127.0.0.1"} {
		if err := telemetry.CheckCollector(bad); err == nil {
			t.Errorf("%q was allowed", bad)
		}
	}
}

// A collector is a literal IP: every hostname is refused before any lookup, even one that resolves
// to loopback, so no DNS answer can point the traces elsewhere; and a LAN address written as IPv6
// is refused like its IPv4 form.
func TestACollectorIsNeverAHostname(t *testing.T) {
	for _, bad := range []string{
		"localhost:4318",            // resolves to loopback through the hosts file
		"localhost.:4318",           // the same, fully qualified
		"127.0.0.1.nip.io:4318",     // a public name whose DNS answer is 127.0.0.1
		"lucy-collector:4318",       // a single-label name
		"nothing.invalid:4318",      // a name no resolver answers: refused the same way, not by a lookup
		"[fd00::5]:4318",            // a unique local (LAN) IPv6 address
		"[fe80::1]:4318",            // a link-local IPv6 address
		"[::ffff:192.168.1.5]:4318", // a LAN IPv4 address mapped into IPv6
	} {
		err := telemetry.CheckCollector(bad)
		if err == nil {
			t.Errorf("%q was allowed", bad)
			continue
		}
		if strings.Contains(err.Error(), "lookup") || strings.Contains(err.Error(), "no such host") {
			t.Errorf("%q was looked up: %v", bad, err)
		}
	}
}

func TestRoutedLeaseAddsThePilotSettingToTheTrace(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	s := store(t, &now)
	run := runner.Stream("acme", "f1#1")
	appendAt(t, s, &now, now, run, runner.Queued{Org: "acme", Project: "web", Flight: "f1", Generation: 1})
	leased, err := s.Append(t.Context(), run, eventstore.AnyVersion, "runner/fixture",
		runner.Leased{Policy: resourcepolicy.LeasePolicy{Routing: resourcepolicy.RouteDecision{
			Class: "docs", Reason: "proof_missing",
			Setting: harness.Selection{Harness: "claude-code", Version: "2.1.332", Model: "claude-opus-4-6", Effort: "high"},
		}}})
	if err != nil {
		t.Fatal(err)
	}
	spans, err := telemetry.FromEvent(t.Context(), s, leased[0])
	if err != nil || len(spans) != 1 || spans[0].Attrs["lucy.model"] != "claude-opus-4-6" ||
		spans[0].Attrs["lucy.effort"] != "high" || spans[0].Attrs["lucy.routing_reason"] != "proof_missing" {
		t.Fatalf("span: %+v, %v", spans, err)
	}
}
