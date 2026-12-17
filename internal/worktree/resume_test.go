package worktree

import (
	"encoding/json"
	"testing"
)

// The oracle is issue 235: a run that replaces or retries an earlier run of its flight starts
// where that run's work ended, not at the base.

// earlier tells the pool which runs came before each run.
func (f *fixture) earlier(m map[string][]string) {
	f.pool.Earlier = func(run string) []string { return m[run] }
}

// preparedEvent returns the last worktree.prepared event on the repository's stream.
func (f *fixture) preparedEvent() Prepared {
	f.t.Helper()
	events, err := f.store.ReadStream(ctx, Stream("acme", "web"), 0, 1000)
	if err != nil {
		f.t.Fatal(err)
	}
	var out Prepared
	for _, e := range events {
		if e.Type == (Prepared{}).EventType() {
			out = Prepared{}
			if err := json.Unmarshal(e.Payload, &out); err != nil {
				f.t.Fatal(err)
			}
		}
	}
	return out
}

func (f *fixture) resumeRef(l Lease) string {
	f.t.Helper()
	got, err := f.g.run(ctx, f.pool.basePath(f.repo), "rev-parse", "--verify", "--quiet", ResumeRef(l.Branch))
	if err != nil {
		return ""
	}
	return got
}

// A retry starts at the last commit of the run before it, on a branch of its own, and the base it
// is judged against is where that work forks from the base branch.
func TestFreshLeaseContinuesTheEarlierRunsWork(t *testing.T) {
	f := open(t)
	f.earlier(map[string][]string{"f1#2": {"f1#1"}})
	base := f.head(f.work)
	l1, err := f.pool.Acquire(ctx, f.repo, "f1#1", "main")
	if err != nil {
		t.Fatal(err)
	}
	first := f.commit(l1.Path, "fix.txt", "one")
	tip := f.commit(l1.Path, "fix_test.txt", "two")
	if err := f.pool.Release(ctx, f.repo, l1.Slot, "f1#1", Proof{}); err == nil {
		t.Fatal("the unlanded work was released")
	}
	// The base moves on before the retry: the work still forks from where it did.
	f.commit(f.work, "NEWS.md", "news\n")
	f.must(f.g.run(ctx, f.work, "push", "--quiet", "origin", "HEAD:main"))

	l2, err := f.pool.Acquire(ctx, f.repo, "f1#2", "main")
	if err != nil {
		t.Fatal(err)
	}
	if l2.Slot == l1.Slot || l2.Branch == l1.Branch || l2.Branch != branch("f1-2", "f1#2") {
		t.Fatalf("the retry's lease %+v after %+v", l2, l1)
	}
	if l2.Resume != tip || l2.ResumeRun != "f1#1" || l2.BaseSHA != base {
		t.Fatalf("the retry continues %q of %q on base %q, want %q of f1#1 on %q", l2.Resume, l2.ResumeRun, l2.BaseSHA, tip, base)
	}
	if f.head(l2.Path) != tip {
		t.Fatalf("the retry's slot is at %s, want %s", f.head(l2.Path), tip)
	}
	if br, _ := f.g.run(ctx, l2.Path, "branch", "--show-current"); br != l2.Branch {
		t.Fatalf("the retry works on %q", br)
	}
	if got := f.resumeRef(l2); got != tip {
		t.Fatalf("the resume ref is %q, want %q", got, tip)
	}
	if p := f.preparedEvent(); p.Resumed != tip || p.ResumedFrom != "f1#1" || p.BaseSHA != base {
		t.Fatalf("the prepared event: %+v", p)
	}
	if s := f.slot(l2.Slot); s.BaseSHA != base || s.Prep != PrepReady {
		t.Fatalf("the retry's slot %+v", s)
	}
	// The earlier run's slot and branch are as it left them.
	if s := f.slot(l1.Slot); s.State != StateQuarantined || s.Head != tip {
		t.Fatalf("the earlier run's slot %+v", s)
	}
	if got, _ := f.g.run(ctx, f.pool.basePath(f.repo), "rev-parse", l1.Branch); got != tip {
		t.Fatalf("the earlier branch moved to %s", got)
	}
	if ok, _ := f.g.isAncestor(ctx, l2.Path, first, "HEAD"); !ok {
		t.Fatal("the retry lost the first commit")
	}

	// Restarting the retry's preparation keeps what it holds: the branch is ahead of its base.
	again, err := f.pool.Acquire(ctx, f.repo, "f1#2", "main")
	if err != nil || f.head(again.Path) != tip || again.BaseSHA != base {
		t.Fatalf("a held retry: %+v, %v", again, err)
	}
}

