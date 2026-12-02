// Package backup is lucy's database backup (LUCY-OPS-003): a daily online copy of the event store
// into lucy's state directory, verified (SQLite's integrity check and the audit hash chain, on the
// copy itself) and recorded; the last Keep kept; and a copy to a directory the owner names, off the
// machine. The database holds no credential: the vault, its keys and the passphrase live apart and
// are never part of a backup.
package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ar4mirez/lucy/internal/audit"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/pathguard"
)

// Keep is how many backups lucy keeps in its state directory.
const Keep = 7

// Every is how often the daemon takes one.
const Every = 24 * time.Hour

// Stream is the backups' stream.
const Stream = "backups"

const stamp = "20060102T150405Z"

var nameRE = regexp.MustCompile(`^lucy-(\d{8}T\d{6}Z)-seq(\d+)\.db$`)

// Taken records a backup lucy took and verified.
type Taken struct {
	File   string `json:"file"` // its name in lucy's backups directory
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
	Seq    int64  `json:"seq"` // the last event it holds, at least
}

// Copied records a backup copied to a directory the owner named, and verified there.
type Copied struct {
	File   string `json:"file"`
	To     string `json:"to"` // the copy's path
	SHA256 string `json:"sha256"`
}

// EventType and EventVersion implement eventstore.Payload.
func (Taken) EventType() string  { return "backup.taken" }
func (Taken) EventVersion() int  { return 1 }
func (Copied) EventType() string { return "backup.copied" }
func (Copied) EventVersion() int { return 1 }

// Payloads are the backups' event types.
func Payloads() []eventstore.Payload { return []eventstore.Payload{Taken{}, Copied{}} }

// Dir is lucy's backups directory: backups/ in its state directory.
func Dir() (string, error) {
	d, err := eventstore.StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "backups"), nil
}

// Info is one backup in lucy's backups directory.
type Info struct {
	Path  string
	Name  string
	At    time.Time
	Seq   int64
	Bytes int64
}

// List returns the backups in dir, newest first. A directory that does not exist holds none.
func List(dir string) ([]Info, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Info
	for _, e := range entries {
		m := nameRE.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() {
			continue
		}
		at, err1 := time.Parse(stamp, m[1])
		seq, err2 := strconv.ParseInt(m[2], 10, 64)
		fi, err3 := e.Info()
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		out = append(out, Info{Path: filepath.Join(dir, e.Name()), Name: e.Name(), At: at, Seq: seq, Bytes: fi.Size()})
	}
	slices.SortFunc(out, func(a, b Info) int { return strings.Compare(b.Name, a.Name) })
	return out, nil
}

// Take backs the store up into dir, verifies the copy, records it as actor, and removes all but
// the newest Keep backups there, through the path guard with dir as its only root.
func Take(ctx context.Context, s *eventstore.Store, dir, actor string, now time.Time) (Info, error) {
	head, err := s.Head(ctx)
	if err != nil {
		return Info{}, err
	}
	name := fmt.Sprintf("lucy-%s-seq%d.db", now.UTC().Format(stamp), head)
	path, seq, err := s.BackupTo(ctx, dir, name)
	if err != nil {
		return Info{}, err
	}
	if err := Verify(ctx, path, seq); err != nil {
		return Info{}, fmt.Errorf("backup: %s does not verify: %w", name, err)
	}
	sum, size, err := fileSum(path)
	if err != nil {
		return Info{}, err
	}
	if _, err := s.Append(ctx, Stream, eventstore.AnyVersion, actor, Taken{File: name, Bytes: size, SHA256: sum, Seq: seq}); err != nil {
		return Info{}, err
	}
	if err := Prune(dir, Keep); err != nil {
		return Info{}, err
	}
	return Info{Path: path, Name: name, At: now.UTC().Truncate(time.Second), Seq: seq, Bytes: size}, nil
}

// Verify opens a backup read-only and checks it: SQLite's integrity check, every event up to at
// least seq present, and the audit hash chain over all of it.
func Verify(ctx context.Context, path string, seq int64) error {
	snap, err := eventstore.OpenSnapshot(path)
	if err != nil {
		return err
	}
	defer snap.Close() //nolint:errcheck // read-only
	if err := snap.IntegrityCheck(ctx); err != nil {
		return err
	}
	h, err := snap.Head(ctx)
	if err != nil {
		return err
	}
	if h < seq {
		return fmt.Errorf("it holds events up to %d, fewer than the %d it should", h, seq)
	}
	if _, err := audit.VerifyStore(ctx, snap); err != nil {
		return fmt.Errorf("the audit chain: %w", err)
	}
	return nil
}

