package shadow_test

import (
	"context"
	"errors"
	"github.com/ar4mirez/lucy/internal/pathguard"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/shadow"
)

func TestImportsAreRecordedOnceForAnAdmittedOrg(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	reg, err := eventstore.NewRegistry(shadow.Payloads()...)
	if err != nil {
		t.Fatal(err)
	}
	st, err := eventstore.Open(ctx, filepath.Join(dir, "lucy", "lucy.db"), eventstore.Options{Registry: reg,
		Projectors: []eventstore.Projector{shadow.Projector{}}, SnapshotDir: filepath.Join(dir, "lucy", "state")})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	f, err := os.Open("testdata/tasks.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := shadow.Parse(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	rec := &shadow.Recorder{Store: st, Known: func(org string) bool { return org == "acme" }}
	for _, tk := range tasks {
		if out, err := rec.Import(ctx, "owner", tk); err != nil || out != shadow.Recorded {
			t.Fatalf("import %s: %v, %v", tk.ID, out, err)
		}
	}
	if out, err := rec.Import(ctx, "owner", tasks[0]); err != nil || out != shadow.Unchanged {
		t.Fatalf("again: %v, %v", out, err)
	}
	changed := tasks[0]
	changed.Goal = "something else"
	if _, err := rec.Import(ctx, "owner", changed); !errors.Is(err, shadow.ErrConflict) {
		t.Fatalf("other contents: %v", err)
	}
	other := tasks[0]
	other.Org = "beta"
	if _, err := rec.Import(ctx, "owner", other); !errors.Is(err, shadow.ErrUnknownOrg) {
		t.Fatalf("another org: %v", err)
	}
	bad := tasks[0]
	bad.ID = "T 1"
	if _, err := rec.Import(ctx, "owner", bad); !errors.Is(err, shadow.ErrRefused) {
		t.Fatalf("an invalid task: %v", err)
	}
	rows, err := shadow.List(ctx, st, "acme")
	if err != nil || len(rows) != 2 || rows[0].Class != "bugfix" || rows[1].Task != "t-2" || rows[0].Actions != 5 {
		t.Fatalf("rows %+v, %v", rows, err)
	}
	head, _ := st.Head(ctx)
	if head != 2 {
		t.Fatalf("events %d, want one per task", head)
	}
}

// A class whose tasks are not all replayed is blocked; ReplayAll replays them and records each
// replay once; a looser task blocks its class, whatever the others (LUCY-RUN-012).
func TestReplaysAndTheReport(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	reg, err := eventstore.NewRegistry(shadow.Payloads()...)
	if err != nil {
		t.Fatal(err)
	}
	st, err := eventstore.Open(ctx, filepath.Join(dir, "lucy", "lucy.db"), eventstore.Options{Registry: reg,
		Projectors: []eventstore.Projector{shadow.Projector{}}, SnapshotDir: filepath.Join(dir, "lucy", "state")})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rec := &shadow.Recorder{Store: st, Known: func(org string) bool { return org == "acme" }}
	good := tk("green", ask, byOwner, passing, merged)
	loose := tk("green", passing, closed)
	loose.ID = "t-2"
	held := tk("owner", passing, merged)
	held.ID, held.Class = "t-3", "docs"
	for _, task := range []shadow.Task{good, loose, held} {
		if _, err := rec.Import(ctx, "owner", task); err != nil {
			t.Fatal(err)
		}
	}
	classes, _, err := shadow.Report(ctx, st, "acme")
	if err != nil || len(classes) != 2 || !classes[0].Blocked || classes[0].NotReplayed != 2 || classes[0].Verdict != "" {
		t.Fatalf("before any replay: %+v, %v", classes, err)
	}
	if _, _, _, err := rec.ReplayAll(ctx, "owner", "", shadow.ReplayBatch, 0); err == nil {
		t.Fatal("a recorder with no replay directory replayed")
	}
	rec.ReplayDir, rec.Guard = replayer(t)
	// Each call replays at most its limit, and says how many tasks remain.
	if n, failed, left, err := rec.ReplayAll(ctx, "owner", "acme", 2, 0); err != nil || len(failed) != 0 || n != 2 || left != 1 {
		t.Fatalf("first batch: replayed %d, remaining %d, %v", n, left, err)
	}
	if n, failed, left, err := rec.ReplayAll(ctx, "owner", "beta", 2, 0); err != nil || len(failed) != 0 || n != 0 || left != 0 {
		t.Fatalf("another org: replayed %d, remaining %d, %v", n, left, err)
	}
	if n, failed, left, err := rec.ReplayAll(ctx, "owner", "acme", 2, 0); err != nil || len(failed) != 0 || n != 1 || left != 0 {
		t.Fatalf("second batch: replayed %d, remaining %d, %v", n, left, err)
	}
	if n, failed, left, err := rec.ReplayAll(ctx, "owner", "", shadow.ReplayBatch, 0); err != nil || len(failed) != 0 || n != 0 || left != 0 {
		t.Fatalf("replayed again %d, remaining %d, %v", n, left, err)
	}
	classes, tasks, err := shadow.Report(ctx, st, "acme")
	if err != nil {
		t.Fatal(err)
	}
	byClass := map[string]shadow.ClassReport{}
	for _, c := range classes {
		byClass[c.Class] = c
	}
	if c := byClass["bugfix"]; c.Tasks != 2 || c.Counts[shadow.Matching] != 1 || c.Counts[shadow.Looser] != 1 || c.Verdict != shadow.Looser || !c.Blocked {
		t.Fatalf("bugfix %+v", c)
	}
	if c := byClass["docs"]; c.Tasks != 1 || c.Verdict != shadow.Stricter || c.Blocked || c.NotReplayed != 0 {
		t.Fatalf("docs %+v", c)
	}
	if len(tasks) != 3 || len(tasks[0].Points) == 0 {
		t.Fatalf("tasks %+v", tasks)
	}
	head, _ := st.Head(ctx)
	if head != 6 {
		t.Fatalf("events %d, want an import and a replay per task", head)
	}
}

// A task whose replay fails is recorded as failed and skipped: it blocks neither the tasks after it
// nor later calls, shows as failed in the report with its class blocked, and is replayed again only
// when failures recorded before a given point are retried (LUCY-RUN-012).
func TestAFailedReplayIsRecordedAndSkipped(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	reg, err := eventstore.NewRegistry(shadow.Payloads()...)
	if err != nil {
		t.Fatal(err)
	}
	st, err := eventstore.Open(ctx, filepath.Join(dir, "lucy", "lucy.db"), eventstore.Options{Registry: reg,
		Projectors: []eventstore.Projector{shadow.Projector{}}, SnapshotDir: filepath.Join(dir, "lucy", "state")})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rec := &shadow.Recorder{Store: st, Known: func(org string) bool { return org == "acme" }}
	rec.ReplayDir, rec.Guard = replayer(t)
	broken := true
	shadow.SetReplay(rec, func(ctx context.Context, dir string, g *pathguard.Guard, task shadow.Task) (shadow.Replayed, error) {
		if task.ID == "t-1" && broken {
			return shadow.Replayed{}, errors.New("the simulated world would not start")
		}
		return shadow.Replay(ctx, dir, g, task)
	})
	first := tk("green", ask, byOwner, passing, merged) // t-1, first in order
	second := first
	second.ID = "t-2"
	other := tk("owner", passing, toOwner)
	other.ID, other.Class = "t-3", "docs"
	for _, task := range []shadow.Task{first, second, other} {
		if _, err := rec.Import(ctx, "owner", task); err != nil {
			t.Fatal(err)
		}
	}
	n, failed, left, err := rec.ReplayAll(ctx, "owner", "acme", shadow.ReplayBatch, 0)
	if err != nil || n != 2 || left != 0 || len(failed) != 1 || failed[0].Task != "t-1" || !strings.Contains(failed[0].Reason, "would not start") {
		t.Fatalf("the first replay: %d, %+v, %d, %v", n, failed, left, err)
	}
	// Skipped from then on, without blocking anything.
	if n, failed, left, err := rec.ReplayAll(ctx, "owner", "acme", shadow.ReplayBatch, 0); err != nil || n != 0 || len(failed) != 0 || left != 0 {
		t.Fatalf("again: %d, %+v, %d, %v", n, failed, left, err)
	}
	if res, err := rec.ReplayTask(ctx, "owner", "acme", "t-1", 0); err != nil || res.Failed == "" || res.Verdict != "" {
		t.Fatalf("the failed task, asked again: %+v, %v", res, err)
	}
	classes, tasks, err := shadow.Report(ctx, st, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if c := classes[0]; c.Class != "bugfix" || c.Failed != 1 || !c.Blocked || c.Counts[shadow.Matching] != 1 || c.NotReplayed != 0 {
		t.Fatalf("bugfix %+v", c)
	}
	if c := classes[1]; c.Class != "docs" || c.Failed != 0 || c.Blocked {
		t.Fatalf("docs %+v", c)
	}
	if tasks[0].Task != "t-1" || tasks[0].Failed == "" || tasks[0].Verdict != "" {
		t.Fatalf("the failed task %+v", tasks[0])
	}
	// Retrying failures recorded before now: a task that fails again is recorded again, after the
	// cutoff, so a loop of calls with the same cutoff ends.
	head, _ := st.Head(ctx)
	if n, failed, left, err := rec.ReplayAll(ctx, "owner", "acme", shadow.ReplayBatch, head+1); err != nil || n != 0 || len(failed) != 1 || left != 0 {
		t.Fatalf("a retry that fails again: %d, %+v, %d, %v", n, failed, left, err)
	}
	if n, failed, left, err := rec.ReplayAll(ctx, "owner", "acme", shadow.ReplayBatch, head+1); err != nil || n != 0 || len(failed) != 0 || left != 0 {
		t.Fatalf("the same cutoff again: %d, %+v, %d, %v", n, failed, left, err)
	}
	broken = false
	head, _ = st.Head(ctx)
	if n, failed, left, err := rec.ReplayAll(ctx, "owner", "acme", shadow.ReplayBatch, head+1); err != nil || n != 1 || len(failed) != 0 || left != 0 {
		t.Fatalf("a retry that succeeds: %d, %+v, %d, %v", n, failed, left, err)
	}
	classes, _, err = shadow.Report(ctx, st, "acme")
	if err != nil || classes[0].Failed != 0 || classes[0].Blocked || classes[0].Counts[shadow.Matching] != 2 {
		t.Fatalf("after the retry: %+v, %v", classes[0], err)
	}
}