// The newest earlier run with work wins; a run that left nothing, or whose work landed, is skipped.
func TestResumeSkipsRunsWithNothingToContinue(t *testing.T) {
	f := open(t)
	f.pool.Max = 4
	f.earlier(map[string][]string{"f1#3": {"f1#2", "f1#1"}})
	l1, err := f.pool.Acquire(ctx, f.repo, "f1#1", "main")
	if err != nil {
		t.Fatal(err)
	}
	tip := f.commit(l1.Path, "fix.txt", "one")
	l2, err := f.pool.Acquire(ctx, f.repo, "f1#2", "main")
	if err != nil {
		t.Fatal(err)
	}
	if l2.Resume != "" {
		t.Fatalf("a run with no earlier work resumed %+v", l2)
	}
	// f1#2 left nothing: f1#3 continues f1#1's work, two runs back.
	l3, err := f.pool.Acquire(ctx, f.repo, "f1#3", "main")
	if err != nil {
		t.Fatal(err)
	}
	if l3.Resume != tip || l3.ResumeRun != "f1#1" {
		t.Fatalf("the third run: %+v, want %s of f1#1", l3, tip)
	}
}

// With nothing to continue, or no word of the earlier runs, a lease starts at the base and keeps no
// resume ref.
func TestLeaseWithNoEarlierWorkStartsAtTheBase(t *testing.T) {
	f := open(t)
	f.pool.Max = 6
	base := f.head(f.work)
	f.earlier(map[string][]string{"f1#2": {"f1#1"}})
	for _, run := range []string{"f1#2", "g1#1"} {
		l, err := f.pool.Acquire(ctx, f.repo, run, "main")
		if err != nil {
			t.Fatal(err)
		}
		if l.Resume != "" || l.BaseSHA != base || f.head(l.Path) != base || f.resumeRef(l) != "" {
			t.Fatalf("%s: %+v at %s, resume ref %q", run, l, f.head(l.Path), f.resumeRef(l))
		}
		if p := f.preparedEvent(); p.Resumed != "" || p.ResumedFrom != "" {
			t.Fatalf("%s: prepared %+v", run, p)
		}
	}
	f.pool.Earlier = nil
	l1, err := f.pool.Acquire(ctx, f.repo, "f1#1", "main")
	if err != nil {
		t.Fatal(err)
	}
	f.commit(l1.Path, "fix.txt", "one")
	l, err := f.pool.Acquire(ctx, f.repo, "h1#2", "main")
	if err != nil || l.Resume != "" {
		t.Fatalf("a pool told nothing resumed: %+v, %v", l, err)
	}
}

// Work that landed on the base branch is not continued: it is already there.
func TestResumeSkipsWorkThatLanded(t *testing.T) {
	f := open(t)
	f.earlier(map[string][]string{"f1#2": {"f1#1"}})
	l1, err := f.pool.Acquire(ctx, f.repo, "f1#1", "main")
	if err != nil {
		t.Fatal(err)
	}
	f.commit(l1.Path, "fix.txt", "one")
	f.must(f.g.run(ctx, l1.Path, "push", "--quiet", "origin", "HEAD:main"))
	l2, err := f.pool.Acquire(ctx, f.repo, "f1#2", "main")
	if err != nil {
		t.Fatal(err)
	}
	if l2.Resume != "" || l2.BaseSHA != f.head(l1.Path) {
		t.Fatalf("a retry after the work landed: %+v", l2)
	}
}
