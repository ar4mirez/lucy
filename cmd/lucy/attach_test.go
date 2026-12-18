package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
)

// The oracle is LUCY-VIEW-001 and D5: lucy attach shows a run's session live in any terminal,
// detaches without touching it, prints what the run streamed escaped, and sends a typed line only
// as the answer to an open question, through the same call as lucy answer.

// fakeDaemon answers attach.read from a script of pages, by after_seq, and records answers.
type fakeDaemon struct {
	mu       sync.Mutex
	pages    map[int64]api.AttachPage
	answered chan api.AnswerParams
	answers  []api.AnswerParams
	calls    []string
	runs     []string      // the run each attach.read named
	hold     chan struct{} // when set, the page after an answer waits for it to close
}

func (d *fakeDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
	d.mu.Unlock()
	var result any
	switch req.Method {
	case api.MethodAttach:
		var p api.AttachParams
		_ = json.Unmarshal(req.Params, &p)
		d.mu.Lock()
		d.runs = append(d.runs, p.Run)
		page, ok := d.pages[p.AfterSeq]
		d.mu.Unlock()
		if !ok { // nothing new: wait for an answer, or the request to end
			select {
			case a := <-d.answered:
				d.answered <- a
				if d.hold != nil {
					select {
					case <-d.hold:
					case <-r.Context().Done():
						return
					}
				}
				page = api.AttachPage{Run: p.Run, Flight: "f1", State: "leased", Next: p.AfterSeq + 1,
					Events: []api.AttachEvent{{Seq: p.AfterSeq + 1, Kind: "lucy", Text: "the owner answered the question"}}}
			case <-r.Context().Done():
				return
			}
		}
		result = page
	case api.MethodAnswer:
		var p api.AnswerParams
		_ = json.Unmarshal(req.Params, &p)
		d.mu.Lock()
		d.answers = append(d.answers, p)
		d.mu.Unlock()
		select {
		case d.answered <- p:
		default:
		}
		result = api.AnswerResult{Flight: p.Flight, State: "flying"}
	default:
		result = map[string]any{}
	}
	b, _ := json.Marshal(result)
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": json.RawMessage(b)})
}

func serveFake(t *testing.T, d *fakeDaemon) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "la")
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
	return sock
}

var at = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func TestAttachAnswersAnOpenQuestionAndEndsWithTheRun(t *testing.T) {
	d := &fakeDaemon{answered: make(chan api.AnswerParams, 1), hold: make(chan struct{}), pages: map[int64]api.AttachPage{
		0: {Run: "acme/f1#1", Flight: "f1", State: "leased", Asking: true, Question: "which account?\x1b[2K", Next: 2, Events: []api.AttachEvent{
			{Seq: 1, Time: at, Kind: "output", Text: "reading the repo\x1b]0;owned\x07"},
			{Seq: 2, Time: at, Kind: "asking", Text: "which account?\x1b[2K"}}},
		3: {Run: "acme/f1#1", Flight: "f1", State: "done", Final: true, Next: 4, Events: []api.AttachEvent{
			{Seq: 4, Time: at, Kind: "lucy", Text: "the run finished: done"}}},
	}}
	sock := serveFake(t, d)
	stdinR, stdinW := io.Pipe()
	var out, errb lockedBuffer
	done := make(chan int, 1)
	go func() {
		done <- attach(context.Background(), []string{"--socket", sock, "--input", "acme/f1#1"}, stdinR, &out, &errb)
	}()
	// Wait for the question; a line longer than an answer may be is not sent, and input goes on.
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(out.String(), "answer: type it") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	_, _ = io.WriteString(stdinW, strings.Repeat("y", 5000)+"\n")
	for !strings.Contains(out.String(), "not sent: an answer is at most 4096 bytes") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	// Then a blank line, and an answer of the most bytes allowed.
	answer := strings.Repeat("s", 4096)
	_, _ = io.WriteString(stdinW, "  \n"+answer+"\n")
	for !strings.Contains(out.String(), "answered: f1") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	// Answered, and before the daemon's next page: a second line is not sent.
	_, _ = io.WriteString(stdinW, "production\n")
	for !strings.Contains(out.String(), "not sent: the run is not asking") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	close(d.hold)
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d: %s", code, errb.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("lucy attach did not end with the run:\n%s", out.String())
	}
	_ = stdinW.Close()
	got := out.String()
	for _, want := range []string{
		"attached: acme/f1#1 (flight f1, leased); Ctrl-C detaches, the session keeps running\n",
		`output: reading the repo\u001B]0;owned\u0007` + "\n",
		`asking: which account?\u001B[2K` + "\n",
		"not sent: an answer is at most 4096 bytes\n",
		"answered: f1 (flying)\n",
		"not sent: the run is not asking\n",
		"lucy: the owner answered the question\n",
		"lucy: the run finished: done\n",
		"ended: done\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "\x1b") {
		t.Errorf("a raw escape reached the terminal:\n%q", got)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.answers) != 1 || d.answers[0] != (api.AnswerParams{Flight: "f1", Answer: answer}) {
		t.Fatalf("answers %+v", d.answers)
	}
}