// Prune removes all but the newest keep backups in dir, through the path guard.
func Prune(dir string, keep int) error {
	all, err := List(dir)
	if err != nil || len(all) <= keep {
		return err
	}
	// The guard holds its root symlink-resolved and refuses a path spelled through a link to it
	// (on macOS, /var is /private/var), so the backups are named through the resolved directory.
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	g, err := pathguard.New(home, pathguard.Root{Kind: pathguard.Scratch, Path: real})
	if err != nil {
		return err
	}
	for _, b := range all[keep:] {
		if err := g.RemoveAll(filepath.Join(real, b.Name)); err != nil {
			return err
		}
	}
	return nil
}

func fileSum(path string) (string, int64, error) {
	f, err := os.Open(path) // #nosec G304 -- a backup in lucy's own backups directory, or its verified copy
	if err != nil {
		return "", 0, err
	}
	defer f.Close() //nolint:errcheck // read-only
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// ErrDestination refuses a destination for a copy.
var ErrDestination = errors.New("backup: refused destination")

// Destination checks to as a directory for a copy off the machine, by CopyTo's rules: an existing
// directory, given as an absolute path, that only its owner can write, not inside any of lucy's own
// directories (own), and not /, the home directory or a directory holding it. It returns to
// resolved, and a path guard whose only root it is, for removing what a copy wrote there.
func Destination(to string, own []string) (string, *pathguard.Guard, error) {
	if !filepath.IsAbs(to) {
		return "", nil, fmt.Errorf("%w: %q is not an absolute path", ErrDestination, to)
	}
	real, err := filepath.EvalSymlinks(to)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil, fmt.Errorf("%w: %s does not exist", ErrDestination, to)
	}
	if err != nil {
		return "", nil, fmt.Errorf("%w: %v", ErrDestination, err)
	}
	fi, err := os.Stat(real)
	switch {
	case err != nil:
		return "", nil, fmt.Errorf("%w: %v", ErrDestination, err)
	case !fi.IsDir():
		return "", nil, fmt.Errorf("%w: %s is not a directory", ErrDestination, to)
	case fi.Mode().Perm()&0o022 != 0:
		return "", nil, fmt.Errorf("%w: others can write to %s (mode %04o)", ErrDestination, to, fi.Mode().Perm())
	}
	for _, d := range own {
		if d == "" {
			continue
		}
		rd, err := filepath.EvalSymlinks(d)
		if err != nil {
			rd = filepath.Clean(d)
		}
		if rel, err := filepath.Rel(rd, real); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", nil, fmt.Errorf("%w: %s is inside lucy's own %s", ErrDestination, to, d)
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", nil, err
	}
	if rh, err := filepath.EvalSymlinks(home); err == nil {
		home = rh
	}
	if err := pathguard.CheckRoot(home, real); err != nil {
		return "", nil, fmt.Errorf("%w: %s is /, your home directory or holds it; name a directory inside one", ErrDestination, to)
	}
	g, err := pathguard.New(home, pathguard.Root{Kind: pathguard.Scratch, Path: real})
	if err != nil {
		return "", nil, fmt.Errorf("%w: %v", ErrDestination, err)
	}
	return real, g, nil
}

// CreatePrivate creates name in dir, a directory Destination returned, as a new 0600 file that
// never replaces one, and refuses the directory when the new file is not kept private there (as on
// a FAT or SMB mount whose options set every file's mode); what it made is then removed through g.
func CreatePrivate(g *pathguard.Guard, dir, name string) (*os.File, error) {
	p := filepath.Join(dir, name)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- a new file in a directory Destination checked
	if errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("%w: %s is already there", ErrDestination, p)
	}
	if err != nil {
		return nil, err
	}
	if err := keptPrivate(f, dir); err != nil {
		_ = f.Close()      // the refusal is what matters
		_ = g.RemoveAll(p) // lucy's own new file, through the guard
		return nil, err
	}
	return f, nil
}

// CopyTo copies backup b to the directory to, as a new 0600 file with the same name, verifies the
// copy (the same checks as the original, and the same SHA-256) and records it as actor. It writes a
// temporary file first and links it into place once verified (or, on a filesystem that cannot
// hard-link, copies it into a new file there and checks it again), so a failed copy leaves nothing
// under the backup's name, and it never replaces a file: a backup already there is a refused
// destination. It removes only what it wrote, through the path guard with to as its only root.
// to must be an existing directory, given as an absolute path, that only its owner can write, and
// not inside any of lucy's own directories (own), where a copy would not survive losing them, nor
// /, the home directory or a directory holding it.
func CopyTo(ctx context.Context, s *eventstore.Store, b Info, to string, own []string, actor string) (string, error) {
	real, g, err := Destination(to, own)
	if err != nil {
		return "", err
	}
	dst := filepath.Join(real, b.Name)
	if _, err := os.Lstat(dst); err == nil {
		return "", fmt.Errorf("%w: this backup is already at %s", ErrDestination, dst)
	}
	sum, _, err := fileSum(b.Path)
	if err != nil {
		return "", err
	}
	tmp, err := copyTemp(b.Path, real)
	if tmp != "" {
		defer g.RemoveAll(tmp) //nolint:errcheck // best effort; lucy's own temporary file, gone or linked
	}
	if err != nil {
		return "", err
	}
	got, _, err := fileSum(tmp)
	if err != nil {
		return "", err
	}
	if got != sum {
		return "", fmt.Errorf("backup: the copy in %s differs from the backup", real)
	}
	if err := Verify(ctx, tmp, b.Seq); err != nil {
		return "", fmt.Errorf("backup: the copy in %s does not verify: %w", real, err)
	}
	err = link(tmp, dst)
	if cannotLink(err) {
		err = copyInPlace(g, tmp, dst, sum)
	}
	if errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("%w: this backup is already at %s", ErrDestination, dst)
	}
	if err != nil {
		return "", err
	}
	if err := syncDir(real); err != nil {
		return "", err
	}
	if _, err := s.Append(ctx, Stream, eventstore.AnyVersion, actor, Copied{File: b.Name, To: dst, SHA256: sum}); err != nil {
		return "", err
	}
	return dst, nil
}

