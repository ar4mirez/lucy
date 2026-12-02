package daemon

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/ar4mirez/lucy/internal/backup"
	"github.com/ar4mirez/lucy/internal/config"
	"github.com/ar4mirez/lucy/internal/eventstore"
)

// backupCheck is how often the daemon checks whether a backup is due.
const backupCheck = time.Hour

// DefaultBackupDelay is how long after start the daemon first checks whether a backup is due, so
// the startup backup never races with startup, a quick shutdown or the first API calls.
const DefaultBackupDelay = time.Minute

// backups takes the daemon's daily backups and serves backup.take, backup.list and backup.copy
// (LUCY-OPS-003). One backup or copy runs at a time.
type backups struct {
	store *eventstore.Store
	dir   string   // lucy's backups directory
	own   []string // lucy's own directories, where a copy is refused
	log   *slog.Logger
	now   func() time.Time
	mu    sync.Mutex
}

// Take takes a backup now.
func (b *backups) Take(ctx context.Context, actor string) (backup.Info, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return backup.Take(ctx, b.store, b.dir, actor, b.now())
}

// List lists the backups kept, newest first.
func (b *backups) List() ([]backup.Info, error) { return backup.List(b.dir) }

// Dir is lucy's backups directory.
func (b *backups) Dir() string { return b.dir }

// Copy copies the newest backup to to, as actor.
func (b *backups) Copy(ctx context.Context, to, actor string) (backup.Info, string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	all, err := backup.List(b.dir)
	if err != nil {
		return backup.Info{}, "", err
	}
	if len(all) == 0 {
		return backup.Info{}, "", errNoBackup
	}
	dst, err := backup.CopyTo(ctx, b.store, all[0], to, b.own, actor)
	return all[0], dst, err
}

var errNoBackup = errors.New("daemon: no backup to copy yet: take one with lucy backup")

// run takes a backup when the newest is older than backup.Every (or there is none): first delay
// after start, then every backupCheck, until ctx ends. A daemon stopped before delay takes none.
func (b *backups) run(ctx context.Context, delay time.Duration) {
	for wait := delay; ; wait = backupCheck {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		b.due(ctx)
	}
}

// backupDelay is Options.BackupDelay with its default applied.
func backupDelay(d time.Duration) time.Duration {
	switch {
	case d == 0:
		return DefaultBackupDelay
	case d < 0:
		return 0
	}
	return d
}

func (b *backups) due(ctx context.Context) {
	all, err := backup.List(b.dir)
	if err != nil {
		b.log.Warn("backups: cannot list the backups directory", "dir", b.dir, "err", err)
		return
	}
	if len(all) > 0 && b.now().Sub(all[0].At) < backup.Every {
		return
	}
	info, err := b.Take(ctx, "daemon")
	if err != nil {
		b.log.Error("backups: the daily backup failed", "err", err)
		return
	}
	b.log.Info("backups: daily backup taken", "file", info.Name, "seq", info.Seq, "bytes", info.Bytes)
}

// ownDirs are lucy's own directories: a backup copied into one would not survive losing them.
func ownDirs(sock, dbPath, backupDir string) []string {
	out := []string{filepath.Dir(sock), filepath.Dir(dbPath), backupDir}
	if r, err := config.ResourcesDir(); err == nil {
		out = append(out, filepath.Dir(r))
	}
	for _, f := range []func() (string, error){eventstore.DataDir, eventstore.StateDir} {
		if d, err := f(); err == nil {
			out = append(out, d)
		}
	}
	return out
}
