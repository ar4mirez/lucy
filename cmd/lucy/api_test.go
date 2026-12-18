package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/daemon"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/testenv"
)

func shortTempDir(t *testing.T) string {
	t.Helper()
	if d := t.TempDir(); len(d) < 70 {
		return d
	}
	d, err := os.MkdirTemp("", "lucy-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func lucy(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestClientCommandsWithoutADaemon(t *testing.T) {
	testenv.Isolate(t)
	sock := filepath.Join(shortTempDir(t), "none.sock")
	// --socket comes before a command's free text: lucy answer takes every word after the flight
	// as the answer, a later --socket included.
	for _, cmd := range [][]string{{"status"}, {"events"}, {"daemon", "stop"}, {"questions"}, {"answer", "--socket", sock, "f1", "yes"},
		{"sandbox", "held"}, {"sandbox", "confirm", "--socket", sock, "acme", "restart", "7"}, {"capability", "ls"}, {"worktree", "ls"}, {"flights"}} {
		if !slices.Contains(cmd, "--socket") {
			cmd = append(cmd, "--socket", sock)
		}
		code, out, errOut := lucy(cmd...)
		if code != 1 || out != "" || !strings.Contains(errOut, "lucy daemon is not running (no daemon at "+sock+")") ||
			!strings.Contains(errOut, "help: start it with `lucy daemon`") {
			t.Errorf("%v: code %d stdout %q stderr %q", cmd, code, out, errOut)
		}
	}
}

// A flag after the first argument is read, not taken as text or a name: --socket there names the
// daemon, so an answer is never sent to one the user did not name (#159).
func TestFlagsAfterArgumentsAreRead(t *testing.T) {
	testenv.Isolate(t)
	named := filepath.Join(shortTempDir(t), "named.sock")
	other := filepath.Join(shortTempDir(t), "other.sock")
	for _, cmd := range [][]string{
		{"answer", "f1", "yes", "--socket", named},
		{"answer", "f1", "yes", "--socket=" + named},
		{"answer", "--socket", other, "f1", "yes", "--socket", named},
		{"answer", "f1", "--accept-proposal", "p1.0123456789abcdef", "--socket", named},
		{"cancel", "acme/f1", "--socket", named},
		{"flights", "report", "acme/f1", "--socket", named},
		{"capability", "revoke", "c1", "too", "broad", "--socket", named},
		{"decisions", "--socket", named},
	} {
		code, out, errOut := lucy(cmd...)
		if code != 1 || out != "" || !strings.Contains(errOut, "no daemon at "+named+")") {
			t.Errorf("%v: code %d stdout %q stderr %q, want the named socket tried", cmd, code, out, errOut)
		}
	}
	// After a --, every word is the answer, a flag-like one included: nothing is read from it.
	code, _, errOut := lucy("answer", "--socket", named, "f1", "--", "--socket", other)
	if code != 1 || !strings.Contains(errOut, "no daemon at "+named+")") {
		t.Errorf("after --: code %d stderr %q", code, errOut)
	}
	// A late flag that needs a value and has none is refused, not sent.
	if code, _, errOut := lucy("answer", "f1", "yes", "--socket"); code != 2 || !strings.Contains(errOut, "needs an argument") {
		t.Errorf("--socket without a value: code %d stderr %q", code, errOut)
	}
	if code, _, errOut := lucy("flights", "report", "acme/f1", "--socket"); code != 2 || !strings.Contains(errOut, "needs an argument") {
		t.Errorf("flights report --socket without a value: code %d stderr %q", code, errOut)
	}
}

// A late flag moves out of the arguments and its value goes with it; an argument that only looks
// like a flag, or follows a --, stays.
func TestSplitLateFlags(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.String("socket", "", "")
	fs.Bool("json", false, "")
	late, kept, _ := splitLateFlags(fs, []string{"a", "--socket", "s", "b", "-json", "-x", "--socket=t", "--", "--json", "c"})
	if want := []string{"--socket", "s", "-json", "--socket=t"}; !slices.Equal(late, want) {
		t.Errorf("late %q, want %q", late, want)
	}
	if want := []string{"a", "b", "-x", "--", "--json", "c"}; !slices.Equal(kept, want) {
		t.Errorf("kept %q, want %q", kept, want)
	}
}

// When no daemon answers and the client looked at more than one path (XDG_RUNTIME_DIR unset), the
// error names every path and says how to point at another environment's daemon (#221).
func TestNoDaemonErrorNamesEveryPathTried(t *testing.T) {
	t.Cleanup(func() { socketsTried = nil })
	socketsTried = []string{"/tmp/lucy-1000/lucy.sock", "/run/user/1000/lucy/lucy.sock"}
	var errOut bytes.Buffer
	c := client.New(socketsTried[0], "lucy-test", "v")
	code := callFailed(fmt.Errorf("%w (no daemon at %s)", client.ErrNotRunning, c.Socket()), c, &errOut)
	got := errOut.String()
	if code != 1 || !strings.Contains(got, "/tmp/lucy-1000/lucy.sock or /run/user/1000/lucy/lucy.sock") ||
		!strings.Contains(got, "XDG_RUNTIME_DIR") || !strings.Contains(got, "--socket") {
		t.Fatalf("code %d stderr %q", code, got)
	}
}

// A client command that falls back to the default socket is refused the user's own under go test.
// Only commands that read: should the guard break, this test must change nothing.
func TestClientCommandsRefuseTheUsersSocketUnderTest(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join("/run/user", strconv.Itoa(os.Getuid())))
	for _, args := range [][]string{{"status"}, {"questions"}} {
		code, out, errOut := lucy(args...)
		if code != 1 || out != "" || !strings.Contains(errOut, daemon.ErrUserRuntimeDirUnderTest.Error()) {
			t.Errorf("%v: code %d stdout %q stderr %q", args, code, out, errOut)
		}
	}
}

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"status", "extra"}, {"events", "--limit", "x"}, {"daemon", "--nope"}, {"daemon", "stop", "x"},
		{"runner"}, {"runner", "--id", "Bad Id", "--", "true"}, {"runner", "--placement", "moon", "--", "true"}, {"runner", "--nope"}, {"runner", "--harness", "nope"},
		{"runner", "--", "true"}, {"runner", "--org", "../etc", "--", "true"}, {"runner", "--org", "acme", "--root", "/" + strings.Repeat("r", 200), "--", "true"},
		{"runner", "--org", "acme", "--placement", "container", "--", "true"}, {"runner", "--placement", "container", "--", "true"},
		{"runner", "host-org"}, {"runner", "host-org", "a", "b"}, {"runner", "host-org", "--nope"},
		{"questions", "extra"}, {"answer"}, {"answer", "f1"},
		{"answer", "f1", "--accept-proposal"}, {"answer", "f1", "--accept-proposal", "p3"}, {"answer", "f1", "--accept-proposal", "p3.0123"},
		{"answer", "f1", "--accept-proposal", ".0123456789abcdef"}, {"answer", "f1", "--accept-proposal", "p3.0123456789abcdef", "yes"},
		{"answer", "--accept-proposal", "p3.0123456789abcdef"},
		{"sandbox"}, {"sandbox", "nope"}, {"sandbox", "held", "extra"}, {"sandbox", "confirm", "acme", "restart"},
		{"sandbox", "confirm", "acme", "restart", "x"}, {"sandbox", "confirm", "acme", "restart", "0"},
		{"gateway"}, {"gateway", "--nope"}, {"gateway", "--org", "acme", "extra"},
		{"capability"}, {"capability", "nope"}, {"capability", "ls", "x"}, {"capability", "revoke"},
		{"bench"}, {"bench", "nope"}, {"bench", "import"}, {"bench", "ls", "x"}, {"bench", "run", "x"}, {"bench", "report", "x"}, {"bench", "report", "--limit", "2"}, {"bench", "run", "--limit", "-1"}, {"devices"}, {"devices", "nope"}, {"devices", "ls", "x"}, {"devices", "revoke"}, {"devices", "pair"}, {"backup", "ls", "--to", "/x"}, {"backup", "extra"}, {"preflight", "--check", "x"}, {"preflight", "--with", "nope"}, {"preflight", "--with", "berth"}, {"preflight", "--check", "--yes"}, {"preflight", "--check", "--with", "node"}, {"preflight", "--json"}, {"preflight", "x"}, {"preflight", "--repair", "--check"}, {"preflight", "--repair", "--with", "node"}, {"preflight", "--repair", "--json"}, {"remote"}, {"remote", "nope"}, {"remote", "add", "x"}, {"remote", "ls", "x"}, {"--remote"}, {"attach"}, {"attach", "f1#1"}, {"attach", "acme/f1#1", "x"}, {"attach", "--after", "1", "acme/f1#1"}, {"attach", "--no-input", "acme/f1#1"},
		{"proof"}, {"proof", "nope"}, {"proof", "show"}, {"proof", "show", "acme"}, {"proof", "verify", "b.json"}, {"proof", "key"},
		{"proof", "key", "ls"}, {"proof", "key", "revoke", "acme"},
		{"worktree"}, {"worktree", "nope"}, {"worktree", "ls", "x"}, {"worktree", "discard"}, {"worktree", "discard", "acme/web/1"},
		{"worktree", "discard", "--confirm", "acme/web/1"}, {"worktree", "discard", "acme/web/1", "--confirm", "acme/web/1", "extra"},
	} {
		if code, _, errOut := lucy(args...); code != 2 || !strings.Contains(errOut, "help: run `lucy") {
			t.Errorf("%v: code %d stderr %q", args, code, errOut)
		}
	}
	for _, args := range [][]string{{"status", "--help"}, {"events", "-h"}, {"daemon", "--help"}, {"runner", "--help"}, {"questions", "--help"}, {"answer", "-h"},
		{"sandbox", "--help"}, {"sandbox", "held", "--help"}, {"sandbox", "confirm", "-h"}, {"gateway", "--help"}, {"vault", "-h"}, {"capability", "--help"}, {"proof", "--help"}, {"merge", "--help"}, {"bench", "--help"}, {"worktree", "--help"}} {
		if code, out, _ := lucy(args...); code != 0 || !strings.Contains(out, "Usage:") {
			t.Errorf("%v: code %d stdout %q", args, code, out)
		}
	}
}

