//go:build unix

package gitsock

import (
	"os"
	"os/exec"
	"syscall"
)

// ExecLimited is `lucy git-limit <bytes> -- git <args...>`: it bounds its own address space to
// bytes, soft and hard, and becomes git, so only the git the socket serves carries the bound.
func ExecLimited(args []string) error {
	bytes, gitArgs, err := limitArgs(args)
	if err != nil {
		return err
	}
	path, err := exec.LookPath("git")
	if err != nil {
		return err
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_AS, &syscall.Rlimit{Cur: bytes, Max: bytes}); err != nil {
		return err
	}
	return syscall.Exec(path, append([]string{"git"}, gitArgs...), os.Environ()) // #nosec G204 -- git itself, from PATH, with the arguments gitsock gave its own helper
}