// A flight named alone is attached as the run the daemon says it stands for, and every later read
// names that run, not the flight: the flight's live run may change while a viewer watches (#229).
func TestAttachByFlightFollowsTheResolvedRun(t *testing.T) {
	d := &fakeDaemon{answered: make(chan api.AnswerParams, 1), pages: map[int64]api.AttachPage{
		0: {Run: "acme/f1#3", Flight: "f1", State: "leased", Next: 1, Events: []api.AttachEvent{{Seq: 1, Time: at, Kind: "output", Text: "working"}}},
		1: {Run: "acme/f1#3", Flight: "f1", State: "done", Final: true, Next: 2, Events: []api.AttachEvent{{Seq: 2, Time: at, Kind: "lucy", Text: "the run finished: done"}}},
	}}
	sock := serveFake(t, d)
	var out, errb lockedBuffer
	if code := attach(context.Background(), []string{"--socket", sock, "acme/f1"}, strings.NewReader(""), &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "attached: acme/f1#3 (flight f1, leased)") {
		t.Errorf("the resolved run is not shown:\n%s", out.String())
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.runs) != 2 || d.runs[0] != "acme/f1" || d.runs[1] != "acme/f1#3" {
		t.Errorf("the runs asked for: %q", d.runs)
	}
}

func TestAttachDetachesWithoutTouchingTheSession(t *testing.T) {
	d := &fakeDaemon{answered: make(chan api.AnswerParams, 1), pages: map[int64]api.AttachPage{
		0: {Run: "acme/f1#1", Flight: "f1", State: "leased", Next: 1, Events: []api.AttachEvent{{Seq: 1, Time: at, Kind: "output", Text: "working"}}},
	}}
	sock := serveFake(t, d)
	stdinR, stdinW := io.Pipe()
	defer stdinW.Close()
	ctx, detach := context.WithCancel(context.Background())
	var out, errb lockedBuffer
	done := make(chan int, 1)
	go func() { done <- attach(ctx, []string{"--socket", sock, "--input", "acme/f1#1"}, stdinR, &out, &errb) }()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(out.String(), "output: working") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	// A line typed while the run is not asking is not sent.
	_, _ = io.WriteString(stdinW, "hello\n")
	for !strings.Contains(out.String(), "not sent") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	detach() // Ctrl-C
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d: %s", code, errb.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("lucy attach did not detach")
	}
	if got := out.String(); !strings.Contains(got, "not sent: the run is not asking\n") ||
		!strings.Contains(got, "detached: acme/f1#1 keeps running; `lucy attach acme/f1#1` attaches again\n") {
		t.Fatalf("output:\n%s", got)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, m := range d.calls {
		if m != api.MethodAttach {
			t.Fatalf("a viewer called %s", m)
		}
	}
}

func TestAttachIsViewOnlyByDefault(t *testing.T) {
	d := &fakeDaemon{answered: make(chan api.AnswerParams, 1), pages: map[int64]api.AttachPage{
		0: {Run: "acme/f1#1", Flight: "f1", State: "leased", Asking: true, Question: "which account?", Next: 1, Events: []api.AttachEvent{
			{Seq: 1, Time: at, Kind: "asking", Text: "which account?"}}},
		1: {Run: "acme/f1#1", Flight: "f1", State: "leased", Next: 2, Events: []api.AttachEvent{
			{Seq: 2, Time: at, Kind: "lucy", Text: "the owner answered the question"}}},
		2: {Run: "acme/f1#1", Flight: "f1", State: "leased", Asking: true, Question: "which account?", Next: 3, Events: []api.AttachEvent{
			{Seq: 3, Time: at, Kind: "asking", Text: "which account?"}}},
		3: {Run: "acme/f1#1", Flight: "f1", State: "done", Final: true, Next: 4, Events: []api.AttachEvent{
			{Seq: 4, Time: at, Kind: "lucy", Text: "the run finished: done"}}},
	}}
	sock := serveFake(t, d)
	var out, errb lockedBuffer
	// The same question asked, answered and asked again is shown, with its pointer, each time.
	// A line is there to read while the run asks; without --input it is never read or sent.
	if code := attach(context.Background(), []string{"--socket", sock, "acme/f1#1"}, strings.NewReader("staging\n"), &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	got := out.String()
	if !strings.Contains(got, "asking: which account?\n") ||
		!strings.Contains(got, "answer with `lucy answer <flight> <answer>`, or attach with --input\n") ||
		strings.Contains(got, "answer: type it") || strings.Contains(got, "answered: ") || !strings.Contains(got, "ended: done\n") {
		t.Fatalf("output:\n%s", got)
	}
	if n, m := strings.Count(got, "\nasking: which account?\n"), strings.Count(got, "or attach with --input\n"); n != 2 || m != 2 {
		t.Fatalf("asked twice, shown %d times with %d pointers:\n%s", n, m, got)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, m := range d.calls {
		if m != api.MethodAttach {
			t.Fatalf("a view-only attach called %s", m)
		}
	}
}

// lockedBuffer is an output the attach goroutine writes while a test reads it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// With --quit-keys, as the TUI hands off, q and Esc detach; other keys, arrows too, do not.
func TestAttachQuitKeys(t *testing.T) {
	for keys, want := range map[string]bool{"q": true, "\x1b": true, "x": false, "\x1b[A": false, "": false} {
		quit := false
		readQuitKeys(strings.NewReader(keys), func() { quit = true })
		if quit != want {
			t.Errorf("keys %q: quit %v", keys, quit)
		}
	}
	var out, errOut bytes.Buffer
	if code := attach(context.Background(), []string{"--input", "--quit-keys", "acme/f1#1"}, strings.NewReader(""), &out, &errOut); code != 2 {
		t.Fatalf("--input with --quit-keys: %d %s", code, errOut.String())
	}
}
