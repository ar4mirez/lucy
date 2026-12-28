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
	// The other backup holds on for longer than the limit; recording a call takes far less than it.
	const callLimit, hold = time.Second, 1500 * time.Millisecond
	held := &heldBackups{}
	f := start(t, os.Geteuid(), 0, func(o *Options) { o.Backups = held; o.CallTimeout = callLimit })
	held.mu.Lock()
	done := map[string]chan error{}
	for method, params := range map[string]any{
		api.MethodBackupTake: api.NoParams{},
		api.MethodBackupCopy: api.BackupCopyParams{To: "/offsite"},
	} {
		ended := make(chan error, 1)
		done[method] = ended
		go func() { ended <- f.client.Call(ctx, method, params, nil) }()
	}
	time.Sleep(hold)
	held.mu.Unlock()
	for method, ended := range done {
		if err := <-ended; err != nil {
			t.Errorf("%s while another backup held the lock: %v", method, err)
		}
	}
}
