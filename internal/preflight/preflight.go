// Package preflight is `lucy preflight --check` (LUCY-OPS-002, LUCY-SEC-007): read-only checks of
// what lucy needs and how the machine is set up. It never runs sudo, never installs or changes
// anything, and never starts, stops or changes a container: a tool is checked by its binary only,
// and an org's container is inspected through its Sandbox provider's read-only calls. A probe that
// would need root reports unknown, with the command for the owner to run.
package preflight

import (
	"context"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Status is a check's outcome.
type Status string

// Statuses. Only fail makes lucy preflight --check exit non-zero.
const (
	Pass    Status = "pass"
	Warn    Status = "warn"    // a baseline not met, or something to look at; lucy still works
	Fail    Status = "fail"    // lucy cannot work as intended until it is fixed
	Unknown Status = "unknown" // could not be checked without root or a running daemon
)

// Result is one check.
type Result struct {
	Area   string `json:"area"` // inventory, invariants, incidents, containers, egress, checkouts or host
	ID     string `json:"id"`
	Status Status `json:"status"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"` // what to do, or the command to run, when not pass
}

// Env is everything a check reads. Tests give fakes; lucy gives the real machine.
type Env struct {
	GOOS string
	Euid int
	// LookPath finds a program on PATH.
	LookPath func(name string) (string, error)
	// Run runs a program with arguments, no shell, and returns its combined output.
	Run func(ctx context.Context, name string, args ...string) (string, error)
	// Lstat and ReadFile read the filesystem.
	Lstat    func(path string) (os.FileInfo, error)
	ReadFile func(path string) ([]byte, error)
	ReadDir  func(path string) ([]os.DirEntry, error)
	// Owner returns a file's owner uid, ok false when the OS does not say.
	Owner func(fi os.FileInfo) (int, bool)
	// Now is the time.
	Now func() time.Time
	// Dirs are lucy's own paths.
	Dirs Dirs
	// RemoteListen is config.toml's [remote] listen; RemoteErr is set when config.toml did not load.
	RemoteListen []string
	RemoteErr    error
	// Daemon reads the running daemon; nil when none answers on the socket, and then DaemonErr is
	// why status.get failed.
	Daemon    Daemon
	DaemonErr error
	// Tools lists what lucy's own mise space has installed, by mise name (Mise.Installed); nil when
	// mise is not there to ask.
	Tools func(ctx context.Context) (map[string][]string, error)
	// Linked reports whether lucy's bin directory links a tool's programs in its pinned version
	// (Mise.Linked); nil when mise is not there to ask.
	Linked func(ctx context.Context, t Tool) bool
	// Containers lists the org containers lucy holds a Sandbox binding for; nil leaves the
	// containers area out (lucy preflight --repair, which repairs none).
	Containers func() (Containers, error)
	// Resolve returns a path with its symlinks followed, or as given; nil compares paths as given.
	Resolve func(path string) string
}

// Dirs are lucy's own directories and files.
type Dirs struct {
	Data, State, Config, Runtime string
	Socket, DB, Vault, Backups   string
	Remotes, Lock                string
	Space, Bin                   string // lucy's mise space and the bin directory it links programs into
	// Named is set when the socket was named with --socket: its directory is the user's choice,
	// not necessarily lucy's, so --repair never changes its mode.
	Named bool
}

// Check runs every check, in order: inventory, invariants, incidents, containers, checkouts, host.
func Check(ctx context.Context, env Env) []Result {
	var out []Result
	out = append(out, inventory(ctx, env)...)
	out = append(out, invariants(ctx, env)...)
	out = append(out, incidents(ctx, env)...)
	out = append(out, containers(ctx, env)...)
	out = append(out, checkouts(ctx, env)...)
	out = append(out, host(ctx, env)...)
	return out
}

// Failed reports whether any result failed.
func Failed(rs []Result) bool {
	for _, r := range rs {
		if r.Status == Fail {
			return true
		}
	}
	return false
}

var versionRE = regexp.MustCompile(`(\d+)\.(\d+)(?:\.(\d+))?`)

// parseVersion reads the first dotted version in s.
func parseVersion(s string) ([3]int, bool) {
	m := versionRE.FindStringSubmatch(s)
	if m == nil {
		return [3]int{}, false
	}
	var v [3]int
	for i := range 3 {
		if m[i+1] != "" {
			v[i], _ = strconv.Atoi(m[i+1]) // the pattern matched digits
		}
	}
	return v, true
}

// atLeast reports whether have is at least want.
func atLeast(have, want [3]int) bool {
	for i := range 3 {
		if have[i] != want[i] {
			return have[i] > want[i]
		}
	}
	return true
}

func vstr(v [3]int) string {
	return strconv.Itoa(v[0]) + "." + strconv.Itoa(v[1]) + "." + strconv.Itoa(v[2])
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 120 {
		s = s[:120]
	}
	return s
}
