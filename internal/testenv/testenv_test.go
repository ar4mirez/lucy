package testenv

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIsolate(t *testing.T) {
	own := t.TempDir()
	t.Setenv("XDG_STATE_HOME", own)
	Isolate(t)
	first := map[string]string{}
	for k := range dirs {
		first[k] = os.Getenv(k)
		if !filepath.IsAbs(first[k]) || first[k] == inherited[k] {
			t.Errorf("%s = %q, want a directory of the test's own", k, first[k])
		}
	}
	if first["XDG_STATE_HOME"] != own {
		t.Errorf("XDG_STATE_HOME = %q, want the test's %q kept", first["XDG_STATE_HOME"], own)
	}
	Isolate(t)
	for k, want := range first {
		if got := os.Getenv(k); got != want {
			t.Errorf("%s = %q after a second call, want %q", k, got, want)
		}
	}
	root := t.TempDir()
	IsolateIn(t, root)
	for k, name := range dirs {
		if got := os.Getenv(k); got != filepath.Join(root, name) {
			t.Errorf("%s = %q, want it under %q", k, got, root)
		}
	}
}
