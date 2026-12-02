package check

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// CheckoutDir is the name of a check's checkout inside the check's own directory in the container.
// The runner names the directory as a check's (checkoutName) and has the checkout made in it, so
// the check's fresh home, temporary and cache directories sit beside its work tree, never in it,
// and are removed with it.
const CheckoutDir = "src"

// FreshFlag is the flag the runner gives `lucy check-stages` (StagesCommand) after its root. A lucy
// that gives a check no fresh directories takes --root only, so it refuses the call and runs
// nothing, rather than run the stages in the container's own home, temporary directory and caches.
const FreshFlag = "--fresh"

// The check's fresh directories, beside its checkout in its own directory.
const (
	freshHome  = "home"
	freshTmp   = "tmp"
	freshCache = "cache"
)

// CheckDir is the check's own directory that holds dir, the checkout `lucy check-stages` works in:
// dir must be an absolute path named CheckoutDir, in a directory named as the runner names a
// check's. It reads nothing on disk: ServeCheck also requires the check's directory to hold only
// its checkout (onlyCheckout) before it makes anything there.
func CheckDir(dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("check: the checkout %q is not an absolute path", dir)
	}
	dir = filepath.Clean(dir)
	if filepath.Base(dir) != CheckoutDir {
		return "", fmt.Errorf("check: %s is not a check's checkout: it is not named %s", dir, CheckoutDir)
	}
	own := filepath.Dir(dir)
	if !checkoutName.MatchString(filepath.Base(own)) {
		return "", fmt.Errorf("check: %s is not in a directory named as a check's", dir)
	}
	return own, nil
}

// FreshEnv makes the check's own home, temporary and cache directories in own, the check's own
// directory, each new and empty. ServeCheck calls it only once the check's directory holds nothing
// but its checkout (onlyCheckout); still, one that is already there, a directory, a file or a
// symlink, is an error, so nothing planted there before the check started is used. It returns env
// with HOME, TMPDIR, the XDG base directories and the Go, npm and pip caches pointing into them, in
// place of any value env had for them. So a check reads no file another process of its container
// left in its own home, temporary or cache directories, and its caches start empty.
func FreshEnv(own string, env []string) ([]string, error) {
	if !filepath.IsAbs(own) || filepath.Clean(own) != own {
		return nil, fmt.Errorf("check: the check's directory %q is not an absolute, clean path", own)
	}
	home, tmp, cache := filepath.Join(own, freshHome), filepath.Join(own, freshTmp), filepath.Join(own, freshCache)
	for _, d := range []string{home, tmp, cache} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return nil, fmt.Errorf("check: the check's fresh directory could not be made: %w", err)
		}
	}
	fresh := []string{
		"HOME=" + home,
		"TMPDIR=" + tmp,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		"XDG_CACHE_HOME=" + cache,
		"GOPATH=" + filepath.Join(cache, "go"),
		"GOMODCACHE=" + filepath.Join(cache, "go", "pkg", "mod"),
		"GOCACHE=" + filepath.Join(cache, "go-build"),
		"npm_config_cache=" + filepath.Join(cache, "npm"),
		"PIP_CACHE_DIR=" + filepath.Join(cache, "pip"),
	}
	set := make([]string, len(fresh))
	for i, kv := range fresh {
		set[i], _, _ = strings.Cut(kv, "=")
	}
	out := make([]string, 0, len(env)+len(fresh))
	for _, kv := range env {
		if k, _, _ := strings.Cut(kv, "="); !slices.Contains(set, k) {
			out = append(out, kv)
		}
	}
	return append(out, fresh...), nil
}

// ServeCheck is `lucy check-stages`, run in dir, a check's checkout in its own directory under root
// (CheckDir). It runs nothing unless the check's directory is a real directory, not a symlink, that
// holds only its checkout, itself a real directory (onlyCheckout), so nothing planted beside the
// checkout before the check started is used. It makes the check's fresh directories (FreshEnv over
// env), reads the stages from in, runs them in dir and writes their results to out (ServeStages),
// then removes the check's directory (RemoveCheckout), whether or not the stages ran. err says why
// the stages did not run; kept says why the check's directory stays, which leaves the stages'
// results as they are. A dir that is not a check's checkout runs nothing and removes nothing.
func ServeCheck(ctx context.Context, root, dir string, env []string, in io.Reader, out io.Writer) (err, kept error) {
	own, err := CheckDir(dir)
	if err != nil {
		return err, err
	}
	if err = onlyCheckout(own); err == nil {
		if env, err = FreshEnv(own, env); err == nil {
			err = ServeStages(ctx, dir, env, in, out)
		}
	}
	return err, RemoveCheckout(root, own)
}

// onlyCheckout says why own, a check's own directory, is not a real directory, not a symlink, whose
// only entry is its checkout CheckoutDir, itself a real directory. A Pilot that ran earlier in the
// container could have made the directory in advance, with files beside the checkout that tools
// look for upward, such as go.work or node_modules, or as a symlink to a directory elsewhere.
func onlyCheckout(own string) error {
	fi, err := os.Lstat(own)
	if err != nil {
		return fmt.Errorf("check: the check's directory: %w", err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("check: the check's directory %s is not a directory (it is %v)", own, fi.Mode())
	}
	entries, err := os.ReadDir(own)
	if err != nil {
		return fmt.Errorf("check: the check's directory: %w", err)
	}
	var found []string
	for _, e := range entries {
		if e.Name() != CheckoutDir || !e.IsDir() {
			found = append(found, fmt.Sprintf("%s (%v)", e.Name(), e.Type()))
		}
	}
	if len(entries) == 0 {
		found = append(found, "nothing")
	}
	if len(found) > 0 {
		return fmt.Errorf("check: the check's directory %s must hold only its checkout %s, a directory; it holds %s",
			own, CheckoutDir, strings.Join(found, ", "))
	}
	return nil
}
