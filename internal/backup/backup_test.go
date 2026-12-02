package backup_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/audit"
	"github.com/ar4mirez/lucy/internal/backup"
	"github.com/ar4mirez/lucy/internal/eventstore"
)

// The oracle is LUCY-OPS-003 and the backup decision: a daily online backup into lucy's state
// directory, 0600 in a 0700 directory, verified and recorded; the last 7 kept; a copy only to a
// directory the owner names, never inside lucy's own directories or one others can write, verified
// there; no vault, key or passphrase in it.

type note struct{ Text string }

func (note) EventType() string { return "test.note" }
func (note) EventVersion() int { return 1 }

func dir700(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	if err := os.Chmod(d, 0o700); err != nil {
		t.Fatal(err)
	}
	return d
}

// resolved is p with its symlinks resolved: CopyTo reports the copy under the destination's real
// path, and a temporary directory can be reached through a link (on macOS, /var is /private/var).
func resolved(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func openStore(t *testing.T) *eventstore.Store {
	t.Helper()
	reg, err := eventstore.NewRegistry(append(backup.Payloads(), note{})...)
	if err != nil {
		t.Fatal(err)
	}
	d := dir700(t)
	s, err := eventstore.Open(context.Background(), filepath.Join(d, "lucy.db"),
		eventstore.Options{Registry: reg, Projectors: []eventstore.Projector{audit.Projector{}}, SnapshotDir: d})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestTakeVerifyAndKeepSeven(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if _, err := s.Append(ctx, "notes", eventstore.AnyVersion, "test", note{"one"}, note{"two"}); err != nil {
		t.Fatal(err)
	}
	// The backups directory is reached through a symlink, as a temporary or state directory can be
	// (on macOS, /var is /private/var): pruning still removes the old ones through the path guard.
	link := filepath.Join(dir700(t), "state")
	if err := os.Symlink(dir700(t), link); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(link, "backups")
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	b, err := backup.Take(ctx, s, dir, "daemon", now)
	if err != nil {
		t.Fatal(err)
	}
	if b.Seq < 2 || b.Bytes == 0 || !strings.HasPrefix(b.Name, "lucy-20261202T030000Z-seq") {
		t.Fatalf("backup %+v", b)
	}
	fi, err := os.Stat(b.Path)
	di, err2 := os.Stat(dir)
	if err != nil || err2 != nil || fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
		t.Fatalf("modes: %v %v %v %v", fi, di, err, err2)
	}
	// It is recorded, and the copy verifies on its own: integrity, events and the audit chain.
	evs, err := s.ReadStream(ctx, backup.Stream, 0, 10)
	if err != nil || len(evs) != 1 || !strings.Contains(string(evs[0].Payload), b.Name) {
		t.Fatalf("recorded %v %v", evs, err)
	}
	if err := backup.Verify(ctx, b.Path, b.Seq); err != nil {
		t.Fatal(err)
	}
	// A copy whose recorded events were changed does not verify: the audit chain no longer holds.
	bad := filepath.Join(dir700(t), "bad.db")
	data, _ := os.ReadFile(b.Path)
	changed := strings.ReplaceAll(string(data), `"Text":"one"`, `"Text":"won"`)
	if changed == string(data) {
		t.Fatal("the test's event text is not in the backup file")
	}
	if err := os.WriteFile(bad, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := backup.Verify(ctx, bad, b.Seq); err == nil {
		t.Fatal("a damaged backup verified")
	}
	// Nine days: the newest seven are kept.
	for i := 1; i < 9; i++ {
		if _, err := backup.Take(ctx, s, dir, "daemon", now.Add(time.Duration(i)*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	all, err := backup.List(dir)
	if err != nil || len(all) != backup.Keep || !strings.Contains(all[0].Name, "20261210T") || !strings.Contains(all[len(all)-1].Name, "20261204T") {
		t.Fatalf("kept %d: %v %v", len(all), all, err)
	}
}

func TestCopyToADirectoryTheOwnerNames(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	dir := filepath.Join(dir700(t), "backups")
	b, err := backup.Take(ctx, s, dir, "daemon", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	lucyData := dir700(t)
	open := t.TempDir()
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(lucyData, "sub")
	if err := os.Mkdir(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	own := []string{lucyData, dir}
	for name, to := range map[string]string{
		"relative":                 "backups",
		"missing":                  filepath.Join(dir700(t), "nope"),
		"a file":                   b.Path,
		"world-writable":           open,
		"lucy's own data":          lucyData,
		"inside lucy's own":        inside,
		"lucy's backups directory": dir,
	} {
		if _, err := backup.CopyTo(ctx, s, b, to, own, "owner"); !errors.Is(err, backup.ErrDestination) {
			t.Errorf("%s: %v", name, err)
		}
	}
	dest := dir700(t)
	got, err := backup.CopyTo(ctx, s, b, dest, own, "owner")
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(got)
	if err != nil || fi.Mode().Perm() != 0o600 || filepath.Dir(got) != resolved(t, dest) {
		t.Fatalf("copy %s %v %v", got, fi, err)
	}
	// Copying it again does not replace it: it is a refused destination, saying so.
	if _, err := backup.CopyTo(ctx, s, b, dest, own, "owner"); !errors.Is(err, backup.ErrDestination) || !strings.Contains(err.Error(), "this backup is already at "+got) {
		t.Fatalf("a second copy: %v", err)
	}
	if entries, err := os.ReadDir(dest); err != nil || len(entries) != 1 {
		t.Fatalf("after a second copy %v %v", entries, err)
	}
	evs, err := s.ReadStream(ctx, backup.Stream, 0, 10)
	if err != nil || len(evs) != 2 || evs[1].Type != "backup.copied" {
		t.Fatalf("recorded %v %v", evs, err)
	}
}

// A copy that does not verify leaves nothing in the destination: no file under the backup's name,
// and no temporary file.
func TestFailedCopyLeavesNothing(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	for i := range 20 {
		if _, err := s.Append(ctx, "notes", eventstore.AnyVersion, "test", note{Text: strings.Repeat("x", 200+i)}); err != nil {
			t.Fatal(err)
		}
	}
	b, err := backup.Take(ctx, s, filepath.Join(dir700(t), "backups"), "daemon", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(b.Path, b.Bytes/2); err != nil {
		t.Fatal(err)
	}
	dest := dir700(t)
	if _, err := backup.CopyTo(ctx, s, b, dest, nil, "owner"); err == nil || errors.Is(err, backup.ErrDestination) {
		t.Fatalf("a copy of a damaged backup: %v", err)
	}
	if entries, err := os.ReadDir(dest); err != nil || len(entries) != 0 {
		t.Fatalf("a failed copy left %v %v", entries, err)
	}
}

// /, the home directory and a directory holding it are refused: a copy there could not be cleaned
// up through the path guard.
func TestCopyRefusesRootAndHome(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	b, err := backup.Take(ctx, s, filepath.Join(dir700(t), "backups"), "daemon", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	home := dir700(t)
	t.Setenv("HOME", home)
	for _, to := range []string{"/", home, filepath.Dir(home)} {
		if _, err := backup.CopyTo(ctx, s, b, to, nil, "owner"); !errors.Is(err, backup.ErrDestination) || !strings.Contains(err.Error(), "your home directory") {
			t.Errorf("%s: %v", to, err)
		}
	}
}

func cannotLink(string, string) error {
	return &os.LinkError{Op: "link", Err: syscall.ENOTSUP}
}

// On a filesystem that cannot hard-link (FAT, exFAT, some shares), the verified copy is copied into
// a new 0600 file under the backup's name, checked again and recorded.
func TestCopyWhereLinksAreUnsupported(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	b, err := backup.Take(ctx, s, filepath.Join(dir700(t), "backups"), "daemon", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	backup.SetLink(t.Cleanup, cannotLink)
	dest := dir700(t)
	got, err := backup.CopyTo(ctx, s, b, dest, nil, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(got); err != nil || fi.Mode().Perm() != 0o600 || got != filepath.Join(resolved(t, dest), b.Name) {
		t.Fatalf("copy %s %v %v", got, fi, err)
	}
	if err := backup.Verify(ctx, got, b.Seq); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dest); err != nil || len(entries) != 1 {
		t.Fatalf("left %v %v", entries, err)
	}
	evs, err := s.ReadStream(ctx, backup.Stream, 0, 10)
	if err != nil || len(evs) != 2 || evs[1].Type != "backup.copied" {
		t.Fatalf("recorded %v %v", evs, err)
	}
}

// A copy into place that fails midway, where links are unsupported, leaves nothing: no file under
// the backup's name and no temporary file.
func TestFailedCopyWhereLinksAreUnsupported(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	b, err := backup.Take(ctx, s, filepath.Join(dir700(t), "backups"), "daemon", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	backup.SetLink(t.Cleanup, func(oldname, newname string) error {
		if err := os.Truncate(oldname, 100); err != nil {
			return err
		}
		return cannotLink(oldname, newname)
	})
	dest := dir700(t)
	if _, err := backup.CopyTo(ctx, s, b, dest, nil, "owner"); err == nil || errors.Is(err, backup.ErrDestination) {
		t.Fatalf("a copy that changed midway: %v", err)
	}
	if entries, err := os.ReadDir(dest); err != nil || len(entries) != 0 {
		t.Fatalf("a failed copy left %v %v", entries, err)
	}
	evs, err := s.ReadStream(ctx, backup.Stream, 0, 10)
	if err != nil || len(evs) != 1 {
		t.Fatalf("recorded %v %v", evs, err)
	}
}

func createdWithMode(mode os.FileMode) func(dir, pattern string) (*os.File, error) {
	return func(dir, pattern string) (*os.File, error) {
		f, err := os.CreateTemp(dir, pattern)
		if err == nil {
			err = f.Chmod(mode)
		}
		return f, err
	}
}

// A destination whose new files do not stay private (a FAT, exFAT or CIFS mount whose options make
// every file 0644, or 0640, or give it to another user) is refused before anything is copied,
// saying how to mount it, and nothing is left. One whose files come out owner-only but 0700, as on
// FAT mounted with fmask=0077, is not.
func TestCopyRefusesADestinationThatDoesNotKeepFilesPrivate(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	b, err := backup.Take(ctx, s, filepath.Join(dir700(t), "backups"), "daemon", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	refused := func(name, seen string) {
		t.Helper()
		dest := dir700(t)
		_, err := backup.CopyTo(ctx, s, b, dest, nil, "owner")
		if !errors.Is(err, backup.ErrDestination) || !strings.Contains(err.Error(), "not kept private ("+seen) ||
			!strings.Contains(err.Error(), "fmask=0177,dmask=0077") || !strings.Contains(err.Error(), "file_mode=0600,dir_mode=0700") {
			t.Errorf("%s: %v", name, err)
		}
		if entries, err := os.ReadDir(dest); err != nil || len(entries) != 0 {
			t.Errorf("%s: a refused copy left %v %v", name, entries, err)
		}
	}
	for _, mode := range []os.FileMode{0o644, 0o640} {
		backup.SetCreateTemp(t.Cleanup, createdWithMode(mode))
		refused(fmt.Sprintf("mode %04o", mode), fmt.Sprintf("mode %04o", mode))
	}
	backup.SetCreateTemp(t.Cleanup, createdWithMode(0o600))
	backup.SetFileOwner(t.Cleanup, func(os.FileInfo) int { return os.Geteuid() + 1 })
	refused("another owner", fmt.Sprintf("mode 0600, owner uid %d", os.Geteuid()+1))
	evs, err := s.ReadStream(ctx, backup.Stream, 0, 10)
	if err != nil || len(evs) != 1 {
		t.Fatalf("recorded %v %v", evs, err)
	}
}

func TestCopyAcceptsAnOwnerOnlyDestination(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	b, err := backup.Take(ctx, s, filepath.Join(dir700(t), "backups"), "daemon", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	backup.SetCreateTemp(t.Cleanup, createdWithMode(0o700))
	dest := dir700(t)
	got, err := backup.CopyTo(ctx, s, b, dest, nil, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if err := backup.Verify(ctx, got, b.Seq); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dest); err != nil || len(entries) != 1 {
		t.Fatalf("left %v %v", entries, err)
	}
}

// A destination named with ?, # or % copies and verifies there, and nothing is created anywhere
// else: a path never ends early inside the copy's DSN.
func TestCopyToADestinationNamedWithURICharacters(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	b, err := backup.Take(ctx, s, filepath.Join(dir700(t), "backups"), "daemon", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"lucy?old", "a#b", "50%", "x%3Fy"} {
		parent := dir700(t)
		dest := filepath.Join(parent, name)
		if err := os.Mkdir(dest, 0o700); err != nil {
			t.Fatal(err)
		}
		got, err := backup.CopyTo(ctx, s, b, dest, nil, "owner")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != filepath.Join(resolved(t, dest), b.Name) {
			t.Fatalf("%s: copied to %s", name, got)
		}
		if err := backup.Verify(ctx, got, b.Seq); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if entries, err := os.ReadDir(parent); err != nil || len(entries) != 1 || entries[0].Name() != name {
			t.Fatalf("%s: beside the destination %v %v", name, entries, err)
		}
		if entries, err := os.ReadDir(dest); err != nil || len(entries) != 1 {
			t.Fatalf("%s: in the destination %v %v", name, entries, err)
		}
	}
}
