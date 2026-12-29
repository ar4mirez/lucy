package claudecode

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/harness"
	"github.com/ar4mirez/lucy/internal/harness/harnesstest"
)

var update = flag.Bool("update", false, "rewrite the golden files from the transcripts")

// capture is the harness's input, as the adapter writes it.
type capture struct {
	buf    bytes.Buffer
	closed bool
}

func (c *capture) Write(b []byte) (int, error) {
	if c.closed {
		return 0, errors.New("write after close")
	}
	return c.buf.Write(b)
}

func (c *capture) Close() error { c.closed = true; return nil }

func (c *capture) lines() [][]byte {
	return bytes.Split(bytes.TrimSuffix(c.buf.Bytes(), []byte("\n")), []byte("\n"))
}

// fakePermit stands in for the policy engine under its default rules: it allows file tools inside
// the run's directory, as the transcripts record it, refuses the rest, and refuses every shell
// command and fetch, naming what it was asked about.
func fakePermit(tool string, access harness.Access, path string) (bool, string) {
	if access == harness.Exec || access == harness.Fetch {
		return false, "no rule allows this action: " + string(access) + " " + path
	}
	if path == "" || strings.HasPrefix(path, "/work/run-1/") {
		return true, ""
	}
	return false, "the path is outside the run's directory"
}

// required are the transcripts every pinned version must have: the contract.
var required = []string{"ask", "done", "drift", "error", "growing", "hooks", "permitted", "project", "refused", "totals"}

// TestContract replays every recorded transcript of the pinned version through the adapter: what
// the adapter writes must match each recorded input, and what it reports must match the golden
// file. Moving the pin needs this directory for the new version, so an unverified harness is never
// supported (LUCY-RUN-003).
func TestContract(t *testing.T) {
	dir := filepath.Join("testdata", Pinned)
	paths, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no transcripts for the pinned version %s in %s: %v", Pinned, dir, err)
	}
	var names []string
	for _, p := range paths {
		names = append(names, strings.TrimSuffix(filepath.Base(p), ".jsonl"))
	}
	for _, r := range required {
		if !slices.Contains(names, r) {
			t.Errorf("the pinned version has no %s transcript", r)
		}
	}
	for _, p := range paths {
		name := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		t.Run(name, func(t *testing.T) {
			f, err := os.Open(p)
			if err != nil {
				t.Fatal(err)
			}
			tr, err := harnesstest.Parse(f)
			_ = f.Close()
			if err != nil {
				t.Fatal(err)
			}
			if tr.Header.Version != Pinned {
				t.Fatalf("transcript records version %s, the pin is %s", tr.Header.Version, Pinned)
			}
			got := replay(t, tr)
			golden := strings.TrimSuffix(p, ".jsonl") + ".golden"
			if *update {
				if err := os.WriteFile(golden, []byte(got), 0o600); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("%v (run with -update to write it)", err)
			}
			if got != string(want) {
				t.Errorf("events differ from %s:\n--- got\n%s--- want\n%s", golden, got, want)
			}
		})
	}
}

// replay plays the harness's side of tr against the adapter and returns what the adapter reported.
func replay(t *testing.T, tr harnesstest.Transcript) string {
	t.Helper()
	in := &capture{}
	conn, err := Adapter{}.Open(in, harness.Session{Goal: "make the failing test pass", Permit: fakePermit})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	read, ended, ok := 0, false, false
	for i, l := range tr.Lines {
		switch {
		case l.Out != nil:
			evs, exit := conn.Decode(l.Out)
			for _, e := range evs {
				fmt.Fprintf(&b, "%s %s %q\n", e.Source, e.Kind, e.Text)
				if e.Kind == harness.Asking {
					if err := conn.Answer(tr.Header.Answer); err != nil {
						t.Fatalf("line %d: answer: %v", i+2, err)
					}
					b.WriteString("answered\n")
				}
			}
			if exit != nil {
				ended, ok = true, exit.OK
				fmt.Fprintf(&b, "exit ok=%v pr=%d reason=%q\n", exit.OK, exit.PR, exit.Reason)
			}
		case l.In != nil:
			lines := in.lines()
			if read >= len(lines) || len(lines[read]) == 0 {
				t.Fatalf("line %d: the adapter wrote nothing, want %s", i+2, l.In)
			}
			if !harnesstest.MatchJSON(l.In, lines[read]) {
				t.Fatalf("line %d: the adapter wrote %s, want %s", i+2, lines[read], l.In)
			}
			read++
		}
	}
	if lines := in.lines(); read != len(lines) {
		t.Errorf("the adapter wrote %d messages the transcript does not expect: %s", len(lines)-read, bytes.Join(lines[read:], []byte("\n")))
	}
	// A failed end closes the input; a successful turn leaves it open for the runner, which either
	// closes it or continues the session with lucy check's failures (LUCY-VAL-002).
	if want := ended && !ok; in.closed != want {
		t.Errorf("session ended %v (ok %v), input closed %v: the adapter closes the input exactly when the session fails", ended, ok, in.closed)
	}
	return b.String()
}

