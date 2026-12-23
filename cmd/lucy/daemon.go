package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/config"
	"github.com/ar4mirez/lucy/internal/daemon"
)

const daemonUsage = `Usage:
  lucy daemon [--socket <path>] [--db <path>] [--resources <dir>] [--dispatch] [--supervise]   run the daemon in the foreground
  lucy daemon stop [--socket <path>]                                                           ask the running daemon to stop

By default, the daemon serves lucy's API on a Unix socket ($XDG_RUNTIME_DIR/lucy/lucy.sock,
0600 in a 0700 directory, refusing other users). It opens the event store at
$XDG_DATA_HOME/lucy/lucy.db unless --db names another file. At start it loads the spec
resources in $XDG_CONFIG_HOME/lucy/resources (or --resources) the way ` + "`lucy config validate`" + `
does and records their status in the event store; refused resources are recorded, not
admitted. Stop it with Ctrl-C, SIGTERM or ` + "`lucy daemon stop`" + `.

The daemon hosts the Tower and steps the flights in its log, but dispatches a Ready Flight only
when started with --dispatch. Without it, a Ready Flight that nothing flies shows Dispatched
False / DispatchDisabled, and a flight the Tower is already flying from its log shows InFlight.
When a Flight's Runway names a repository, --dispatch accepts a local fixture under lucy's data
directory or the system temp directory, as before. A real repository passes only through the
takeover gate (D17): the Flight's spec.class must be held for that Runway in ` + "`lucy takeover ls`" + `,
at the remote recorded when it was taken, and the gate is read again at checkout, push, proof
and merge. At each dispatch of a held class the daemon re-checks its shadow and bench evidence
and suspends the class when it regresses. Only a local fixture runs on the host runner.

An org whose Airspace opts in with spec.supervisor gets lucy's built-in safety rules and its own
rules (spec.supervisor.rules) with no flag: they call nothing and spend nothing. --supervise arms
its models too, when it names them (its gateway route for model calls, a small and a large model,
and a daily token budget); off by default, and both are needed. It only suggests answers to a Pilot's questions, shown in
` + "`lucy questions`" + `; only you answer them. Its model calls go through the org's credential gateway
at $XDG_RUNTIME_DIR/lucy/gateway/<org>.sock. For example, start the gateway with
` + "`lucy gateway --org example-org`" + `. The gateway holds the key. A spent daily budget, a refused
call or an error leaves the question to you.
` + "`lucy status`" + ` shows each org's tokens today against its budget.
`

// signalContext is swapped in tests.
var signalContext = defaultSignalContext

func defaultSignalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func runDaemon(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "stop" {
		return runDaemonStop(args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	db := fs.String("db", "", "")
	resources := fs.String("resources", "", "")
	dispatch := fs.Bool("dispatch", false, "")
	supervise := fs.Bool("supervise", false, "")
	if code, ok := parseFlags(fs, args, daemonUsage, "lucy daemon --help", stdout, stderr); !ok {
		return code
	}
	cfg, err := config.LoadDefault()
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\nhelp: fix config.toml, or remove it to use the defaults\n", err)
		return 2
	}
	ctx, cancel := signalContext()
	defer cancel()
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	err = daemon.Run(ctx, daemon.Options{SocketPath: *sock, DBPath: *db, ResourcesDir: *resources, Dispatch: *dispatch, Supervise: *supervise,
		RemoteListen: cfg.Remote.Listen, Traces: cfg.Telemetry.Traces, TraceCollector: cfg.Telemetry.Collector, Version: version, Log: log})
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		if errors.Is(err, daemon.ErrAlreadyRunning) {
			fmt.Fprint(stderr, "help: check it with `lucy status`, or stop it with `lucy daemon stop`\n")
		}
		return 1
	}
	return 0
}

