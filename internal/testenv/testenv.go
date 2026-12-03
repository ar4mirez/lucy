// Package testenv keeps tests away from the user's own lucy: it gives a test runtime, state,
// config and data directories of its own. Only tests import it.
package testenv

import (
	"os"
	"path/filepath"
	"testing"
)

// dirs maps each XDG variable lucy resolves a directory from to that directory's name.
var dirs = map[string]string{
	"XDG_RUNTIME_DIR": "r",
	"XDG_STATE_HOME":  "s",
	"XDG_CONFIG_HOME": "c",
	"XDG_DATA_HOME":   "d",
}

// inherited holds those variables as the test process got them.
var inherited = func() map[string]string {
	m := map[string]string{}
	for k := range dirs {
		m[k] = os.Getenv(k)
	}
	return m
}()

// Isolate points each of the XDG variables that is still as the test process got it at a
// directory of t's own, removed when t ends. A variable the test already set is left as it is,
// so calling it again in the same test changes nothing. Like t.Setenv, it cannot be used in a
// parallel test.
func Isolate(t testing.TB) {
	t.Helper()
	// Not t.TempDir: its path carries the test's name, and a unix socket path must stay short.
	root, err := os.MkdirTemp("", "lx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	for k, name := range dirs {
		if os.Getenv(k) == inherited[k] {
			t.Setenv(k, filepath.Join(root, name))
		}
	}
}

// IsolateIn points every one of the XDG variables at a directory under root, which the caller
// owns: for a helper process that is killed before it could remove directories of its own.
func IsolateIn(t testing.TB, root string) {
	t.Helper()
	for k, name := range dirs {
		t.Setenv(k, filepath.Join(root, name))
	}
}
