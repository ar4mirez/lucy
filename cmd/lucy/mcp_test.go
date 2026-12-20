package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

// The oracle is LUCY-VIEW-004 and the slice's decision: about nine tools in under 2k tokens of
// schema; answer, approve and cancel stay the owner's recorded actions, with the CLI's proposal-id and
// digest rule; no tool merges, pushes or touches config; untrusted text comes back escaped.

// mcpDaemon answers each API method with a canned result and records the calls.
type mcpDaemon struct {
	mu      sync.Mutex
	results map[string]any
	calls   []string
	params  map[string]json.RawMessage
}

func (d *mcpDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	d.mu.Lock()
	d.calls = append(d.calls, req.Method)
	d.params[req.Method] = req.Params
	result, ok := d.results[req.Method]
	d.mu.Unlock()
	if !ok {
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID,
			"error": map[string]any{"code": -32602, "message": "no canned result"}})
		return
	}
	b, _ := json.Marshal(result)
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": json.RawMessage(b)})
}

func mcpFixture(t *testing.T) (*mcpDaemon, *client.Client) {
	t.Helper()
	d := &mcpDaemon{params: map[string]json.RawMessage{}, results: map[string]any{
		api.MethodStatus:      api.Status{ServerVersion: "1.2.3", EventHead: 9},
		api.MethodFlights:     api.FlightList{Flights: []api.FlightInfo{{Org: "acme", Name: "f1", State: "flying", Goal: "fix it\x1b[2K"}}},
		api.MethodEvents:      api.EventsPage{},
		api.MethodQuestions:   api.QuestionsList{Questions: []api.Question{{Flight: "f1", Org: "acme", Question: "which account?\x1b]0;x\x07"}}},
		api.MethodAnswer:      api.AnswerResult{Flight: "f1", State: "flying"},
		api.MethodDecList:     api.CatalogList{},
		api.MethodApprove:     api.ApproveResult{Flight: "f1", State: "merging"},
		api.MethodCancel:      api.CancelResult{Flight: "f1", Org: "acme", Run: "f1#1", State: "grounded", Reason: "cancelled", By: "local/uid/1000", Stopped: true},
		api.MethodBenchReport: api.BenchReport{},
		api.MethodShReport:    api.ShadowReport{},
	}}
	dir, err := os.MkdirTemp("", "lm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: d, ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	c := client.New(sock, "lucy-mcp-test", "test")
	t.Cleanup(c.Close)
	return d, c
}

// session runs the server over requests, one per line, and returns its answers by id.
func session(t *testing.T, c *client.Client, reqs ...string) map[string]map[string]any {
	t.Helper()
	in := strings.NewReader(strings.Join(reqs, "\n") + "\n")
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- serveMCP(context.Background(), c, in, pw); _ = pw.Close() }()
	out := map[string]map[string]any{}
	sc := bufio.NewScanner(pr)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("not JSON: %s", sc.Text())
		}
		id, _ := json.Marshal(m["id"])
		out[string(id)] = m
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return out
}

func call(id int, tool, args string) string {
	return `{"jsonrpc":"2.0","id":` + itoa(id) + `,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `}}`
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// text is a tools/call answer's text and whether it is an error.
func text(t *testing.T, m map[string]any) (string, bool) {
	t.Helper()
	r, ok := m["result"].(map[string]any)
	if !ok {
		t.Fatalf("no result: %v", m)
	}
	c := r["content"].([]any)[0].(map[string]any)
	return c["text"].(string), r["isError"].(bool)
}

func TestMCPListsElevenSmallTools(t *testing.T) {
	_, c := mcpFixture(t)
	out := session(t, c,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/list"}`)
	init := out["1"]["result"].(map[string]any)
	if init["protocolVersion"] != "2025-03-26" || init["serverInfo"].(map[string]any)["name"] != "lucy" {
		t.Fatalf("initialize %v", init)
	}
	tools := out["2"]["result"].(map[string]any)["tools"].([]any)
	var names []string
	for _, x := range tools {
		names = append(names, x.(map[string]any)["name"].(string))
	}
	want := []string{"status", "flights", "events", "questions", "answer", "decisions", "approve", "cancel", "flight_new", "bench_report", "shadow_report"}
	if !slices.Equal(names, want) {
		t.Fatalf("tools %v", names)
	}
	// Under 2k tokens: at about four bytes a token, the listed schema stays under 8000 bytes.
	b, _ := json.Marshal(out["2"]["result"])
	if len(b) >= 8000 {
		t.Fatalf("the tools' schema is %d bytes", len(b))
	}
	if out["3"]["error"] == nil || len(out) != 3 {
		t.Fatalf("an unserved method or the notification: %v", out)
	}
}

