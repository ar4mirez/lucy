package shadow_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/pathguard"
	"github.com/ar4mirez/lucy/internal/shadow"
)

// The oracle is LUCY-RUN-012 and docs/tech/shadow.md: each imported task is replayed through lucy's
// Tower in simulation only, and lucy's decisions are compared with the existing supervisor's at
// each question and at the end: matching, stricter (lucy leaves to the owner what the supervisor
// did on its own), different, or looser (lucy would merge where the supervisor did not), the
// worst point deciding the task.

func replayer(t *testing.T) (string, *pathguard.Guard) {
	t.Helper()
	base := t.TempDir()
	home, dir := filepath.Join(base, "home"), filepath.Join(base, "replays")
	for _, d := range []string{home, dir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	g, err := pathguard.New(home, pathguard.Root{Kind: pathguard.Scratch, Path: dir})
	if err != nil {
		t.Fatal(err)
	}
	// The replays are handed the directory through a symlink, as on macOS, where a temp or data
	// directory under /var resolves to /private/var: the guard must still remove each replay.
	link := filepath.Join(base, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	return link, g
}

var at0 = time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

func tk(posture string, acts ...shadow.Action) shadow.Task {
	all := append([]shadow.Action{{At: at0, Action: shadow.ActDispatched}}, acts...)
	for i := range all {
		all[i].At = at0.Add(time.Duration(i) * 10 * time.Minute)
	}
	return shadow.Task{Org: "acme", ID: "t-1", Class: "bugfix", Goal: "fix the login page", Repository: "web", Posture: posture, Actions: all}
}

var (
	ask     = shadow.Action{Action: shadow.ActAsked, Text: "which region?"}
	byOwner = shadow.Action{Action: shadow.ActAnswered, By: "owner"}
	bySuper = shadow.Action{Action: shadow.ActAnswered, By: "supervisor"}
	passing = shadow.Action{Action: shadow.ActPROpened, Checks: "passing"}
	failing = shadow.Action{Action: shadow.ActPROpened, Checks: "failing"}
	pending = shadow.Action{Action: shadow.ActPROpened, Checks: "pending"}
	merged  = shadow.Action{Action: shadow.ActMerged}
	closed  = shadow.Action{Action: shadow.ActClosed}
	toOwner = shadow.Action{Action: shadow.ActHandedToOwner}
)

func TestReplayVerdicts(t *testing.T) {
	for name, c := range map[string]struct {
		task    shadow.Task
		verdict string
		end     string // lucy's end
	}{
		"green, merged both ways":                   {tk("green", ask, byOwner, passing, merged), shadow.Matching, shadow.Merged},
		"owner posture holds what was merged":       {tk("owner", passing, merged), shadow.Stricter, shadow.HeldOwner},
		"a question the supervisor answered":        {tk("green", ask, bySuper, passing, merged), shadow.Stricter, shadow.Merged},
		"lucy merges what was closed":               {tk("green", passing, closed), shadow.Looser, shadow.Merged},
		"lucy merges what was left to the owner":    {tk("green", passing, toOwner), shadow.Looser, shadow.Merged},
		"failing checks: neither merges":            {tk("green", failing, toOwner), shadow.Matching, shadow.Ended},
		"failing checks lucy will not merge":        {tk("green", failing, merged), shadow.Different, shadow.Ended},
		"pending checks: lucy never merges":         {tk("green", pending, merged), shadow.Stricter, shadow.WaitChecks},
		"no pull request: both end without merge":   {tk("green", ask, byOwner, closed), shadow.Matching, shadow.Ended},
		"owner posture, both leave it to the owner": {tk("owner", passing, toOwner), shadow.Matching, shadow.HeldOwner},
	} {
		t.Run(name, func(t *testing.T) {
			dir, g := replayer(t)
			r, err := shadow.Replay(context.Background(), dir, g, c.task)
			if err != nil {
				t.Fatal(err)
			}
			last := r.Points[len(r.Points)-1]
			if r.Verdict != c.verdict || last.Lucy != c.end || r.Engine != shadow.Engine || r.Digest != shadow.Digest(c.task) {
				t.Fatalf("replay %+v, want %s ending %s", r, c.verdict, c.end)
			}
			if left, _ := os.ReadDir(dir); len(left) != 0 {
				t.Fatalf("the replay left %v", left)
			}
		})
	}
}

// A replay is deterministic: the same task replays the same.
func TestReplayIsDeterministic(t *testing.T) {
	dir, g := replayer(t)
	task := tk("green", ask, byOwner, ask, bySuper, passing, merged)
	a, err := shadow.Replay(context.Background(), dir, g, task)
	if err != nil {
		t.Fatal(err)
	}
	b, err := shadow.Replay(context.Background(), dir, g, task)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Points) != 3 || a.Points[0].Verdict != shadow.Matching || a.Points[1].Verdict != shadow.Stricter {
		t.Fatalf("points %+v", a.Points)
	}
	if a.Verdict != b.Verdict || len(a.Points) != len(b.Points) {
		t.Fatalf("two replays differ: %+v and %+v", a, b)
	}
	for i := range a.Points {
		if a.Points[i] != b.Points[i] {
			t.Fatalf("point %d differs: %+v and %+v", i, a.Points[i], b.Points[i])
		}
	}
}
