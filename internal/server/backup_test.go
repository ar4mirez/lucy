package server

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/backup"
)

// heldBackups takes a backup only once its lock is free, as the daemon's does, and fails a take
// whose context has ended.
type heldBackups struct{ mu sync.Mutex }

func (h *heldBackups) Take(ctx context.Context, _ string) (backup.Info, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return backup.Info{}, err
	}
	return backup.Info{Name: "lucy-20261201T000000Z-seq1.db", At: time.Now(), Seq: 1}, nil
}

func (h *heldBackups) List() ([]backup.Info, error) { return nil, nil }
func (h *heldBackups) Dir() string                  { return "" }
func (h *heldBackups) Copy(ctx context.Context, _, _ string) (backup.Info, string, error) {
	b, err := h.Take(ctx, "")
	return b, "/offsite/" + b.Name, err
}

// A backup.take or backup.copy that waits for another backup (the daemon's daily one) longer than
// an ordinary call's deadline still runs: the work has a deadline of its own.
func TestBackupOutlastsTheCallDeadline(t *testing.T) {
	held := &heldBackups{}
	f := start(t, os.Geteuid(), 0, func(o *Options) { o.Backups = held; o.CallTimeout = 50 * time.Millisecond })
	for _, method := range []string{api.MethodBackupTake, api.MethodBackupCopy} {
		held.mu.Lock()
		done := make(chan error, 1)
		go func() {
			var params any = api.NoParams{}
			if method == api.MethodBackupCopy {
				params = api.BackupCopyParams{To: "/offsite"}
			}
			done <- f.client.Call(ctx, method, params, nil)
		}()
		time.Sleep(300 * time.Millisecond)
		held.mu.Unlock()
		if err := <-done; err != nil {
			t.Errorf("%s while another backup held the lock: %v", method, err)
		}
	}
}