func TestMCPToolsCallOnlyTheirReadOrOwnerMethods(t *testing.T) {
	d, c := mcpFixture(t)
	out := session(t, c,
		call(1, "status", `{}`), call(2, "flights", `{}`), call(3, "events", `{"run":"acme/f1#2","after":4}`),
		call(4, "questions", `{}`), call(5, "decisions", `{"all":true}`), call(6, "bench_report", `{"org":"acme"}`),
		call(7, "shadow_report", `{}`), call(8, "approve", `{"flight":"f1"}`), call(9, "answer", `{"flight":"f1","answer":"staging"}`),
		call(10, "merge", `{"flight":"f1"}`), call(11, "approve", `{"flight":"f1","force":true}`),
		call(12, "flights", `{"org":"acme"}`), call(13, "approve", `{"flight":"f1","proposal":"p7.x"}`),
		call(14, "status", `{"flight":"f1"}`), call(15, "cancel", `{"org":"acme","flight":"f1","run_number":1}`),
		call(16, "cancel", `{"flight":"f1","run":"1"}`))
	allowed := []string{api.MethodStatus, api.MethodFlights, api.MethodEvents, api.MethodQuestions, api.MethodAnswer, api.MethodDecList,
		api.MethodApprove, api.MethodCancel, api.MethodBenchReport, api.MethodShReport}
	d.mu.Lock()
	calls := slices.Clone(d.calls)
	d.mu.Unlock()
	if len(calls) != 10 {
		t.Fatalf("calls %v", calls)
	}
	for _, m := range calls {
		if !slices.Contains(allowed, m) {
			t.Fatalf("a tool called %s", m)
		}
	}
	if out["10"]["error"] == nil {
		t.Fatalf("an unknown tool: %v", out["10"])
	}
	if txt, isErr := text(t, out["15"]); isErr || !strings.Contains(txt, "cancelled: acme/f1") || !strings.Contains(txt, "state: grounded") {
		t.Fatalf("cancel: %q", txt)
	}
	var cp api.CancelParams
	_ = json.Unmarshal(d.params[api.MethodCancel], &cp)
	if cp != (api.CancelParams{Org: "acme", Flight: "f1", Run: 1}) {
		t.Fatalf("cancel params %+v", cp)
	}
	for _, id := range []string{"11", "12", "13", "14", "16"} {
		if txt, isErr := text(t, out[id]); !isErr || !strings.Contains(txt, "schema") {
			t.Fatalf("call %s: an argument the tool does not take: %q", id, txt)
		}
	}
	// Untrusted text comes back escaped.
	if txt, _ := text(t, out["2"]); !strings.Contains(txt, `fix it\u001B[2K`) || strings.Contains(txt, "\x1b") {
		t.Fatalf("flights %q", txt)
	}
	if txt, _ := text(t, out["4"]); !strings.Contains(txt, `which account?\u001B]0;x\u0007`) || strings.Contains(txt, "\x1b") {
		t.Fatalf("questions %q", txt)
	}
	var ev api.EventsParams
	_ = json.Unmarshal(d.params[api.MethodEvents], &ev)
	if ev.Run != "acme/f1#2" || ev.AfterSeq != 4 {
		t.Fatalf("events params %+v", ev)
	}
}

