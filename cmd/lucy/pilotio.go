//go:build unix

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/pilotio"
)

const pilotIOUsage = `Usage:
  lucy pilot-io --socket <path> -- <program> [args...]

Runs inside an org's berth container as a run's Pilot process (D16): the runner on the host starts
it through berth, never by hand. It dials the run's I/O socket, mounted into the container, sends
its berth placement token (the file BERTH_PLACEMENT_FILE names) and waits. Only once the runner
verified where it runs does it start the program, and it relays the program's stdin, stdout and
stderr, its exit code and a stop, over that socket. A refused placement starts nothing and exits
126. The program gets the shim's environment without BERTH_PLACEMENT_FILE.
`

// pilotIODial is how the shim reaches the socket; a variable for tests.
var pilotIODial = func(path string) (net.Conn, error) { return net.DialTimeout("unix", path, 10*time.Second) }

func runPilotIO(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pilot-io", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	if code, ok := parseFlagsAllowingArgs(fs, args, pilotIOUsage, "lucy pilot-io --help", stdout, stderr); !ok {
		return code
	}
	argv := fs.Args()
	if *sock == "" || len(argv) == 0 {
		fmt.Fprint(stderr, "error: lucy pilot-io needs --socket and, after --, the program to run\nhelp: run `lucy pilot-io --help`\n")
		return 2
	}
	tokenFile := os.Getenv("BERTH_PLACEMENT_FILE")
	if tokenFile == "" {
		fmt.Fprint(stderr, "error: BERTH_PLACEMENT_FILE is not set: berth starts a Pilot's process with a placement token\n")
		return 126
	}
	b, err := os.ReadFile(tokenFile) // #nosec G304 -- the placement token's file, as berth names it
	if err != nil {
		fmt.Fprintf(stderr, "error: the placement token: %v\n", err)
		return 126
	}
	c, err := pilotIODial(*sock)
	if err != nil {
		fmt.Fprintf(stderr, "error: the run's I/O socket: %v\n", err)
		return 126
	}
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "BERTH_PLACEMENT_FILE=") })
	code, err := pilotio.RunShim(context.Background(), c, strings.TrimSpace(string(b)), argv, env)
	switch {
	case errors.Is(err, pilotio.ErrRefused):
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 126
	case err != nil:
		fmt.Fprintf(stderr, "error: %v\n", err)
		return max(code, 1)
	}
	return code
}
