package gitsock

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// CheckoutCommand is `lucy pilot-checkout --git <socket> --dir <dir> -- <program> [args...]`: in
// an org's container, after the run's Pilot process proved its placement, it makes the run's
// checkout from the run's git socket and becomes the program, working in it.
const CheckoutCommand = "pilot-checkout"

// Checkout clones the run's base from its git socket into dir, which must be an absolute, clean
// path that does not exist yet. The clone's remote is the socket itself, through self, the lucy
// executable, as git's ext:: transport (`self git-relay <socket> %S`): the checkout fetches and
// pushes through the socket and nowhere else.
func Checkout(ctx context.Context, self, socket, dir string, stderr io.Writer) error {
	switch {
	case !filepath.IsAbs(dir) || filepath.Clean(dir) != dir:
		return fmt.Errorf("gitsock: the checkout %q is not an absolute, clean path", dir)
	case !filepath.IsAbs(self) || !filepath.IsAbs(socket):
		return errors.New("gitsock: lucy and the git socket must be named by absolute paths")
	case strings.ContainsAny(self+socket, " \t\r\n%"):
		// ext:: splits its command on spaces and expands %
		return errors.New("gitsock: lucy's or the git socket's path holds a space or a %")
	}
	if _, err := os.Lstat(dir); err == nil {
		return fmt.Errorf("gitsock: the checkout %s already exists", dir)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	url := "ext::" + self + " git-relay " + socket + " %S"
	// -c before clone lets the clone itself use the transport; -c after it keeps that in the
	// checkout's own config, so the Pilot's later fetch and push go the same way.
	cmd := exec.CommandContext(ctx, "git", "-c", "protocol.ext.allow=always", "clone", "--quiet", // #nosec G204 -- git clone of the run's git socket, through lucy's own relay
		"-c", "protocol.ext.allow=always", "--", url, dir)
	cmd.Stdout, cmd.Stderr = stderr, stderr
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("gitsock: the run's checkout could not be made from its git socket: %w", err)
	}
	return nil
}
