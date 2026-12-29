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
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/ar4mirez/lucy/internal/gitsock"
	"github.com/ar4mirez/lucy/internal/pilotio"
	"github.com/ar4mirez/lucy/internal/runner"
)

const pilotIOUsage = `Usage:
  lucy pilot-io --socket <path> [--checkout-root <work> --checkout-dir <dir>] [--run-env] [--retain-checkout] --
    <program> [args...]

Runs inside an org's berth container as a run's Pilot process: the runner on the host starts
it through berth, never by hand. It dials the run's I/O socket, mounted into the container, sends
its berth placement token (the file BERTH_PLACEMENT_FILE names) and waits. Only once the runner
verified where it runs does it start the program, and it relays the program's stdin, stdout and
stderr, its exit code and a stop, over that socket. A refused placement starts nothing and exits
126. The program gets the shim's environment without BERTH_PLACEMENT_FILE, and the run's
LUCY_RUN_* variables, which the runner sends over the socket once it verified the placement: berth
is never given them, so its credential check does not read a flight's name or goal. --run-env says
the runner does so; a lucy without the flag refuses it rather than drop them.
For a Pilot with a checkout, the shim reserves the directory named for the run and generation
under --checkout-root after placement, first removing those earlier runs' Pilots left there. It
removes the directory after the program exits, and reports a refusal without changing the exit.
`

func runPilotIO(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pilot-io", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	root := fs.String("checkout-root", "", "")
	dir := fs.String("checkout-dir", "", "")
	retain := fs.Bool(strings.TrimPrefix(pilotio.RetainCheckoutFlag, "--"), false, "")
	fs.Bool(strings.TrimPrefix(pilotio.RunEnvFlag, "--"), false, "")
	if code, ok := parseFlagsAllowingArgs(fs, args, pilotIOUsage, "lucy pilot-io --help", stdout, stderr); !ok {
		return code
	}
	argv := fs.Args()
	if *sock == "" || len(argv) == 0 {
		fmt.Fprint(stderr, "error: lucy pilot-io needs --socket and, after --, the program to run\nhelp: run `lucy pilot-io --help`\n")
		return 2
	}
	var checkout *pilotio.Checkout
	if *root != "" || *dir != "" {
		if *root == "" || *dir == "" {
			fmt.Fprintln(stderr, "error: a Pilot checkout needs both --checkout-root and --checkout-dir")
			return 2
		}
		checkout = &pilotio.Checkout{Root: *root, Dir: *dir, Retain: *retain, NameFrom: runner.PilotCheckoutNameFrom}
		if *retain {
			checkout.NameFrom = func(env []string) (string, error) {
				name, err := runner.PilotCheckoutNameFrom(env)
				return name + pilotio.RetainedCheckoutSuffix, err
			}
		}
	}
	tokenFile := os.Getenv("BERTH_PLACEMENT_FILE")
	if tokenFile == "" {
		fmt.Fprint(stderr, "error: BERTH_PLACEMENT_FILE is not set: berth starts a Pilot's process with a placement token\n")
		return 126
	}
	b, err := os.ReadFile( // #nosec G703 -- the placement token's file, as berth names it; only read
		tokenFile, // #nosec G304 -- the placement token's file, as berth names it; only read
	)
	if err != nil {
		fmt.Fprintf(stderr, "error: the placement token: %v\n", err)
		return 126
	}
	c, err := net.DialTimeout("unix", *sock, 10*time.Second)
	if err != nil {
		fmt.Fprintf(stderr, "error: the run's I/O socket: %v\n", err)
		return 126
	}
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "BERTH_PLACEMENT_FILE=") })
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	code, err := pilotio.RunShim(ctx, c, strings.TrimSpace(string(b)), argv, env, checkout)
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

const pilotCheckoutUsage = `Usage:
  lucy pilot-checkout --git <socket> --dir <dir> [--prepared] -- <program> [args...]
  lucy pilot-checkout --relay

Runs inside an org's berth container, as the program lucy pilot-io starts once the runner verified
the Pilot process's placement: the runner names it, never by hand. It clones the run's base
from the run's git socket, mounted into the container, into dir, which must not exist yet. The
shim may instead reserve an empty dir and pass --prepared. The checkout's remote is the socket,
through lucy git-relay, so the Pilot fetches the base and pushes
its branch there and nowhere else. Then it becomes the program, working in the checkout.

--relay only prints the path of this lucy, the relay such a checkout's remote names. The runner
asks it of a run's placement probe and registers it with berth.
`

func runPilotCheckout(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet(gitsock.CheckoutCommand, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("git", "", "")
	dir := fs.String("dir", "", "")
	prepared := fs.Bool(strings.TrimPrefix(gitsock.PreparedFlag, "--"), false, "")
	relay := fs.Bool(strings.TrimPrefix(gitsock.RelayFlag, "--"), false, "")
	if code, ok := parseFlagsAllowingArgs(fs, args, pilotCheckoutUsage, "lucy pilot-checkout --help", stdout, stderr); !ok {
		return code
	}
	argv := fs.Args()
	if *relay && *sock == "" && *dir == "" && len(argv) == 0 {
		self, err := os.Executable()
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, self)
		return 0
	}
	if *relay || *sock == "" || *dir == "" || len(argv) == 0 || argv[0] == "" {
		fmt.Fprint(stderr, "error: lucy pilot-checkout needs --git, --dir and, after --, the program to run\nhelp: run `lucy pilot-checkout --help`\n")
		return 2
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	if *prepared {
		err = gitsock.CheckoutPrepared(ctx, self, *sock, *dir, stderr)
	} else {
		err = gitsock.Checkout(ctx, self, *sock, *dir, stderr)
	}
	stop()
	if err == nil {
		err = execIn(*dir, argv)
	}
	fmt.Fprintf(stderr, "error: %v\n", err)
	return 1
}

// execIn becomes argv, working in dir; it returns only when it could not.
func execIn(dir string, argv []string) error {
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return err
	}
	if err := os.Chdir(dir); err != nil {
		return err
	}
	return syscall.Exec(path, argv, os.Environ()) // #nosec G204 -- the Pilot's program, as the runner named it to berth
}
