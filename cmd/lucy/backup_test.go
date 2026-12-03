package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/testenv"
)

// The oracle is LUCY-OPS-003 and the backup decision: backups go into lucy's state directory, and
// lucy backup takes, lists and copies them; --to copies only to a directory the owner names, never
// inside lucy's own directories or one others can write.
func TestBackups(t *testing.T) {
	testenv.Isolate(t)
	dir := shortTempDir(t)
	sock := filepath.Join(dir, "run", "lucy.sock")
	state := filepath.Join(dir, "state")
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	ctx, cancel := context.WithCancel(context.Background())
	signalContext = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	t.Cleanup(func() {
		cancel()
		signalContext = defaultSignalContext
	})
	var daemonErr bytes.Buffer
	go run([]string{"daemon", "--socket", sock, "--db", filepath.Join(dir, "data", "lucy.db")}, &bytes.Buffer{}, &daemonErr)
	backups := filepath.Join(state, "lucy", "backups")
	// The daemon's own first backup waits a minute after start, so this one is taken on request.
	deadline := time.Now().Add(10 * time.Second)
	var code int
	var out, errOut string
	for {
		code, out, errOut = lucy("backup", "--socket", sock)
		if code == 0 || time.Now().After(deadline) {
			break // the daemon may still be starting
		}
		time.Sleep(50 * time.Millisecond)
	}
	if code != 0 || !strings.Contains(out, "verified: yes\n") {
		t.Fatalf("backup: %d %q %q %s", code, out, errOut, daemonErr.String())
	}
	code, out, errOut = lucy("backup", "ls", "--socket", sock)
	if code != 0 || len(regexp.MustCompile(`(?m)^  (lucy-\S+\.db),`).FindAllString(out, -1)) != 1 {
		t.Fatalf("backup ls: %d %q %q", code, out, errOut)
	}
	if !strings.Contains(out, "dir: "+backups+"\n") {
		t.Fatalf("backup ls: %q", out)
	}
	if fi, err := os.Stat(backups); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("the backups directory %v %v", fi, err)
	}
	// --to: only a directory that only its owner can write, outside lucy's own.
	open := filepath.Join(dir, "open")
	if err := os.Mkdir(open, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	for bad, why := range map[string]string{
		open:                          "others can write to " + open,
		backups:                       "is inside lucy's own",
		filepath.Join(dir, "data"):    "is inside lucy's own",
		filepath.Join(dir, "missing"): "does not exist",
	} {
		if code, _, errOut := lucy("backup", "--socket", sock, "--to", bad); code == 0 || !strings.Contains(errOut, "error:") || !strings.Contains(errOut, why) {
			t.Errorf("--to %s: %d %q", bad, code, errOut)
		}
	}
	dest := filepath.Join(dir, "offsite")
	if err := os.Mkdir(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	// The copy is reported under the destination's real path; a temporary directory can be reached
	// through a link (on macOS, /var is /private/var).
	realDest, err := filepath.EvalSymlinks(dest)
	if err != nil {
		t.Fatal(err)
	}
	code, out, errOut = lucy("backup", "--socket", sock, "--to", dest)
	if code != 0 || !strings.Contains(out, "to: "+realDest+"/lucy-") {
		t.Fatalf("--to: %d %q %q", code, out, errOut)
	}
	entries, err := os.ReadDir(dest)
	if err != nil || len(entries) != 1 {
		t.Fatalf("offsite %v %v", entries, err)
	}
	if fi, _ := entries[0].Info(); fi.Mode().Perm() != 0o600 {
		t.Fatalf("the copy's mode %v", fi.Mode())
	}
	// The same backup again is refused clearly, and the copy there is left as it was.
	code, _, errOut = lucy("backup", "--socket", sock, "--to", dest)
	if code == 0 || !strings.Contains(errOut, "this backup is already at "+filepath.Join(realDest, entries[0].Name())) {
		t.Fatalf("a second --to: %d %q", code, errOut)
	}
}