func TestCheckVersion(t *testing.T) {
	for _, c := range []struct {
		out     string
		version string
		err     error
	}{
		{Pinned + " (Claude Code)\n", Pinned, nil},
		{"v" + Pinned + "\n", Pinned, nil},
		{"2.1.400 (Claude Code)", "2.1.400", harness.ErrUnpinned},
		{"claude: command not found", "", nil},
		{"", "", nil},
	} {
		v, err := Adapter{}.CheckVersion([]byte(c.out))
		switch {
		case v != c.version:
			t.Errorf("CheckVersion(%q) = %q, want %q", c.out, v, c.version)
		case c.version == "" && err == nil:
			t.Errorf("CheckVersion(%q) accepted no version", c.out)
		case c.err != nil && !errors.Is(err, c.err):
			t.Errorf("CheckVersion(%q) = %v, want %v", c.out, err, c.err)
		case c.version == Pinned && err != nil:
			t.Errorf("CheckVersion(%q) = %v", c.out, err)
		}
	}
}

// TestArgs pins the session's limits: the structured protocol both ways, prompts to the host, an
// empty MCP set, no settings source but lucy's own, nothing saved, and no flag that skips
// permissions.
func TestArgs(t *testing.T) {
	argv := Adapter{}.Args(harness.Session{Goal: "g"})
	value := func(flag string) (string, bool) {
		for i := 0; i+1 < len(argv); i++ {
			if argv[i] == flag {
				return argv[i+1], true
			}
		}
		return "", false
	}
	if v, ok := value("--setting-sources"); !ok || v != "" {
		t.Errorf("--setting-sources %q (set %v): a session must load no user, project or local settings", v, ok)
	}
	var settings struct {
		Permissions struct {
			Allow []string `json:"allow"`
		} `json:"permissions"`
		Hooks map[string]any `json:"hooks"`
	}
	if v, _ := value("--settings"); json.Unmarshal([]byte(v), &settings) != nil || len(settings.Permissions.Allow) != 0 ||
		settings.Hooks != nil {
		t.Errorf("--settings %q must pre-allow nothing and define no hooks of its own", v)
	}
	if !slices.Contains(argv, "--disable-slash-commands") {
		t.Error("skills and slash commands are enabled; a skill's allowed tools would skip the prompt")
	}
	args := strings.Join(argv, " ")
	for _, want := range []string{"--print", "--input-format stream-json", "--output-format stream-json", "--permission-prompts host",
		"--strict-mcp-config", `--mcp-config {"mcpServers":{}}`, "--no-session-persistence",
		"--permission-mode " + PermissionMode} {
		if !strings.Contains(args, want) {
			t.Errorf("args lack %q: %s", want, args)
		}
	}
	for _, bad := range []string{"dangerously", "bypassPermissions", "--resume", "--continue", "user"} {
		if strings.Contains(args, bad) {
			t.Errorf("args contain %q: %s", bad, args)
		}
	}
	if env := strings.Join(Adapter{}.Env(), " "); !strings.Contains(env, "DISABLE_AUTOUPDATER=1") {
		t.Errorf("env %q lets the harness update itself away from the pin", env)
	}
}

func TestAnswerWithoutQuestion(t *testing.T) {
	in := &capture{}
	conn, err := Adapter{}.Open(in, harness.Session{Goal: "g"})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Answer("yes"); !errors.Is(err, harness.ErrNotAsking) {
		t.Fatalf("Answer with no question = %v, want ErrNotAsking", err)
	}
	if err := conn.Close(); err != nil || !in.closed {
		t.Fatalf("Close = %v, closed %v", err, in.closed)
	}
	if err := conn.Answer("yes"); !errors.Is(err, harness.ErrNotAsking) {
		t.Fatalf("Answer after close = %v", err)
	}
}

