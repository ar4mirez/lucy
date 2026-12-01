package shadow

import (
	"context"

	"github.com/ar4mirez/lucy/internal/pathguard"
)

// SetReplay swaps the replay a Recorder runs, for tests of what it does when a replay fails.
func SetReplay(r *Recorder, f func(ctx context.Context, dir string, guard *pathguard.Guard, t Task) (Replayed, error)) {
	r.replay = f
}
