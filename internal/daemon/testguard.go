package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

// ErrUserRuntimeDirUnderTest refuses the user's own runtime directory, and so the default socket
// in it, to a test binary: a real daemon may serve there.
var ErrUserRuntimeDirUnderTest = errors.New("daemon: refusing the user's own runtime directory and default socket under go test")

// userRuntimeDirs are the directories a real daemon of this user could serve from, taken as the
// process starts, before a test changes the environment.
var userRuntimeDirs = func() []string {
	uid := strconv.Itoa(os.Getuid())
	dirs := []string{
		filepath.Join("/run/user", uid, "lucy"),
		filepath.Join("/tmp", "lucy-"+uid),
		filepath.Join(os.TempDir(), "lucy-"+uid),
	}
	if d := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(d) {
		dirs = append(dirs, filepath.Join(d, "lucy"))
	}
	return dirs
}()

// guardRuntimeDir returns ErrUserRuntimeDirUnderTest for one of userRuntimeDirs in a test binary,
// and nil otherwise.
func guardRuntimeDir(dir string) error {
	if testing.Testing() && slices.Contains(userRuntimeDirs, filepath.Clean(dir)) {
		return fmt.Errorf("%w: %s; give the test its own XDG_RUNTIME_DIR (testenv.Isolate)", ErrUserRuntimeDirUnderTest, dir)
	}
	return nil
}