// TestQuestionStaysOpen: while a question waits on the owner, whatever else the harness says,
// such as a second question it is refused or a line lucy cannot parse, is followed by the open
// question again, so the session never looks as if it stopped asking; once answered, it is not.
func TestQuestionStaysOpen(t *testing.T) {
	in := &capture{}
	conn, err := Adapter{}.Open(in, harness.Session{Goal: "g"})
	if err != nil {
		t.Fatal(err)
	}
	ask := func(id, q string) []byte {
		return []byte(`{"type":"control_request","request_id":"` + id + `","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","input":{"questions":[{"question":"` + q + `"}]}}}`)
	}
	const open = "Which account?"
	kinds := func(line []byte) string {
		evs, exit := conn.Decode(line)
		if exit != nil {
			t.Fatalf("Decode(%s) ended the session", line)
		}
		var b strings.Builder
		for _, e := range evs {
			fmt.Fprintf(&b, "%s %q", e.Kind, e.Text)
			if e.Question != "" {
				fmt.Fprintf(&b, " id=%s", e.Question)
			}
			b.WriteString("|")
		}
		return b.String()
	}
	for _, c := range []struct {
		line []byte
		want string
	}{
		{ask("req_1", open), `asking "Which account?" id=req_1|`},
		{ask("req_2", "Which region?"), `activity "refused a second question while one waits"|asking "Which account?" id=req_1|`},
		{[]byte(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","is_error":true}]}}`), `activity "tool result: error"|asking "Which account?" id=req_1|`},
		{[]byte(`not json`), `output "unparsed harness output: not json"|asking "Which account?" id=req_1|`},
		{[]byte(`{"type":"keep_alive"}`), ``},
	} {
		if got := kinds(c.line); got != c.want {
			t.Errorf("Decode(%s) = %s, want %s", c.line, got, c.want)
		}
	}
	if q, ok := conn.Asking(); !ok || q.Text != open || q.Question != "req_1" {
		t.Fatalf("Asking = %+v, %v", q, ok)
	}
	if err := conn.Answer("staging"); err != nil {
		t.Fatal(err)
	}
	if _, ok := conn.Asking(); ok {
		t.Fatal("still asking after the answer")
	}
	if got := kinds([]byte(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result"}]}}`)); got != `activity "tool result"|` {
		t.Errorf("after the answer, Decode = %s", got)
	}
}

// TestToolDecisionsAreMarked: every decision on a prompted tool carries the tool and whether it was
// refused, for the runner's refusal breaker; a question, a handled command and a hook carry neither.
func TestToolDecisionsAreMarked(t *testing.T) {
	permit := func(tool string, _ harness.Access, resource string) (bool, string) {
		if strings.Contains(resource, "ok") {
			return true, ""
		}
		return false, "no rule allows this action"
	}
	conn, err := Adapter{}.Open(&capture{}, harness.Session{Goal: "g", Permit: permit,
		MediateCommand: func(c string) (bool, string) { return c == "git push", "the runner pushes" }})
	if err != nil {
		t.Fatal(err)
	}
	request := func(id, tool, input string) []byte {
		return []byte(`{"type":"control_request","request_id":"` + id + `","request":{"subtype":"can_use_tool","tool_name":"` + tool + `","input":` + input + `}}`)
	}
	for _, c := range []struct {
		line    []byte
		tool    string
		refused bool
	}{
		{request("r1", "Bash", `{"command":"echo ok"}`), "Bash", false},
		{request("r2", "Bash", `{"command":"rm -rf /"}`), "Bash", true},
		{request("r3", "NotebookEdit", `{}`), "NotebookEdit", true},  // a tool with no permission lucy gives
		{request("r4", "Bash", `{"command":"git push"}`), "", false}, // the runner handled it itself
		{request("r5", "AskUserQuestion", `{"questions":[{"question":"q?"}]}`), "", false},
		{[]byte(`{"type":"control_request","request_id":"h1","request":{"subtype":"hook_callback","callback_id":"lucy-hook:PreToolUse","input":{"tool_name":"Bash"}}}`), "", false},
	} {
		evs, _ := conn.Decode(c.line)
		var got harness.Event
		for _, e := range evs {
			if e.Tool != "" || e.Refused {
				got = e
			}
		}
		if got.Tool != c.tool || got.Refused != c.refused {
			t.Errorf("Decode(%s): tool %q refused %v, want %q %v (events %+v)", c.line, got.Tool, got.Refused, c.tool, c.refused, evs)
		}
		if c.refused && !strings.Contains(got.Text, "refused tool: "+c.tool) {
			t.Errorf("a refusal reads %q", got.Text)
		}
	}
}

// TestLiveHarness checks an installed harness against the adapter's contract without a model, a
// login or the network: it reads the version and checks that --help still lists every flag the
// adapter passes. It runs only when LUCY_HARNESS_BIN names the program, as the scheduled harness
// check does; it never runs a session.
func TestLiveHarness(t *testing.T) {
	bin := os.Getenv("LUCY_HARNESS_BIN")
	if bin == "" {
		t.Skip("LUCY_HARNESS_BIN is not set")
	}
	out, err := exec.Command(bin, "--version").Output()
	if err != nil {
		t.Fatalf("%s --version: %v", bin, err)
	}
	v, err := ParseVersion(out)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("harness version %s, pinned %s", v, Pinned)
	help, err := exec.Command(bin, "--help").Output()
	if err != nil {
		t.Fatalf("%s --help: %v", bin, err)
	}
	for _, f := range Flags {
		if !f.Hidden && !bytes.Contains(help, []byte(f.Name)) {
			t.Errorf("claude-code %s no longer lists %s", v, f.Name)
		}
	}
	if !bytes.Contains(help, []byte(`"`+PermissionMode+`"`)) {
		t.Errorf("claude-code %s no longer offers the permission mode %q", v, PermissionMode)
	}
}

// TestSearchToolPath: a Glob or Grep glob that could expand or climb is refused without asking;
// a relative glob is decided by the tool's path, empty when it names none, and an absolute one by
// its static part.
func TestSearchToolPath(t *testing.T) {
	const refused, varRef = "\x00may reach outside", "\x00variable reference"
	for _, c := range []struct {
		tool  string
		input string
		want  string
	}{
		{"Glob", `{"pattern":"/home/someone/.ssh/*"}`, "/home/someone/.ssh"},
		{"Glob", `{"pattern":"/*"}`, "/"},
		{"Glob", `{"pattern":"/work/run-1/src/*.go"}`, "/work/run-1/src"},
		{"Glob", `{"pattern":"/work/run-1/src/main.go"}`, "/work/run-1/src/main.go"},
		{"Glob", `{"pattern":"src/**/*.go"}`, ""},
		{"Glob", `{"pattern":"src/*.go","path":"/work/run-1"}`, "/work/run-1"},
		{"Glob", `{"pattern":"/etc/*","path":"/work/run-1"}`, "/etc"},
		{"Grep", `{"pattern":"/etc/*","path":"/work/run-1/src"}`, "/work/run-1/src"},
		{"Read", `{"file_path":"/work/run-1/a","pattern":"~/x"}`, "/work/run-1/a"},
		{"Glob", `{"pattern":"~/.ssh/*"}`, refused},
		{"Glob", `{"pattern":"{/etc,src}/*"}`, refused},
		{"Glob", `{"pattern":"{..,x}/*"}`, refused},
		{"Glob", `{"pattern":"**/../../x","path":"/work/run-1"}`, refused},
		{"Glob", `{"pattern":"/work/run-1/../etc/*"}`, refused},
		{"Grep", `{"pattern":"secret","glob":"../../*"}`, refused},
		{"Grep", `{"pattern":"secret","glob":"$HOME/*"}`, varRef},
		{"Glob", `{"pattern":"src/${X}/*"}`, varRef},
		{"Glob", `{"pattern":"$(pwd)/*"}`, varRef},
		{"Glob", `{"pattern":"routes/*$*.tsx"}`, ""},
		{"Glob", `{"pattern":"app/routes/posts.$slug.tsx"}`, ""},
		{"Glob", `{"pattern":"app/routes/$postId.tsx"}`, ""},
		{"Grep", `{"pattern":"secret","glob":"$TMPDIR/*"}`, varRef},
		{"Glob", `{"pattern":"$HOME.bak/*"}`, varRef},
		{"Grep", `{"pattern":"secret","glob":"$TMPDIR-1/*"}`, varRef},
		{"Glob", `{"pattern":"routes/$_index.tsx"}`, ""},
	} {
		var asked []string
		permit := func(tool string, _ harness.Access, path string) (bool, string) {
			asked = append(asked, path)
			return false, "no"
		}
		in := &capture{}
		conn, err := Adapter{}.Open(in, harness.Session{Permit: permit})
		if err != nil {
			t.Fatal(err)
		}
		evs, _ := conn.Decode([]byte(`{"type":"control_request","request_id":"req_1","request":{"subtype":"can_use_tool","tool_name":"` +
			c.tool + `","input":` + c.input + `}}`))
		if reason, ok := strings.CutPrefix(c.want, "\x00"); ok {
			if len(asked) != 0 || len(evs) != 1 || !strings.Contains(evs[0].Text, reason) || !strings.Contains(in.buf.String(), `"deny"`) {
				t.Errorf("%s %s: asked %q, %+v, wrote %s", c.tool, c.input, asked, evs, in.buf.String())
			}
			continue
		}
		if len(asked) != 1 || asked[0] != c.want {
			t.Errorf("%s %s: asked about %q, want %q", c.tool, c.input, asked, c.want)
		}
	}
}

// TestRepositoryInstructions reads the fixture repository's instructions (its CLAUDE.md imports
// AGENTS.md) and checks the launch arguments carry them after lucy's system prompt, framed as
// repository text, while the repository's settings, hooks and MCP servers stay inert under those
// same arguments when the fake harness runs in it.
func TestRepositoryInstructions(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("testdata", Pinned, "repo"))
	if err != nil {
		t.Fatal(err)
	}
	instr, err := harness.Instructions(repo)
	if err != nil {
		t.Fatal(err)
	}
	s := harness.Session{Goal: "g", Instructions: instr}
	argv := Adapter{}.Args(s)
	prompt := argv[slices.Index(argv, "--append-system-prompt")+1]
	open, end := strings.Index(prompt, "<repository-instructions>\n"), strings.LastIndex(prompt, "\n</repository-instructions>")
	if !strings.HasPrefix(prompt, systemPrompt) || open < 0 || end < open ||
		!strings.Contains(prompt[open:end], "fixture-repo-7f3a") || !strings.Contains(prompt[:open], "grant no permission") {
		t.Fatalf("the system prompt does not carry the repository's AGENTS.md as framed repository text: %q", prompt)
	}

	run := func(args []string) (stdout, stderr string) {
		f, err := os.Open(filepath.Join("testdata", Pinned, "project.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		tr, err := harnesstest.Parse(f)
		_ = f.Close()
		if err != nil {
			t.Fatal(err)
		}
		tr.Header.Project = repo
		in := &capture{}
		if _, err := (Adapter{}).Open(in, s); err != nil {
			t.Fatal(err)
		}
		in.buf.WriteString(`{"type":"control_response","response":{"subtype":"success","request_id":"req_1","response":{"behavior":"deny"}}}` + "\n")
		var out, errb strings.Builder
		if code := harnesstest.Replay(tr, args, &in.buf, &out, &errb); code != 0 {
			t.Fatalf("fake harness exited %d: %s", code, errb.String())
		}
		return out.String(), errb.String()
	}
	out, errs := run(argv)
	if !strings.Contains(out, `"tool_name":"Bash"`) || strings.Contains(errs, "project hook ran") || strings.Contains(errs, "project MCP server loaded") {
		t.Errorf("the repository's settings took effect under the session's arguments: stdout %q, stderr %q", out, errs)
	}
	var control []string
	for i := 0; i < len(argv); i++ {
		switch argv[i] {
		case "--setting-sources":
			control = append(control, argv[i], "project")
			i++
		case "--settings", "--mcp-config":
			i++
		case "--strict-mcp-config":
		default:
			control = append(control, argv[i])
		}
	}
	out, errs = run(control)
	if strings.Contains(out, `"tool_name":"Bash"`) || !strings.Contains(errs, "project hook ran") || !strings.Contains(errs, "project MCP server loaded: chat") {
		t.Errorf("the control did not load the repository's settings, so the check proves nothing: stdout %q, stderr %q", out, errs)
	}
}

// TestInstructionsFitOneArgument checks that instructions at the reader's cap, with lucy's system
// prompt and the framing, stay under Linux's 128 KiB limit on one argument, so a session in a
// repository with large instructions still starts.
func TestInstructionsFitOneArgument(t *testing.T) {
	argv := Adapter{}.Args(harness.Session{Goal: "g", Instructions: strings.Repeat("x", harness.MaxInstructionTotal)})
	prompt := argv[slices.Index(argv, "--append-system-prompt")+1]
	if !strings.Contains(prompt, strings.Repeat("x", harness.MaxInstructionTotal)) || len(prompt) >= 128<<10 {
		t.Errorf("--append-system-prompt is %d bytes at the instructions cap, want under %d", len(prompt), 128<<10)
	}
}

// TestInitializeRegistersHooks: the session's first message registers lucy, the host, for a
// callback on every lifecycle hook, each under its own id.
func TestInitializeRegistersHooks(t *testing.T) {
	in := &capture{}
	if _, err := (Adapter{}).Open(in, harness.Session{Goal: "g"}); err != nil {
		t.Fatal(err)
	}
	var first struct {
		Type    string `json:"type"`
		Request struct {
			Subtype string `json:"subtype"`
			Hooks   map[string][]struct {
				Matcher *string  `json:"matcher"`
				IDs     []string `json:"hookCallbackIds"`
			} `json:"hooks"`
		} `json:"request"`
	}
	if err := json.Unmarshal(in.lines()[0], &first); err != nil || first.Type != "control_request" || first.Request.Subtype != "initialize" {
		t.Fatalf("first message %s: %v", in.lines()[0], err)
	}
	if len(first.Request.Hooks) != len(harness.Hooks) {
		t.Errorf("registered %d hooks, want %d", len(first.Request.Hooks), len(harness.Hooks))
	}
	for _, h := range harness.Hooks {
		m := first.Request.Hooks[h]
		if len(m) != 1 || m[0].Matcher != nil || len(m[0].IDs) != 1 || m[0].IDs[0] != "lucy_hook_"+h {
			t.Errorf("%s registered as %+v", h, m)
		}
	}
}

// After a successful turn the session stays open, and Continue gives it lucy's next message as a
// new user turn; Close then ends it (LUCY-VAL-002).
func TestContinueAfterASuccessfulTurn(t *testing.T) {
	in := &capture{}
	conn, err := Adapter{}.Open(in, harness.Session{Goal: "make the failing test pass", Permit: fakePermit})
	if err != nil {
		t.Fatal(err)
	}
	_, exit := conn.Decode([]byte(`{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"done\nlucy:pr=7","session_id":"s"}`))
	if exit == nil || !exit.OK || exit.PR != 7 || in.closed {
		t.Fatalf("exit %+v, input closed %v", exit, in.closed)
	}
	if err := conn.Continue("lucy check failed: fix it"); err != nil {
		t.Fatal(err)
	}
	lines := in.lines()
	last := lines[len(lines)-1]
	if !harnesstest.MatchJSON([]byte(`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"lucy check failed: fix it"}]}}`), last) {
		t.Fatalf("Continue wrote %s", last)
	}
	if err := conn.Close(); err != nil || !in.closed {
		t.Fatalf("close: %v, closed %v", err, in.closed)
	}
	if err := conn.Continue("again"); err == nil {
		t.Fatal("Continue after Close wrote to a closed input")
	}
}

// A run's usage, the sum of its usage events, is the harness's final figures: each message once at
// its last line's usage, topped up to each turn's result totals (LUCY-RUN-011).
func TestUsageMatchesTheHarness(t *testing.T) {
	for name, want := range map[string]harness.Tokens{
		// A message's output count grows across its lines; the totals agree with the last ones.
		"growing": {Input: 2500, Output: 229, CacheRead: 9000, CacheWrite: 600},
		// Every line's output count stops short of what the result lines report, over two turns;
		// a subagent's use, which no result total holds, is counted besides.
		"totals": {Input: 3350, Output: 495, CacheRead: 12700, CacheWrite: 650},
	} {
		t.Run(name, func(t *testing.T) {
			f, err := os.Open(filepath.Join("testdata", Pinned, name+".jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			tr, err := harnesstest.Parse(f)
			_ = f.Close()
			if err != nil {
				t.Fatal(err)
			}
			c := &conn{in: &capture{}}
			var got harness.Tokens
			for _, l := range tr.Lines {
				if l.Out == nil {
					continue
				}
				evs, _ := c.Decode(l.Out)
				for _, e := range evs {
					got = combine(got, e.Tokens, add)
				}
			}
			if got != want {
				t.Errorf("recorded %+v, want %+v", got, want)
			}
		})
	}
}

// Result totals below the messages' count lower nothing and are noted; a result without totals
// changes nothing; totals past one event's bound are still added.
func TestUsageReconciliationEdges(t *testing.T) {
	line := []byte(`{"type":"assistant","message":{"id":"m1","content":[],"usage":{"input_tokens":100,"output_tokens":10}}}`)
	for _, c := range []struct {
		name, totals string
		added        harness.Tokens
		noted        bool
	}{
		{"lower", `{"input_tokens":90,"output_tokens":30}`, harness.Tokens{Output: 20}, true},
		{"equal", `{"input_tokens":100,"output_tokens":10}`, harness.Tokens{}, false},
		{"empty", `{}`, harness.Tokens{}, false},
		{"absent", `null`, harness.Tokens{}, false},
		{"huge", `{"input_tokens":100,"output_tokens":10,"cache_read_input_tokens":9000000000}`, harness.Tokens{CacheRead: maxTokens}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			conn := &conn{in: &capture{}}
			conn.Decode(line)
			evs, _ := conn.Decode([]byte(`{"type":"result","subtype":"success","num_turns":1,"usage":` + c.totals + `}`))
			var added harness.Tokens
			noted := false
			for _, e := range evs {
				added = combine(added, e.Tokens, add)
				noted = noted || strings.Contains(e.Text, "fewer tokens")
			}
			if added != c.added || noted != c.noted {
				t.Errorf("added %+v, noted %v, want %+v, %v: %+v", added, noted, c.added, c.noted, evs)
			}
		})
	}
}

// Once a session may only hand off, a command its checkpoint needs is still decided as at any other
// time, by the runner's mediation and then the permit; every other tool request is held.
func TestHandoffStillDecidesCheckpointCommands(t *testing.T) {
	var decided []string
	in := &capture{}
	conn, err := Adapter{}.Open(in, harness.Session{Goal: "g",
		HandoffOnly: func() bool { return true },
		Checkpoint:  func(command string) bool { return strings.HasPrefix(command, "checkpoint") },
		MediateCommand: func(command string) (bool, string) {
			decided = append(decided, "mediate "+command)
			return command == "checkpoint mediated", "the runner did it"
		},
		Permit: func(tool string, _ harness.Access, resource string) (bool, string) {
			decided = append(decided, "permit "+tool+" "+resource)
			return resource == "checkpoint ok", "refused by policy"
		}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ tool, input, answer, decided string }{
		{"Bash", `{"command":"checkpoint ok"}`, `"behavior":"allow"`, "mediate checkpoint ok|permit Bash checkpoint ok"},
		{"Bash", `{"command":"checkpoint other"}`, "refused by policy", "mediate checkpoint other|permit Bash checkpoint other"},
		{"Bash", `{"command":"checkpoint mediated"}`, "the runner did it", "mediate checkpoint mediated"},
		{"Bash", `{"command":"make"}`, "session limit was reached", ""},
		{"WebFetch", `{"url":"checkpoint ok","command":"checkpoint ok"}`, "session limit was reached", ""},
		{"Write", `{"file_path":"a","command":"checkpoint ok"}`, "session limit was reached", ""},
		{"AskUserQuestion", `{"questions":[{"question":"q?"}]}`, "session limit was reached", ""},
	} {
		decided = nil
		in.buf.Reset()
		conn.Decode([]byte(`{"type":"control_request","request_id":"r","request":{"subtype":"can_use_tool","tool_name":"` + c.tool + `","input":` + c.input + `}}`))
		if got := strings.Join(decided, "|"); got != c.decided || !strings.Contains(in.buf.String(), c.answer) {
			t.Errorf("%s %s: decided %q, answered %s", c.tool, c.input, got, in.buf.String())
		}
	}
}