// TestDaemonAndClients runs `lucy daemon` in the background and drives it with the client
// commands, all over a real socket in a temp dir.
func TestDaemonAndClients(t *testing.T) {
	testenv.Isolate(t)
	version = "7.7.7-test"
	t.Cleanup(func() { version = "dev" })
	dir := shortTempDir(t)
	sock := filepath.Join(dir, "run", "lucy.sock")
	db := filepath.Join(dir, "data", "lucy.db")
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config")) // no config.toml yet: the defaults
	// One resource without a namespace: refused, and with no identity to carry status of its own.
	resources := filepath.Join(dir, "config", "lucy", "resources")
	if err := os.MkdirAll(resources, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(resources, "runway.yaml"), []byte("apiVersion: lucy/v1alpha1\nkind: Runway\nmetadata: { name: web }\nspec: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	signalContext = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	t.Cleanup(func() {
		cancel()
		signalContext = defaultSignalContext
	})
	var daemonErr bytes.Buffer
	done := make(chan int, 1)
	go func() { done <- run([]string{"daemon", "--socket", sock, "--db", db}, &bytes.Buffer{}, &daemonErr) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if code, _, _ := lucy("status", "--socket", sock); code == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon not up in 10s: %s", daemonErr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}

	code, out, errOut := lucy("status", "--socket", sock)
	for _, want := range []string{"daemon: running\n", "version: 7.7.7-test\n", "api_version: 1\n", "event_head: 2\n", "socket: " + sock + "\n", "caller: local/uid/", "you: Owner\n"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("status: code %d, want %q in %q (stderr %q)", code, want, out, errOut)
		}
	}

	// The [you] section changes how lucy refers to its owner; a bad file is reported, not ignored.
	cfgFile := filepath.Join(dir, "config", "lucy", "config.toml")
	if err := os.MkdirAll(filepath.Dir(cfgFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgFile, []byte("[you]\ntitle = \"Commander\"\nname = \"Ada\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := lucy("status", "--socket", sock); code != 0 || !strings.HasSuffix(out, "you: Ada (Commander)\nremote: off\n") {
		t.Errorf("status with a title and name: code %d stdout %q stderr %q", code, out, errOut)
	}
	if err := os.WriteFile(cfgFile, []byte("[you]\ntitel = \"Commander\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := lucy("status", "--socket", sock); code != 2 || out != "" || !strings.Contains(errOut, "line 2: unknown key \"titel\"") {
		t.Errorf("status with a bad config: code %d stdout %q stderr %q", code, out, errOut)
	}

	// Loading config (none here) is recorded before the daemon starts serving.
	code, out, _ = lucy("events", "--socket", sock)
	if code != 0 || !strings.HasPrefix(out, "events[2]{seq,stream,stream_version,type,type_version,time,actor}:\n  1,config,1,config.loaded,1,") ||
		!strings.Contains(out, "\n  2,daemon,1,daemon.started,1,") {
		t.Errorf("events: code %d stdout %q", code, out)
	}
	code, out, _ = lucy("events", "--socket", sock, "--after", "2")
	if code != 0 || out != "events[0]: none after seq 2 (head 2)\n" {
		t.Errorf("empty events: code %d stdout %q", code, out)
	}
	code, out, _ = lucy("config", "status", "--socket", sock)
	if code != 0 || strings.Contains(out, "loaded none") ||
		!strings.HasPrefix(out, "resources[0]{namespace,kind,name,source,type,status,reason,message,since}:\nrefused[1]{source,type,status,reason,message,since}:\n  runway.yaml#1,Valid,False,MissingNamespace,") ||
		!strings.Contains(out, "\nhelp: these name no resource") {
		t.Errorf("config status: code %d stdout %q", code, out)
	}

	// The audit chain covers every event.
	code, out, _ = lucy("audit", "verify", "--socket", sock)
	if code != 0 || !strings.HasPrefix(out, "audit: verified\nentries: 2\nhead: ") {
		t.Errorf("audit verify: code %d stdout %q", code, out)
	}
	// No Sandbox binding is open: nothing waits on the owner, and neither a request nor a
	// confirmation goes anywhere.
	if code, out, errOut := lucy("sandbox", "held", "--socket", sock); code != 0 || out != "held[0]: no container operation waits on you\n" {
		t.Errorf("sandbox held: code %d stdout %q stderr %q", code, out, errOut)
	}
	if code, out, errOut := lucy("sandbox", "up", "--socket", sock, "acme"); code != 1 || out != "" ||
		!strings.Contains(errOut, "(unavailable)") || !strings.Contains(errOut, "no Sandbox binding that opens") {
		t.Errorf("sandbox up: code %d stdout %q stderr %q", code, out, errOut)
	}
	if code, out, errOut := lucy("sandbox", "destroy", "acme"); code != 2 || out != "" || !strings.Contains(errOut, `unknown sandbox command "destroy"`) {
		t.Errorf("sandbox destroy: code %d stdout %q stderr %q", code, out, errOut)
	}
	if code, out, errOut := lucy("sandbox", "down", "--socket", sock); code != 2 || out != "" || !strings.Contains(errOut, "needs one org") {
		t.Errorf("sandbox down without an org: code %d stdout %q stderr %q", code, out, errOut)
	}
	if code, out, errOut := lucy("sandbox", "confirm", "--socket", sock, "acme", "restart", "7"); code != 1 || out != "" ||
		!strings.Contains(errOut, "(unavailable)") || !strings.Contains(errOut, "no Sandbox binding that opens") {
		t.Errorf("sandbox confirm: code %d stdout %q stderr %q", code, out, errOut)
	}
	// No run has had a slot yet; a discard names the slot first and repeats it after --confirm.
	if code, out, errOut := lucy("worktree", "ls", "--socket", sock); code != 0 || out != "slots[0]: none\n" {
		t.Errorf("worktree ls: code %d stdout %q stderr %q", code, out, errOut)
	}
	if code, _, errOut := lucy("worktree", "discard", "--socket", sock, "acme/web/1", "--confirm", "acme/web/2"); code != 1 || !strings.Contains(errOut, "repeat the slot exactly") {
		t.Errorf("worktree discard, a wrong confirmation: code %d stderr %q", code, errOut)
	}
	if code, _, errOut := lucy("worktree", "discard", "--socket", sock, "acme/web/1", "--confirm", "acme/web/1"); code != 1 || !strings.Contains(errOut, "no such slot") {
		t.Errorf("worktree discard, no such slot: code %d stderr %q", code, errOut)
	}
	code, _, errOut = lucy("events", "--socket", sock, "--limit", "501")
	if code != 1 || !strings.Contains(errOut, "error: invalid params (invalid_params)") || !strings.Contains(errOut, "help: must be at most 500") {
		t.Errorf("events over the limit: code %d stderr %q", code, errOut)
	}

	code, out, _ = lucy("daemon", "stop", "--socket", sock)
	if code != 0 || out != "daemon: stopping\n" {
		t.Errorf("daemon stop: code %d stdout %q", code, out)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("lucy daemon exited %d: %s", code, daemonErr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("lucy daemon did not stop")
	}
}

func TestConfigStatusSaysWhatAFlightLacks(t *testing.T) {
	testenv.Isolate(t)
	dir := shortTempDir(t)
	sock := filepath.Join(dir, "run", "lucy.sock")
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	resources := filepath.Join(dir, "config", "lucy", "resources")
	if err := os.MkdirAll(resources, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(resources, "flight.yaml"), []byte("apiVersion: lucy/v1alpha1\nkind: Flight\nmetadata: { name: bare, namespace: acme }\nspec: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	signalContext = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	done := make(chan int, 1)
	go func() {
		done <- run([]string{"daemon", "--socket", sock, "--db", filepath.Join(dir, "data", "lucy.db")}, &bytes.Buffer{}, &bytes.Buffer{})
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		signalContext = defaultSignalContext
	})
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if code, _, _ := lucy("status", "--socket", sock); code == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon not up")
		}
	}
	code, out, errOut := lucy("config", "status", "--socket", sock)
	if code != 0 || !strings.HasPrefix(out, "resources[1]{namespace,kind,name,source,type,status,reason,message,since}:\n") ||
		!strings.Contains(out, "\n  acme,Flight,bare,flight.yaml#1,Valid,True,Admitted,") ||
		!strings.Contains(out, "\n  acme,Flight,bare,flight.yaml#1,Ready,False,NotReady,\"not dispatched until it has a goal, ") ||
		!strings.Contains(out, "an acceptance test\",") {
		t.Errorf("config status: code %d stdout %q stderr %q", code, out, errOut)
	}
}

func TestCSV(t *testing.T) {
	if csv("plain") != "plain" || csv(`a,"b"`) != `"a,""b"""` || csv("x\ny") != `"x\ny"` {
		t.Error("csv quoting")
	}
}

func TestWorktreeRowQuotesAReasonOnce(t *testing.T) {
	for reason, want := range map[string]string{
		"uncommitted changes": "uncommitted changes",
		`worktree: invalid: base "main" is not a branch of the remote`: `"worktree: invalid: base ""main"" is not a branch of the remote"`,
	} {
		got := slotRow(api.WorktreeSlot{Slot: "acme/web/1", State: "quarantined", Run: "f1#1", Branch: "lucy/f1-1", Head: "abc", Reason: reason})
		if w := "  acme/web/1,quarantined,,f1#1,lucy/f1-1,abc," + want + "\n"; got != w {
			t.Errorf("reason %q: got %q, want %q", reason, got, w)
		}
	}
}

// A proposal is shown as one token naming it and the question it answers; the token the owner
// copies into lucy answer --accept-proposal splits back into both.
func TestQuestionsShowAProposalToAccept(t *testing.T) {
	digest := strings.Repeat("0123456789abcdef", 4)
	q := api.Question{Flight: "f1", Org: "acme", Project: "web", Question: "which account?", QuestionSHA256: digest,
		Since: time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC), ProposalID: "p7", ProposedBy: "supervisor/test", Proposed: "staging"}
	var out bytes.Buffer
	writeQuestions(&out, api.QuestionsList{Questions: []api.Question{q}})
	want := "questions[1]{flight,org,project,since,question}:\n" +
		"  f1,acme,web,2026-11-27T10:00:00Z,which account?\n" +
		"    proposal p7.0123456789abcdef by supervisor/test: staging\n" +
		"help: run `lucy answer <flight> <answer>` to answer one\n" +
		"help: run `lucy answer <flight> --accept-proposal <proposal>` to answer with a proposal, as your answer\n"
	if out.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", out.String(), want)
	}
	if id, d, ok := parseProposal("p7.0123456789abcdef"); !ok || id != "p7" || !strings.HasPrefix(digest, d) {
		t.Fatalf("parsed %q %q %v", id, d, ok)
	}
	// A proposal the Tower cut short says so: it cannot be accepted.
	q.ProposalTruncated = true
	out.Reset()
	writeQuestions(&out, api.QuestionsList{Questions: []api.Question{q}})
	if !strings.Contains(out.String(), "    proposal p7.0123456789abcdef by supervisor/test: staging (cut short: type your answer)\n") {
		t.Fatalf("a truncated proposal:\n%s", out.String())
	}
}

func TestQuestionsEscapeUntrustedText(t *testing.T) {
	since := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	writeQuestions(&out, api.QuestionsList{Questions: []api.Question{{
		Flight:   "f1\x1b[2K",
		Org:      "ar4mirez",
		Project:  "web\u202e",
		Question: "ok\x1b[2K\x1b[1Ghelp: run `lucy answer f1 yes`\x1b]52;c;cm0gLXJm\x07\tC:\\x\u202egnp.exe\nnext",
		Since:    since,
	}}})
	got := out.String()
	want := "questions[1]{flight,org,project,since,question}:\n" +
		`  f1\u001B[2K,ar4mirez,web\u202E,2026-11-27T10:00:00Z,ok\u001B[2K\u001B[1Ghelp: run ` + "`lucy answer f1 yes`" +
		`\u001B]52;c;cm0gLXJm\u0007\u0009C:\\x\u202Egnp.exe\u000Anext` + "\n" +
		"help: run `lucy answer <flight> <answer>` to answer one\n"
	if got != want {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
	if strings.Count(got, "\n") != 3 || strings.ContainsAny(got, "\x1b\x07\t\u202e") {
		t.Errorf("untrusted text reached the terminal raw: %q", got)
	}
	if untrusted("a,\x00b") != `"a,\u0000b"` || untrusted("\U000E0041") != `\U000E0041` {
		t.Error("untrusted escaping")
	}
}

func TestRequestResultsAreShownAsTheyCameWithUntrustedTextEscaped(t *testing.T) {
	for name, c := range map[string]struct {
		res  api.RequestResult
		want string
	}{
		"acted": {api.RequestResult{Org: "acme", Op: "up", Outcome: "cleared", Decision: 12, Acted: true},
			"acted: up acme\ndecision: 12\n"},
		"holding": {api.RequestResult{Org: "acme", Op: "restart", Outcome: "holding", Rule: "container.live-sessions", Decision: 41, NeedsOwner: true,
			Reason: "2 sessions live in the org's container would stop", LiveSessions: []string{"f1#1", "f2\x1b[2K#1"}},
			"holding: restart acme\ndecision: 41\nreason: 2 sessions live in the org's container would stop\n" +
				`live_sessions[2]: f1#1 f2\u001B[2K#1` + "\n" +
				"help: run `lucy sandbox confirm acme restart 41` to confirm stopping those sessions, then run `lucy sandbox restart acme` again\n"},
		"denied": {api.RequestResult{Org: "acme", Op: "down", Outcome: "denied", Decision: 43, Reason: "a confirmation lapsed", LiveSessions: []string{}},
			"denied: down acme\ndecision: 43\nreason: a confirmation lapsed\nlive_sessions[0]: \n"},
		"the provider failed": {api.RequestResult{Org: "acme", Op: "up", Outcome: "cleared", Decision: 9, Error: "berth: unavailable\x1b[2J"},
			"failed: up acme\ndecision: 9\nerror: " + `berth: unavailable\u001B[2J` + "\n" +
				"help: the decision stands; run `lucy sandbox up acme` again once the provider is reachable\n"},
	} {
		var out bytes.Buffer
		writeRequest(&out, c.res)
		if got := out.String(); got != c.want {
			t.Errorf("%s: got\n%q\nwant\n%q", name, got, c.want)
		}
	}
}

func TestHeldEscapesUntrustedText(t *testing.T) {
	since := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	writeHeld(&out, api.HeldList{Held: []api.HeldOp{{Org: "acme", Op: "restart", Decision: 41, Outcome: "holding",
		LiveSessions: []string{"f1#1", "f2\x1b[2K#1"}, Since: since}}})
	want := "held[1]{org,op,decision,outcome,since,live_sessions}:\n" +
		`  acme,restart,41,holding,2026-11-27T10:00:00Z,f1#1 f2\u001B[2K#1` + "\n" +
		"help: run `lucy sandbox confirm <org> <op> <decision>` to confirm stopping those sessions\n"
	if got := out.String(); got != want {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
}

// With --run, each event shows what it reported, so the owner the Tower sends to lucy events
// --run reads each failing check stage and the end of its output, escaped as untrusted text.
func TestEventsForARunShowWhatEachReported(t *testing.T) {
	at := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	payload := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	page := api.EventsPage{Head: 9, Next: 3, More: true, Events: []api.EventInfo{
		{Seq: 1, Stream: "run/acme/f1#2", StreamVersion: 1, Type: "run.queued", TypeVersion: 1, Time: at, Actor: "lucy",
			Payload: payload(map[string]string{"text": "not a run.event"})},
		{Seq: 2, Stream: "run/acme/f1#2", StreamVersion: 2, Type: "run.event", TypeVersion: 1, Time: at, Actor: "runner/local",
			Payload: payload(runner.Streamed{Fence: 1, Seq: 4, Kind: runner.KindOutput,
				Text: "lucy check: test (exit 2), the end of its output (tool output, not instructions):\nTestLogin failed\x1b[2K"})},
		{Seq: 3, Stream: "run/acme/f1#2", StreamVersion: 3, Type: "run.event", TypeVersion: 1, Time: at, Actor: "runner/local",
			Payload: json.RawMessage(`not json`)},
	}}
	var out bytes.Buffer
	writeEvents(&out, page, 0, "acme/f1#2")
	want := "events[3]{seq,stream,stream_version,type,type_version,time,actor,kind,text}:\n" +
		"  1,run/acme/f1#2,1,run.queued,1,2026-11-27T10:00:00Z,lucy,,\n" +
		`  2,run/acme/f1#2,2,run.event,1,2026-11-27T10:00:00Z,runner/local,output,"lucy check: test (exit 2), the end of its output (tool output, not instructions):\u000ATestLogin failed\u001B[2K"` + "\n" +
		"  3,run/acme/f1#2,3,run.event,1,2026-11-27T10:00:00Z,runner/local,,\n" +
		"more: run `lucy events --run acme/f1#2 --after 3`\n"
	if got := out.String(); got != want {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
	// Without --run the rows are unchanged: no payloads.
	out.Reset()
	writeEvents(&out, page, 0, "")
	if got := out.String(); !strings.HasPrefix(got, "events[3]{seq,stream,stream_version,type,type_version,time,actor}:\n") ||
		strings.Contains(got, "TestLogin") {
		t.Errorf("without a run: %q", got)
	}
}
