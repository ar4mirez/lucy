//go:build unix

package pilotio

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/pathguard"
)

// checkoutName is a Pilot checkout's name: its Runway's prefix, its run's part and its lease's
// generation. The one-part form is what an earlier lucy named them, still swept.
var checkoutName = regexp.MustCompile(`^lucy-([0-9a-f]{12}-){1,2}[1-9][0-9]*$`)

// Checkout is the run directory that the shim reserves after placement and removes when its
// program exits. The runner's exact name for the run and generation is checked before opening
// the working directory.
type Checkout struct {
	Root, Dir, Name string
	// Retain gives the directory the name an ordinary sweep leaves be, and keeps it unless the
	// runner, told its state once the program exited, says to remove it.
	Retain bool
	// NameFrom, when set, gives Name from the program's environment, which holds the run's
	// variables only once the placement is proven.
	NameFrom func(env []string) (string, error)
}

// reserve sweeps checkouts earlier runs' Pilots left in the working directory, then makes the
// run's own, which must not exist yet. It returns the function that removes it, and reports what
// it swept or kept through report.
func (c Checkout) reserve(env []string, report func(string)) (func() error, error) {
	if c.NameFrom != nil {
		name, err := c.NameFrom(env)
		if err != nil {
			return nil, err
		}
		c.Name = name
		if c.Retain {
			c.Name += RetainedCheckoutSuffix
		}
	}
	name := c.Name
	if c.Retain {
		name = strings.TrimSuffix(name, RetainedCheckoutSuffix)
		if name == c.Name {
			return nil, fmt.Errorf("pilotio: a retained checkout needs the checkpoint suffix")
		}
	}
	if filepath.Dir(c.Dir) != c.Root || filepath.Base(c.Dir) != c.Name || !checkoutName.MatchString(name) {
		return nil, fmt.Errorf("pilotio: %q must be a direct child of the working directory named for this run", c.Dir)
	}
	parent, err := pathguard.OpenCheckoutParent(c.Root, c.Dir)
	if err != nil {
		return nil, err
	}
	sweep(parent, c.Name, report)
	if err := parent.Mkdir(c.Name, 0o700); err != nil {
		_ = parent.Close()
		return nil, fmt.Errorf("pilotio: could not reserve the checkout: %w", err)
	}
	created, err := parent.Lstat(c.Name)
	if err != nil {
		_ = parent.Close()
		return nil, err
	}
	return func() error {
		defer parent.Close()
		current, err := parent.Lstat(c.Name)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !os.SameFile(created, current) {
			return fmt.Errorf("pilotio: the reserved checkout was replaced")
		}
		return pathguard.RemoveCheckout(parent, c.Name)
	}, nil
}

// CheckoutState is what a retained checkout holds once its program has exited, as the shim read it
// in the container: untrusted. Err says why it could not be read.
type CheckoutState struct {
	Clean bool   `json:"clean"`
	Head  string `json:"head"`
	Err   string `json:"err,omitempty"`
}

// checkoutStateTimeout bounds each git command that reads a checkout's state.
const checkoutStateTimeout = 30 * time.Second

// readCheckout reads the state of the checkout at dir.
func readCheckout(dir string, env []string) CheckoutState {
	git := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), checkoutStateTimeout)
		defer cancel()
		// The directories are named, so git never looks for a repository around the checkout.
		cmd := exec.CommandContext(ctx, "git", append([]string{"--git-dir=" + filepath.Join(dir, ".git"), "--work-tree=" + dir,
			"--no-optional-locks", "--no-replace-objects", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null"}, args...)...) // #nosec G204 -- fixed commands in the run's own checkout
		cmd.Dir, cmd.Env, cmd.WaitDelay = dir, env, time.Second
		out, err := cmd.Output()
		return string(bytes.TrimSpace(out)), err
	}
	head, err := git("rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return CheckoutState{Err: "its commit could not be read: " + err.Error()}
	}
	dirty, err := git("status", "--porcelain=v1", "--untracked-files=normal")
	if err != nil {
		return CheckoutState{Err: "its files could not be compared with its commit: " + err.Error()}
	}
	return CheckoutState{Clean: dirty == "", Head: head}
}

// sweep removes the Pilot checkouts in the working directory other than own: those of earlier runs
// whose shim was killed before it removed them. Only one run lives in an org's container at a
// time (the runner's ErrContainerBusy, and the daemon's lease), so none of them belongs to a live
// run. A check's checkout has another name and is not touched. Each goes through the same guarded
// removal, and what it keeps is reported, never failing the run.
func sweep(parent *os.Root, own string, report func(string)) {
	f, err := parent.Open(".")
	if err != nil {
		report(fmt.Sprintf("lucy pilot-io: earlier Pilot checkouts were not swept: %v\n", err))
		return
	}
	names, err := f.Readdirnames(-1)
	_ = f.Close()
	if err != nil {
		report(fmt.Sprintf("lucy pilot-io: earlier Pilot checkouts were not swept: %v\n", err))
		return
	}
	for _, name := range names {
		if name == own || !checkoutName.MatchString(name) {
			continue
		}
		if err := pathguard.RemoveCheckout(parent, name); err != nil {
			report(fmt.Sprintf("lucy pilot-io: an earlier run's Pilot checkout %s is kept: %v\n", name, err))
			continue
		}
		report(fmt.Sprintf("lucy pilot-io: removed %s, an earlier run's Pilot checkout\n", name))
	}
}
