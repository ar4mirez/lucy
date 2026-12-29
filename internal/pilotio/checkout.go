//go:build unix

package pilotio

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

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
	Retain          bool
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
	if c.Retain {
		return parent.Close, nil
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
