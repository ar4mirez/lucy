package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/runner"
)

const replayUsage = `Usage:
  lucy replay <org>/<run> [--recorder-dir <dir>] [--json]

Shows a run's session as its flight recorder kept it (LUCY-OPS-004): every line its program
wrote, its harness's protocol included, redacted as it was recorded, each with the time since
the first line and whether it came on standard output or standard error (a program run without a
harness writes both to one pipe, so all its lines are out). It reads the recording
on this machine only (recorder/<org>/<run>.jsonl in lucy's state directory, or --recorder-dir),
never through the daemon or --remote, and changes nothing. A recording is kept 14 days and holds
at most 16 MiB of a run; past that it says the recording was truncated.

  --json   prints the recording's lines as they are stored

What lucy recorded about the run itself is in lucy events --run <org>/<run>.
`

// recordingsDir is where runners keep their flight recorders: dir, else recorder/ in lucy's state
// directory.
func recordingsDir(dir string) (string, error) {
	if dir == "" {
		state, err := eventstore.StateDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(state, "recorder")
	}
	return filepath.Abs(dir)
}

func runReplay(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("replay", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dirFlag := flags.String("recorder-dir", "", "")
	asJSON := flags.Bool("json", false, "")
	if code, ok := parseFlagsAllowingArgs(flags, args, replayUsage, "lucy replay --help", stdout, stderr); !ok {
		return code
	}
	target := flags.Arg(0)
	if flags.NArg() > 1 { // flags may follow <org>/<run> too
		if err := flags.Parse(flags.Args()[1:]); err != nil {
			fmt.Fprintf(stderr, "error: %v\nhelp: run `lucy replay --help`\n", err)
			return 2
		}
		if flags.NArg() > 0 {
			fmt.Fprint(stderr, "error: lucy replay needs one <org>/<run>, such as acme/f1#2\nhelp: run `lucy replay --help`\n")
			return 2
		}
	} else if flags.NArg() == 0 {
		target = ""
	}
	org, run, ok := strings.Cut(target, "/")
	if !ok || org == "" || run == "" || strings.ContainsAny(run, `/\`) || strings.HasPrefix(org, ".") || strings.HasPrefix(run, ".") {
		fmt.Fprint(stderr, "error: lucy replay needs one <org>/<run>, such as acme/f1#2\nhelp: run `lucy replay --help`\n")
		return 2
	}
	dir, err := recordingsDir(*dirFlag)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	path := runner.RecordingPath(dir, org, run)
	f, err := os.Open(path) // #nosec G304 -- a run's recording under the recorder directory, named from a checked <org>/<run>
	if errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(stderr, "error: no recording of %s/%s in %s\nhelp: recordings are kept 14 days, on the machine the run's runner ran on\n", org, run, untrusted(dir))
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	defer f.Close() //nolint:errcheck // read-only
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var start time.Time
	lines, truncated := 0, false
	if !*asJSON {
		fmt.Fprintf(stdout, "recording: %s\n", untrusted(path))
	}
	for sc.Scan() {
		if *asJSON {
			fmt.Fprintln(stdout, sc.Text())
			continue
		}
		var r runner.Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			fmt.Fprintf(stderr, "error: line %d of the recording does not read: %v\n", lines+1, err)
			return 1
		}
		if r.Truncated {
			truncated = true
			continue
		}
		if start.IsZero() {
			start = r.Time
		}
		lines++
		fmt.Fprintf(stdout, "+%s %s %s\n", r.Time.Sub(start).Truncate(time.Millisecond), r.Stream, untrusted(r.Line))
	}
	if err := sc.Err(); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if !*asJSON {
		fmt.Fprintf(stdout, "lines: %d\n", lines)
		if truncated {
			fmt.Fprint(stdout, "truncated: the run wrote more than the recorder keeps; the rest was not recorded\n")
		}
	}
	return 0
}
