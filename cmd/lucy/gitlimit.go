package main

import (
	"fmt"
	"io"

	"github.com/ar4mirez/lucy/internal/gitsock"
)

// runGitLimit is the hidden `lucy git-limit <bytes> -- git <args...>`: the git socket runs each git
// it serves through it, so that git alone carries the run's memory bound.
func runGitLimit(args []string, stderr io.Writer) int {
	if err := gitsock.ExecLimited(args); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	return 0
}