func TestMCPAnswerKeepsTheCLIsRules(t *testing.T) {
	d, c := mcpFixture(t)
	out := session(t, c,
		call(1, "answer", `{"flight":"f1","proposal":"p7.0123456789abcdef"}`),
		call(2, "answer", `{"flight":"f1","proposal":"p7"}`),
		call(3, "answer", `{"flight":"f1","answer":"x","proposal":"p7.0123456789abcdef"}`),
		call(4, "answer", `{"flight":"f1"}`))
	if txt, isErr := text(t, out["1"]); isErr || !strings.Contains(txt, "answered: f1") {
		t.Fatalf("an accepted proposal: %q", txt)
	}
	var p api.AnswerParams
	_ = json.Unmarshal(d.params[api.MethodAnswer], &p)
	if p != (api.AnswerParams{Flight: "f1", AcceptProposal: "p7", QuestionSHA256: "0123456789abcdef"}) {
		t.Fatalf("answer params %+v", p)
	}
	for _, id := range []string{"2", "3", "4"} {
		if _, isErr := text(t, out[id]); !isErr {
			t.Fatalf("answer %s was not refused: %v", id, out[id])
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if n := strings.Count(strings.Join(d.calls, " "), api.MethodAnswer); n != 1 {
		t.Fatalf("questions.answer called %d times", n)
	}
}

// flight_new calls flights.new with the CLI's fields, prints what lucy flight new prints, and is
// an error when the daemon refused the Flight.
func TestMCPFlightNewWritesAsTheCLIDoes(t *testing.T) {
	d, c := mcpFixture(t)
	d.mu.Lock()
	d.results[api.MethodFlightNew] = api.FlightNewResult{Org: "acme", Flight: "issue-7", File: "acme/flights/issue-7.yaml", Posture: "green", Inherits: true,
		Written: true, By: "local/uid/1000", Reload: &api.ReloadResult{Applied: true}}
	d.mu.Unlock()
	out := session(t, c,
		call(1, "flight_new", `{"org":"acme","runway":"web","from_issue":7,"closes":[7,9],"class":"web-fix","autonomy":"owner","shape":"ship","delivery":"pull-request","goal":"g","acceptance":"a","name":"n","dry_run":false}`),
		call(2, "flight_new", `{"org":"acme","runway":"web","force":true}`))
	txt, isErr := text(t, out["1"])
	if isErr || !strings.Contains(txt, "flight: acme/issue-7") || !strings.Contains(txt, "written: yes") || !strings.Contains(txt, "by: local/uid/1000") ||
		!strings.Contains(txt, "posture: green (its Runway's)") || !strings.Contains(txt, "reload: applied") {
		t.Fatalf("flight_new: %q", txt)
	}
	var p api.FlightNewParams
	_ = json.Unmarshal(d.params[api.MethodFlightNew], &p)
	want := api.FlightNewParams{Org: "acme", Runway: "web", FromIssue: 7, Closes: []int{7, 9}, Class: "web-fix", Autonomy: "owner", Shape: "ship",
		Delivery: "pull-request", Goal: "g", Acceptance: "a", Name: "n"}
	if !reflect.DeepEqual(p, want) {
		t.Fatalf("params %+v", p)
	}
	if txt, isErr := text(t, out["2"]); !isErr || !strings.Contains(txt, "schema") {
		t.Fatalf("an argument the tool does not take: %q", txt)
	}
	d.mu.Lock()
	d.results[api.MethodFlightNew] = api.FlightNewResult{Org: "acme", Flight: "n", Refused: []string{"name \"n\": taken\x1b[2K"}}
	d.mu.Unlock()
	out = session(t, c, call(3, "flight_new", `{"org":"acme","runway":"web","name":"n","dry_run":true}`))
	if txt, isErr := text(t, out["3"]); !isErr || !strings.Contains(txt, "refused[1]:") || !strings.Contains(txt, `taken\u001B[2K`) || !strings.Contains(txt, "nothing was written") {
		t.Fatalf("a refusal: %q", txt)
	}
}