func runDaemonStop(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("daemon stop", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	if code, ok := parseFlags(fs, args, daemonUsage, "lucy daemon --help", stdout, stderr); !ok {
		return code
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	if _, err := c.Shutdown(ctx); err != nil {
		return callFailed(err, c, stderr)
	}
	fmt.Fprintln(stdout, "daemon: stopping")
	return 0
}

// parseFlags parses args; ok is false when the caller should return code (help shown, or a usage
// error reported).
func parseFlags(fs *flag.FlagSet, args []string, usage, helpCmd string, stdout, stderr io.Writer) (int, bool) {
	if code, ok := parseFlagsAllowingArgs(fs, args, usage, helpCmd, stdout, stderr); !ok {
		return code, false
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "error: unexpected argument %q\nhelp: run `%s`\n", fs.Arg(0), helpCmd)
		return 2, false
	}
	return 0, true
}

// parseFlagsAllowingArgs parses flags like parseFlags and leaves the arguments after them to the
// caller. A flag the command defines that stands after the first argument is read too, as if it
// stood before: the arguments are the same without it. It is never left among them, where it would
// be taken as text or a name and its value lost (a --socket there once sent an answer to the
// default daemon). A -- ends the flags: what follows is left as it is.
func parseFlagsAllowingArgs(fs *flag.FlagSet, args []string, usage, helpCmd string, stdout, stderr io.Writer) (int, bool) {
	if code, ok := parseFlagSet(fs, args, usage, helpCmd, stdout, stderr); !ok {
		return code, false
	}
	rest := fs.Args()
	if len(args) > len(rest) && args[len(args)-len(rest)-1] == "--" {
		return 0, true
	}
	late, kept, missing := splitLateFlags(fs, rest)
	if missing != "" {
		fmt.Fprintf(stderr, "error: flag needs an argument: %s\nhelp: run `%s`\n", missing, helpCmd)
		return 2, false
	}
	if len(late) == 0 {
		return 0, true
	}
	// Read the late flags, then the arguments they were among, which "--" shields from a second read.
	return parseFlagSet(fs, append(late, append([]string{"--"}, kept...)...), usage, helpCmd, stdout, stderr)
}

// splitLateFlags splits args (what is left after a command's flags) into the flags fs defines,
// with the values they take, and the other arguments in their order. A "--" and what follows it
// stay with the other arguments. missing names a flag that takes a value and has none.
func splitLateFlags(fs *flag.FlagSet, args []string) (late, kept []string, missing string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return late, append(kept, args[i:]...), ""
		}
		name, _, hasValue := strings.Cut(strings.TrimLeft(a, "-"), "=")
		f := fs.Lookup(name)
		if !strings.HasPrefix(a, "-") || name == "" || f == nil {
			kept = append(kept, a)
			continue
		}
		late = append(late, a)
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); !hasValue && !(ok && b.IsBoolFlag()) {
			if i+1 >= len(args) {
				return nil, nil, a
			}
			i++
			late = append(late, args[i])
		}
	}
	return late, kept, ""
}

// parseFlagSet parses flags and leaves the arguments after them, flags among them, to the caller,
// which parses those again.
func parseFlagSet(fs *flag.FlagSet, args []string, usage, helpCmd string, stdout, stderr io.Writer) (int, bool) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0, false
		}
		fmt.Fprintf(stderr, "error: %v\nhelp: run `%s`\n", err, helpCmd)
		return 2, false
	}
	return 0, true
}

// remoteTarget is the paired remote daemon lucy --remote <name> names for this run; empty for the
// local socket.
var remoteTarget string

// socketsTried is every socket path the last dial looked at for the daemon when --socket named
// none; callFailed lists them when no daemon answers. socketsMu guards it: tests run the CLI from
// more than one goroutine at once.
var (
	socketsMu    sync.Mutex
	socketsTried []string
)

// dial returns a client for the socket (the default when empty), or nil and an exit code.
func dial(sock string, stderr io.Writer) (*client.Client, int) {
	if remoteTarget != "" {
		return dialRemote(remoteTarget, stderr)
	}
	var tried []string
	defer func() {
		socketsMu.Lock()
		socketsTried = tried
		socketsMu.Unlock()
	}()
	if sock == "" {
		var err error
		if sock, tried, err = daemon.ClientSocket(); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return nil, 1
		}
	}
	return client.New(sock, "lucy-cli", version), 0
}

// callFailed reports a failed API call in the CLI's error format and returns exit code 1.
func callFailed(err error, c *client.Client, stderr io.Writer) int {
	var ae *api.Error
	switch {
	case errors.Is(err, client.ErrNotRunning):
		socketsMu.Lock()
		tried := socketsTried
		socketsMu.Unlock()
		if len(tried) > 1 {
			fmt.Fprintf(stderr, "error: lucy daemon is not running (no daemon at %s)\nhelp: start it with `lucy daemon`; to reach one started in another environment, set XDG_RUNTIME_DIR to its runtime directory or pass --socket\n",
				strings.Join(tried, " or "))
			return 1
		}
		fmt.Fprintf(stderr, "error: lucy daemon is not running (no daemon at %s)\nhelp: start it with `lucy daemon`\n", c.Socket())
	case errors.As(err, &ae):
		fmt.Fprintf(stderr, "error: %s (%s)\n", ae.Message, ae.Code.Kind())
		if ae.Data != nil && ae.Data.Help != "" {
			fmt.Fprintf(stderr, "help: %s\n", ae.Data.Help)
		}
	default:
		fmt.Fprintf(stderr, "error: %v\n", err)
	}
	return 1
}