// link puts a verified temporary copy in place; a variable so tests can stand in a filesystem that
// cannot hard-link.
var link = os.Link

// cannotLink reports whether err is a filesystem that cannot hard-link, such as FAT, exFAT or an
// SMB share without unix extensions.
func cannotLink(err error) bool {
	for _, e := range []error{syscall.EPERM, syscall.ENOTSUP, syscall.EOPNOTSUPP, syscall.ENOSYS, syscall.EXDEV} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// copyInPlace copies the verified temporary file tmp to dst, a new 0600 file that never replaces
// one, flushed to disk and checked against sum. If it fails after creating dst, it removes dst
// through g.
func copyInPlace(g *pathguard.Guard, tmp, dst, sum string) error {
	created, err := copyNew(tmp, dst)
	if err == nil {
		var got string
		if got, _, err = fileSum(dst); err == nil && got != sum {
			err = fmt.Errorf("backup: the copy at %s differs from the backup", dst)
		}
	}
	if err != nil && created {
		_ = g.RemoveAll(dst) // the copy error is the one to report
	}
	return err
}

// copyTemp copies src to a new temporary 0600 file in dir, flushed to disk. It returns the file's
// path once it exists, even on error; the caller removes it.
func copyTemp(src, dir string) (string, error) {
	in, err := os.Open(src) // #nosec G304 -- a backup in lucy's own backups directory
	if err != nil {
		return "", err
	}
	defer in.Close() //nolint:errcheck // read-only
	out, err := createTemp(dir, ".lucy-backup-*.tmp")
	if err != nil {
		return "", err
	}
	if err := keptPrivate(out, dir); err != nil {
		_ = out.Close() // the refusal is the one to report
		return out.Name(), err
	}
	return out.Name(), writeAll(out, in)
}

// createTemp creates the temporary copy; a variable so tests can stand in a filesystem that does not
// keep a file's mode.
var createTemp = os.CreateTemp

// keptPrivate refuses dir, as a destination, when a new file f there is not a regular file only the
// owner can use (no group or other permission) and owns, as on a FAT, exFAT or CIFS mount whose
// options set every file's mode and owner.
func keptPrivate(f *os.File, dir string) error {
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	uid, euid := fileOwner(fi), os.Geteuid()
	if fi.Mode().IsRegular() && fi.Mode().Perm()&0o077 == 0 && uid == euid {
		return nil
	}
	return fmt.Errorf("%w: files in %s are not kept private (mode %04o, owner uid %d): mount it with "+
		"uid=%d,fmask=0177,dmask=0077 (vfat or exFAT) or uid=%d,file_mode=0600,dir_mode=0700 (CIFS), or choose another directory",
		ErrDestination, dir, fi.Mode().Perm(), uid, euid, euid)
}

// fileOwner is the uid that owns fi, or -1 when unknown; a variable so tests can stand in a file
// another user owns.
var fileOwner = func(fi os.FileInfo) int {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid)
	}
	return -1
}

// copyNew copies src to a new 0600 file dst, flushed to disk, never replacing a file. created
// reports whether it made dst.
func copyNew(src, dst string) (created bool, err error) {
	in, err := os.Open(src) // #nosec G304 -- lucy's own temporary copy
	if err != nil {
		return false, err
	}
	defer in.Close()                                                       //nolint:errcheck // read-only
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- a new file in the directory the owner named, checked
	if err != nil {
		return false, err
	}
	return true, writeAll(out, in)
}

// writeAll copies in to out, syncs and closes out.
func writeAll(out *os.File, in io.Reader) error {
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close() // the copy error is the one to report
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close() // the sync error is the one to report
		return err
	}
	return out.Close()
}

// syncDir flushes dir's entries, so a linked copy survives a crash.
func syncDir(dir string) error {
	d, err := os.Open(dir) // #nosec G304 -- the directory the owner named, checked above
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return err
	}
	return d.Close()
}
