package eventstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// BackupTo writes a consistent copy of the store, taken while it runs (VACUUM INTO), into dir as
// name, 0600 in a 0700 directory lucy owns that is not inside a git work tree. It writes a
// temporary file first and links it into place, so a backup is either whole or absent, and never
// replaces a file already there. It returns the copy's path and the last event it holds.
func (s *Store) BackupTo(ctx context.Context, dir, name string) (path string, seq int64, err error) {
	if name == "" || filepath.Base(name) != name || name == "." || name == ".." {
		return "", 0, fmt.Errorf("%w: backup name %q", ErrInsecurePath, name)
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return "", 0, err
	}
	if err := prepareDir(dir); err != nil {
		return "", 0, err
	}
	if seq, err = head(ctx, s.reader); err != nil {
		return "", 0, err
	}
	f, err := os.CreateTemp(dir, ".backup-*.tmp")
	if err != nil {
		return "", 0, err
	}
	tmp := f.Name()
	defer os.Remove(tmp) //nolint:errcheck // best effort; gone already after a successful link
	if err := f.Close(); err != nil {
		return "", 0, err
	}
	// VACUUM INTO, on the writer (a read-only connection may not run it), copies one consistent
	// view: every event up to some head at least seq.
	if _, err := s.writer.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
		return "", 0, fmt.Errorf("eventstore: backup: %w", err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return "", 0, err
	}
	if err := syncPath(tmp); err != nil {
		return "", 0, err
	}
	path = filepath.Join(dir, name)
	if err := os.Link(tmp, path); err != nil {
		return "", 0, fmt.Errorf("eventstore: backup: %w", err)
	}
	if err := syncPath(dir); err != nil {
		return "", 0, err
	}
	return path, seq, nil
}

// OpenSnapshot opens a backup or snapshot file read-only, to verify it: it runs no migration,
// projection or write, and refuses a file that is not a regular file only its owner can read.
// Only reads work on the result.
func OpenSnapshot(path string) (*Store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := checkOwned(abs, false); err != nil {
		return nil, err
	}
	r, err := sql.Open("sqlite", snapshotDSN(abs))
	if err != nil {
		return nil, err
	}
	return &Store{path: abs, reader: r}, nil
}

// IntegrityCheck runs SQLite's integrity check on the store's file and returns an error naming the
// first problem it reports.
func (s *Store) IntegrityCheck(ctx context.Context) error {
	var res string
	if err := s.reader.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&res); err != nil {
		return err
	}
	if res != "ok" {
		return errors.New("eventstore: integrity check: " + res)
	}
	return nil
}
