package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/ar4mirez/lucy/internal/harness/claudecode"
	"github.com/ar4mirez/lucy/internal/preflight"
)

// fakeMiseScript is mise as far as lucy preflight uses it. It records each call with the mise
// directories it was given, keeps what it installed in its data directory, and installs each
// program as a script that prints Claude Code's pinned version.
const fakeMiseScript = `#!/bin/sh
echo "$* | data=$MISE_DATA_DIR global=$MISE_GLOBAL_CONFIG_FILE pwd=$(pwd)" >> "$HOME/mise-calls.log"
case "$1" in
--version) echo "2026.11.12 linux-x64 (2026-11-21)" ;;
ls) printf '{'; [ -f "$MISE_DATA_DIR/installed" ] && paste -sd, "$MISE_DATA_DIR/installed" | tr -d '\n'; printf '}\n' ;;
install) mkdir -p "$MISE_DATA_DIR/installs"; printf '"%s":[{"version":"%s"}]\n' "${2%@*}" "${2##*@}" >> "$MISE_DATA_DIR/installed" ;;
which) [ "$2" = --tool ] || exit 4; p="$MISE_DATA_DIR/installs/$4"; printf '#!/bin/sh\necho "PINNED (Claude Code)"\n' > "$p"; chmod 700 "$p"; echo "$p" ;;
*) exit 3 ;;
esac
`

