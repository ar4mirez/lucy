package daemon

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/backup"
)

// The oracle is LUCY-OPS-003: the daemon takes its first daily backup on its own, shortly after it
// starts, and a daemon stopped before then takes none.
func TestTheFirstBackupComesShortlyAfterStart(t *testing.T) {
	t.Run("after the delay", func(t *testing.T) {
		o := opts(shortTempDir(t))
		o.BackupDelay = -1 // at once
		startDaemon(t, o)
		dir := filepath.Join(o.SnapshotDir, "backups")
		deadline := time.Now().Add(10 * time.Second)
		for {
			all, err := backup.List(dir)
			if err == nil && len(all) == 1 {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("no backup at start in 10s: %v %v", all, err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
	t.Run("not before it", func(t *testing.T) {
		o := opts(shortTempDir(t))
		o.BackupDelay = time.Hour
		r := startDaemon(t, o)
		time.Sleep(200 * time.Millisecond)
		r.cancel()
		if err := r.wait(t); err != nil {
			t.Fatal(err)
		}
		if all, _ := backup.List(filepath.Join(o.SnapshotDir, "backups")); len(all) != 0 {
			t.Fatalf("a backup before the delay: %v", all)
		}
	})
}
