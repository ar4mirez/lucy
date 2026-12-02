package runner

import (
	"errors"
	"log/slog"
	"os/exec"
)

// pilotProc is a run's program as the execution drives it: a child process of the runner on the
// host, or the Pilot's process in its org's container (D16).
type pilotProc interface {
	// wait waits for the program to exit, and for everything left of it to be gone: nil when it
	// exited 0.
	wait(log *slog.Logger, dir string) error
	// kill ends the program and everything it started; an ended one is fine.
	kill() error
}

// hostProc is a child process in its own process group.
type hostProc struct{ cmd *exec.Cmd }

func (h hostProc) wait(log *slog.Logger, dir string) error {
	err := h.cmd.Wait()
	if kerr := killProcessGroup(h.cmd); kerr != nil {
		log.Warn("runner could not kill a run's leftover processes", "dir", dir, "err", kerr)
	}
	if errors.Is(err, exec.ErrWaitDelay) && h.cmd.ProcessState.Success() {
		err = nil
	}
	return err
}

func (h hostProc) kill() error {
	if h.cmd.Process == nil {
		return nil
	}
	return killProcessGroup(h.cmd)
}
