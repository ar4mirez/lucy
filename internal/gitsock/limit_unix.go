//go:build unix

package gitsock

import (
	"errors"
	"os"
	"strconv"
	"syscall"
)

// limitScript bounds the shell's address space to $0 KiB, soft and hard, and becomes git with the
// rest of its arguments. The bound is set by the shell, not by lucy: once lucy's own address space
// is bounded, its Go runtime (its collector and scheduler, and a race-instrumented build's
// sanitizer) can need memory past the bound before it execs git, and die, leaving git unserved.
const limitScript = `ulimit -v "$0" && exec git "$@"`

// ExecLimited is `lucy git-limit <bytes> -- git <args...>`: it becomes /bin/sh, which bounds its
// own address space to bytes (in whole KiB, as ulimit counts it) and becomes git, found on PATH,
// so only the git the socket serves carries the bound. git's arguments reach it as the script's
// positional parameters, never as script text.
func ExecLimited(args []string) error {
	bytes, gitArgs, err := limitArgs(args)
	if err != nil {
		return err
	}
	kib := bytes / 1024
	if kib == 0 {
		return errors.New("gitsock: git's memory bound is under 1 KiB")
	}
	argv := append([]string{"sh", "-c", limitScript, strconv.FormatUint(kib, 10)}, gitArgs...)
	return syscall.Exec("/bin/sh", argv, os.Environ()) // #nosec G204 -- /bin/sh with lucy's fixed script, which bounds itself and execs git with the arguments gitsock gave its own helper
}
