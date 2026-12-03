package pathguard

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// OpenCheckoutParent opens the parent of a checkout strictly inside the declared working
// directory. The caller decides which names it manages. The returned root keeps subsequent
// operations in that parent, even if its original path is replaced.
func OpenCheckoutParent(root, dir string) (*os.Root, error) {
	if err := CheckSpelling(root); err != nil {
		return nil, err
	}
	if err := CheckSpelling(dir); err != nil {
		return nil, err
	}
	if filepath.Clean(root) != root || filepath.Clean(dir) != dir {
		return nil, fmt.Errorf("%w: the working directory and checkout paths must be clean", ErrRefused)
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(dir))
	if err != nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	// HOME might not exist yet. Check its spelling as well as its resolved path when accessible.
	resolvedHome, _ := filepath.EvalSymlinks(home)
	target := filepath.Join(parent, filepath.Base(dir))
	for _, h := range []string{filepath.Clean(home), resolvedHome} {
		if target == h || dir == h || within(target, h) || within(dir, h) {
			return nil, fmt.Errorf("%w: the checkout is the home directory or holds it", ErrRefused)
		}
	}
	if root == string(filepath.Separator) || !within(root, target) {
		return nil, fmt.Errorf("%w: %q is not inside a valid working directory", ErrRefused, target)
	}
	r, err := os.OpenRoot(root)
	if err != nil || parent == root {
		return r, err
	}
	defer r.Close()
	rel, err := filepath.Rel(root, parent)
	if err != nil {
		return nil, err
	}
	return r.OpenRoot(rel)
}

// RemoveCheckout removes a real checkout directory from its open parent. Symlinks inside the
// checkout go as links. If removal fails, give the owner access to any read-only directories
// (such as a Go module cache) inside the checkout and try again.
func RemoveCheckout(parent *os.Root, name string) error {
	if !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." {
		return fmt.Errorf("%w: %q is not a checkout name", ErrRefused, name)
	}
	fi, err := parent.Lstat(name)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%w: the checkout %q is not a real directory", ErrRefused, name)
	}
	if err := parent.RemoveAll(name); err == nil {
		return nil
	}
	r, err := parent.OpenRoot(name)
	if err != nil {
		return err
	}
	defer r.Close()
	opened, err := r.Stat(".")
	if err != nil {
		return err
	}
	if !os.SameFile(fi, opened) {
		return fmt.Errorf("%w: the checkout %q was replaced", ErrRefused, name)
	}
	_ = fs.WalkDir(r.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			if fi, err := d.Info(); err == nil && fi.Mode().Perm()&0o700 != 0o700 {
				_ = r.Chmod(p, fi.Mode().Perm()|0o700)
			}
		}
		return nil
	})
	return parent.RemoveAll(name)
}
