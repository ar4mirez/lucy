package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/ar4mirez/lucy/internal/testenv"
)

// The guard trips for every place a real daemon of this user could serve from. It only resolves
// paths: should the guard break, this test still creates and dials nothing.
func TestDefaultSocketIsRefusedUnderTest(t *testing.T) {
	uid := strconv.Itoa(os.Getuid())
	inherited := os.Getenv("XDG_RUNTIME_DIR")
	for name, xdg := range map[string]string{
		"the inherited environment":     inherited,
		"the login runtime directory":   filepath.Join("/run/user", uid),
		"the same with a trailing path": filepath.Join("/run/user", uid) + "/./",
		"no XDG_RUNTIME_DIR":            "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("XDG_RUNTIME_DIR", xdg)
			if p, err := DefaultSocketPath(); !errors.Is(err, ErrUserRuntimeDirUnderTest) || p != "" {
				t.Errorf("DefaultSocketPath = %q, %v; want ErrUserRuntimeDirUnderTest", p, err)
			}
		})
	}
	t.Run("a directory of the test's own", func(t *testing.T) {
		testenv.Isolate(t)
		want := filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "lucy", SocketFile)
		if p, err := DefaultSocketPath(); err != nil || p != want {
			t.Errorf("DefaultSocketPath = %q, %v; want %q", p, err, want)
		}
	})
}
