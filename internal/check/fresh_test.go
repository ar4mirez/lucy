package check_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/check"
)

// freshVars are the variables a check's stages get pointing into the check's own directory.
var freshVars = []string{"HOME", "TMPDIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME",
	"GOPATH", "GOMODCACHE", "GOCACHE", "npm_config_cache", "PIP_CACHE_DIR"}

// pilotEnv is a container's environment after a Pilot ran there: files planted in its home,
// temporary directory and the caches under its home, among them a Go environment file that would
// change how every go command builds.
func pilotEnv(t *testing.T) []string {
	t.Helper()
	home, tmp := t.TempDir(), t.TempDir()
	for _, f := range []string{
		filepath.Join(home, "planted"),
		filepath.Join(home, ".config", "go", "env"),
		filepath.Join(home, ".cache", "go-build", "planted"),
		filepath.Join(home, "go", "pkg", "mod", "planted"),
		filepath.Join(home, ".npm", "planted"),
		filepath.Join(home, ".cache", "pip", "planted"),
		filepath.Join(tmp, "planted"),
	} {
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("GOFLAGS=-toolexec=/bin/false\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + tmp, "LANG=C",
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"), "GOCACHE=" + filepath.Join(home, ".cache", "go-build")}
}

// checkDir is a check's own directory in a container's working directory root, as the runner
// names it, with its checkout made in it.
func checkDir(t *testing.T, root, name string) (own, dir string) {
	t.Helper()
	own = filepath.Join(root, name)
	dir = filepath.Join(own, check.CheckoutDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return own, dir
}

func resolvedTemp(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// A check's checkout is src in a directory named as the runner names a check's; anything else is
// not a check's checkout.
func TestCheckDir(t *testing.T) {
	if own, err := check.CheckDir("/workspace/lucy-0123456789ab-c1/src"); err != nil || own != "/workspace/lucy-0123456789ab-c1" {
		t.Fatalf("a check's checkout: %q, %v", own, err)
	}
	for _, dir := range []string{
		"workspace/lucy-0123456789ab-c1/src",
		"/workspace/lucy-0123456789ab-c1",
		"/workspace/lucy-0123456789ab-c1/work",
		"/workspace/lucy-0123456789ab/src",
		"/workspace/other/src",
		"/src",
	} {
		if own, err := check.CheckDir(dir); err == nil {
			t.Errorf("%s was taken as a check's checkout in %s", dir, own)
		}
	}
}

// Each check gets a home, a temporary directory and caches of its own, new and empty, in its own
// directory: nothing a Pilot planted in the container's home, temporary directory or caches is
// there, and the variables that would lead to them point into the check's directory instead.
func TestFreshEnvIgnoresWhatAPilotPlanted(t *testing.T) {
	pilot := pilotEnv(t)
	own, _ := checkDir(t, resolvedTemp(t), "lucy-0123456789ab-c1")
	env, err := check.FreshEnv(own, check.Scrubbed(pilot))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if _, dup := got[k]; dup {
			t.Fatalf("%s is set twice in %q", k, env)
		}
		got[k] = v
	}
	for _, k := range freshVars {
		if !strings.HasPrefix(got[k], own+string(filepath.Separator)) {
			t.Errorf("%s=%q, not in the check's directory %s", k, got[k], own)
		}
	}
	if got["PATH"] != os.Getenv("PATH") || got["LANG"] != "C" {
		t.Errorf("the rest of the environment was not kept: %q", env)
	}
	for _, d := range []string{"home", "tmp", "cache"} {
		entries, err := os.ReadDir(filepath.Join(own, d))
		if err != nil || len(entries) != 0 {
			t.Errorf("the check's %s is not new and empty: %v, %v", d, entries, err)
		}
	}
}

// A fresh directory already there, as a directory, a file or a symlink, is one a Pilot could have
// planted: it is refused, and a symlink's target is left as it was.
func TestFreshEnvRefusesWhatIsAlreadyThere(t *testing.T) {
	outside := t.TempDir()
	for _, plant := range []func(string) error{
		func(d string) error { return os.Mkdir(d, 0o700) },
		func(d string) error { return os.WriteFile(d, nil, 0o600) },
		func(d string) error { return os.Symlink(outside, d) },
	} {
		for _, name := range []string{"home", "tmp", "cache"} {
			own, _ := checkDir(t, resolvedTemp(t), "lucy-0123456789ab-c1")
			if err := plant(filepath.Join(own, name)); err != nil {
				t.Fatal(err)
			}
			if env, err := check.FreshEnv(own, nil); err == nil {
				t.Errorf("a planted %s was taken: %q", name, env)
			}
		}
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("a symlink's target was written: %v, %v", entries, err)
	}
	if _, err := check.FreshEnv("relative/lucy-0123456789ab-c1", nil); err == nil {
		t.Fatal("a relative check's directory was taken")
	}
}

// `lucy check-stages` runs a check's stages with its own fresh directories, then removes the
// check's directory with all of them in it, even the read-only directories Go's module cache
// leaves. The next check starts from empty again.
func TestServeCheckRunsInFreshDirectoriesAndRemovesThem(t *testing.T) {
	root := resolvedTemp(t)
	pilot := check.Scrubbed(pilotEnv(t))
	fresh := `for d in "$HOME" "$TMPDIR" "$XDG_CACHE_HOME"; do [ -d "$d" ] && [ -z "$(ls -A "$d")" ] || { echo "$d is not empty"; exit 1; }; done; ` +
		`for d in "$GOCACHE" "$GOMODCACHE" "$GOPATH" "$npm_config_cache" "$PIP_CACHE_DIR" "$XDG_CONFIG_HOME"; do [ ! -e "$d" ] || { echo "$d is there"; exit 1; }; done; ` +
		`case "$HOME" in "$(dirname "$(pwd -P)")"/*) ;; *) echo "HOME $HOME"; exit 1;; esac`
	leave := `mkdir -p "$GOMODCACHE/m@v1" "$GOCACHE" "$XDG_CONFIG_HOME/go" && echo x > "$GOMODCACHE/m@v1/go.mod" && ` +
		`echo GOFLAGS=-toolexec=/bin/false > "$XDG_CONFIG_HOME/go/env" && touch "$TMPDIR/left" "$HOME/left" && chmod -R a-w "$GOMODCACHE"`
	in, err := json.Marshal([]check.Stage{sh("fresh", fresh, check.Hard), sh("leave", leave, check.Hard)})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"lucy-0123456789ab-c1", "lucy-0123456789ab-c2"} {
		own, dir := checkDir(t, root, name)
		var out bytes.Buffer
		err, kept := check.ServeCheck(ctx, root, dir, pilot, bytes.NewReader(in), &out)
		if err != nil || kept != nil {
			t.Fatalf("%s: %v, kept: %v", name, err, kept)
		}
		var rs []check.Result
		if err := json.Unmarshal(out.Bytes(), &rs); err != nil || len(rs) != 2 || rs[0].Outcome != check.Pass || rs[1].Outcome != check.Pass {
			t.Fatalf("%s: results %+v, %v", name, rs, err)
		}
		if _, err := os.Lstat(own); !os.IsNotExist(err) {
			t.Fatalf("%s: the check's directory is still there: %v", name, err)
		}
	}
}

// A check whose fresh directories cannot be made runs nothing, and its directory is still removed;
// a working directory that is not a check's checkout runs and removes nothing.
func TestServeCheckRunsNothingWithoutFreshDirectories(t *testing.T) {
	root := resolvedTemp(t)
	counter := filepath.Join(t.TempDir(), "ran")
	in, err := json.Marshal([]check.Stage{sh("ran", `touch "`+counter+`"`, check.Hard)})
	if err != nil {
		t.Fatal(err)
	}
	own, dir := checkDir(t, root, "lucy-0123456789ab-c1")
	if err := os.Mkdir(filepath.Join(own, "home"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err, kept := check.ServeCheck(ctx, root, dir, nil, bytes.NewReader(in), &bytes.Buffer{}); err == nil || kept != nil {
		t.Fatalf("a planted home: %v, kept: %v", err, kept)
	}
	if _, err := os.Lstat(own); !os.IsNotExist(err) {
		t.Fatalf("the check's directory is still there: %v", err)
	}
	other := filepath.Join(root, "lucy-0123456789ab-c2")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err, kept := check.ServeCheck(ctx, root, other, nil, bytes.NewReader(in), &bytes.Buffer{}); err == nil || kept == nil {
		t.Fatalf("not a check's checkout: %v, kept: %v", err, kept)
	}
	if _, err := os.Lstat(other); err != nil {
		t.Fatalf("a directory that is not a check's checkout was removed: %v", err)
	}
	if _, err := os.Lstat(counter); !os.IsNotExist(err) {
		t.Fatalf("a stage ran: %v", err)
	}
}

// A check's directory made in advance, holding anything beside its checkout, such as a go.work that
// go would find upward from the checkout, runs no stage; one that is a symlink to a directory
// outside the root runs no stage, and its target is left as it was.
func TestServeCheckRunsNothingInAPlantedCheckDirectory(t *testing.T) {
	counter := filepath.Join(t.TempDir(), "ran")
	in, err := json.Marshal([]check.Stage{sh("ran", `touch "`+counter+`"`, check.Hard)})
	if err != nil {
		t.Fatal(err)
	}
	for _, plant := range []func(own string) error{
		func(own string) error { return os.WriteFile(filepath.Join(own, "go.work"), []byte("go 1.22\n"), 0o600) },
		func(own string) error { return os.Mkdir(filepath.Join(own, "node_modules"), 0o700) },
		func(own string) error { return os.Symlink(t.TempDir(), filepath.Join(own, "extra")) },
	} {
		root := resolvedTemp(t)
		own, dir := checkDir(t, root, "lucy-0123456789ab-c1")
		if err := plant(own); err != nil {
			t.Fatal(err)
		}
		if err, kept := check.ServeCheck(ctx, root, dir, nil, bytes.NewReader(in), &bytes.Buffer{}); err == nil || kept != nil {
			t.Fatalf("a planted entry beside the checkout: %v, kept: %v", err, kept)
		}
		if _, err := os.Lstat(own); !os.IsNotExist(err) {
			t.Fatalf("the planted check's directory is still there: %v", err)
		}
	}

	root := resolvedTemp(t)
	outside := t.TempDir()
	if err := os.Mkdir(filepath.Join(outside, check.CheckoutDir), 0o700); err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(root, "lucy-0123456789ab-c2")
	if err := os.Symlink(outside, own); err != nil {
		t.Fatal(err)
	}
	if err, kept := check.ServeCheck(ctx, root, filepath.Join(own, check.CheckoutDir), nil, bytes.NewReader(in), &bytes.Buffer{}); err == nil || kept == nil {
		t.Fatalf("a symlinked check's directory: %v, kept: %v", err, kept)
	}
	if fi, err := os.Lstat(own); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the symlink was not kept: %v, %v", fi, err)
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 1 || entries[0].Name() != check.CheckoutDir {
		t.Fatalf("the symlink's target was changed: %v, %v", entries, err)
	}

	if _, err := os.Lstat(counter); !os.IsNotExist(err) {
		t.Fatalf("a stage ran: %v", err)
	}
}
