//go:build !unix

package gitsock

import "errors"

// ExecLimited is `lucy git-limit`, which needs a Unix host to bound git's address space.
func ExecLimited(args []string) error {
	if _, _, err := limitArgs(args); err != nil {
		return err
	}
	return errors.New("gitsock: git's memory cannot be bounded on this host")
}