func TestPreflightInstall(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "fakebin")
	if err := os.MkdirAll(fake, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fake, "mise"), []byte(strings.ReplaceAll(fakeMiseScript, "PINNED", claudecode.Pinned)), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fake+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
	t.Setenv("HOME", dir)
	for k, v := range map[string]string{"XDG_DATA_HOME": "data", "XDG_STATE_HOME": "state", "XDG_CONFIG_HOME": "config", "XDG_RUNTIME_DIR": "run"} {
		t.Setenv(k, filepath.Join(dir, v))
	}
	// The user's own mise config, which lucy must never touch.
	userCfg := filepath.Join(dir, "config", "mise", "config.toml")
	if err := os.MkdirAll(filepath.Dir(userCfg), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userCfg, []byte("[tools]\nnode = \"20\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	space := preflight.SpaceIn(filepath.Join(dir, "data", "lucy"))
	oldIn, oldTerm := stdin, stdinIsTerminal
	t.Cleanup(func() { stdin, stdinIsTerminal = oldIn, oldTerm })
	run := func(input string, terminal bool, args ...string) (int, string) {
		stdin, stdinIsTerminal = strings.NewReader(input), func() bool { return terminal }
		var out, errb bytes.Buffer
		code := runPreflight(args, &out, &errb)
		return code, out.String() + errb.String()
	}

	// Not on a terminal and no --yes: the plan, and nothing changed.
	code, out := run("", false)
	if code != 0 || !strings.Contains(out, "berth,,awaiting") || !strings.Contains(out, "claude-code,"+claudecode.Pinned+",install") ||
		!strings.Contains(out, "nothing installed") || !strings.Contains(out, "lucy preflight --yes") {
		t.Fatalf("plan only: %d %s", code, out)
	}
	if _, err := os.Stat(space.Home); !os.IsNotExist(err) {
		t.Fatalf("the plan created lucy's space: %v", err)
	}
	// On a terminal, anything but yes changes nothing.
	if code, out = run("n\n", true); code != 0 || !strings.Contains(out, "[y/N]") || !strings.Contains(out, "nothing installed") {
		t.Fatalf("declined: %d %s", code, out)
	}
	if _, err := os.Stat(space.Home); !os.IsNotExist(err) {
		t.Fatal("declining created lucy's space")
	}
	// Ctrl-C at the prompt aborts at once, installing nothing.
	stdin, stdinIsTerminal = interruptingReader{}, func() bool { return true }
	var out2 bytes.Buffer
	if code := runPreflight(nil, &out2, io.Discard); code != 130 || !strings.Contains(out2.String(), "nothing installed: interrupted") {
		t.Fatalf("interrupted: %d %s", code, out2.String())
	}
	if _, err := os.Stat(space.Home); !os.IsNotExist(err) {
		t.Fatal("an interrupted prompt created lucy's space")
	}
	// Yes on a terminal installs the required tools.
	if code, out = run("y\n", true); code != 0 || !strings.Contains(out, "installed 1 tools") { // claude-code: no berth is pinned yet
		t.Fatalf("yes: %d %s", code, out)
	}
	// --yes adds an optional tool and what it needs; the rest is present.
	if code, out = run("", false, "--with", "lavish-axi", "--yes"); code != 0 || !strings.Contains(out, "berth,,awaiting") ||
		!strings.Contains(out, "node,26.13.1,install") || !strings.Contains(out, "installed 2 tools") {
		t.Fatalf("--with: %d %s", code, out)
	}
	if code, out = run("", false, "--with", "lavish-axi"); code != 0 || !strings.Contains(out, "nothing to install") {
		t.Fatalf("again: %d %s", code, out)
	}
	for _, bin := range []string{"claude", "node", "npm", "npx", "lavish-axi"} {
		if _, err := os.Readlink(filepath.Join(space.Bin, bin)); err != nil {
			t.Errorf("bin/%s: %v", bin, err)
		}
	}
	// A deleted link plans "link", asks as an install does, and is relinked.
	claudeLink := filepath.Join(space.Bin, "claude")
	if err := os.Remove(claudeLink); err != nil {
		t.Fatal(err)
	}
	if code, out = run("", false); code != 0 || !strings.Contains(out, "claude-code,"+claudecode.Pinned+",link") || !strings.Contains(out, "nothing installed") {
		t.Fatalf("link without --yes: %d %s", code, out)
	}
	if code, out = run("y\n", true); code != 0 || !strings.Contains(out, "berth,,awaiting") || !strings.Contains(out, "installed 0 tools, relinked 1") {
		t.Fatalf("relink: %d %s", code, out)
	}
	if _, err := os.Readlink(claudeLink); err != nil {
		t.Fatalf("bin/claude: %v", err)
	}
	// A regular file there is refused, never removed; moved away, the next run links it.
	if err := os.Remove(claudeLink); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeLink, []byte("mine"), 0o700); err != nil {
		t.Fatal(err)
	}
	if code, out = run("", false, "--yes"); code != 1 || !strings.Contains(out, "not a link lucy made") {
		t.Fatalf("a file in bin: %d %s", code, out)
	}
	if b, _ := os.ReadFile(claudeLink); string(b) != "mine" {
		t.Fatal("the file in bin was changed")
	}
	if err := os.Rename(claudeLink, filepath.Join(dir, "claude.mine")); err != nil {
		t.Fatal(err)
	}
	if code, out = run("", false, "--yes"); code != 0 || !strings.Contains(out, "claude-code,"+claudecode.Pinned+",link") || !strings.Contains(out, "relinked 1") {
		t.Fatalf("after moving the file away: %d %s", code, out)
	}
	if code, out = run("", false); code != 0 || !strings.Contains(out, "nothing to install") {
		t.Fatalf("linked: %d %s", code, out)
	}
	// Every mise call ran in lucy's space, with lucy's own config.
	calls, err := os.ReadFile(filepath.Join(dir, "mise-calls.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
		if strings.HasPrefix(line, "--version") {
			continue
		}
		want := "| data=" + filepath.Join(space.Home, "data") + " global=" + space.ConfigFile() + " pwd="
		if !strings.Contains(line, want) {
			t.Errorf("a mise call outside lucy's space: %s", line)
		}
	}
	if b, _ := os.ReadFile(userCfg); string(b) != "[tools]\nnode = \"20\"\n" {
		t.Errorf("the user's mise config changed: %q", b)
	}
	// lucy preflight --check finds what it installed: berth awaiting its release (a warning), Claude Code by
	// running it from lucy's bin directory.
	code, out = run("", false, "--check", "--json")
	var rs []preflight.Result
	if err := json.Unmarshal([]byte(out[:strings.LastIndex(out, "]")+1]), &rs); err != nil {
		t.Fatalf("%v: %d %s", err, code, out)
	}
	m := map[string]preflight.Result{}
	for _, r := range rs {
		m[r.Area+"/"+r.ID] = r
	}
	if m["inventory/berth"].Status != preflight.Warn || m["inventory/claude-code"].Status != preflight.Pass ||
		m["invariants/tools-dir"].Status != preflight.Pass || m["invariants/bin-dir"].Status != preflight.Pass {
		t.Errorf("check after install: %+v %+v %+v %+v", m["inventory/berth"], m["inventory/claude-code"], m["invariants/tools-dir"], m["invariants/bin-dir"])
	}
}

func TestPreflightInstallNeedsMise(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", filepath.Join(dir, "none"))
	t.Setenv("HOME", dir)
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	var errb bytes.Buffer
	if code := runPreflight([]string{"--yes"}, io.Discard, &errb); code != 1 || !strings.Contains(errb.String(), "never installs mise itself") {
		t.Fatalf("%d %s", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "data", "lucy", "mise")); !os.IsNotExist(err) {
		t.Fatal("lucy's space was created without mise")
	}
}

// interruptingReader is a terminal where the owner presses Ctrl-C at the prompt and never answers.
type interruptingReader struct{}

func (interruptingReader) Read([]byte) (int, error) {
	_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
	select {}
}
