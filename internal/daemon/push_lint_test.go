package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/publictext"
	"github.com/ar4mirez/lucy/internal/runner"
)

// The lint reads the commits a run adds, not those already on the commit it started at or on its
// base (issue 293): an inherited commit whose message the lint would flag is not reported, and a
// commit the run adds still is.
func TestLintCommitsSkipsWhatTheRunDidNotAdd(t *testing.T) {
	dir := t.TempDir()
	gitRun(t, dir, "init", "--quiet", "-b", "main")
	add := func(name, msg string) string {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		gitRun(t, dir, "add", name)
		gitRun(t, dir, "commit", "--quiet", "-m", msg)
		return gitRun(t, dir, "rev-parse", "HEAD")
	}
	base := add("a", "the base")
	gitRun(t, dir, "checkout", "--quiet", "-b", "pr")
	inherited := add("b", "inherited, built in /home/alice/app")
	gitRun(t, dir, "checkout", "--quiet", "main")
	add("c", "the base moves on, in /home/bob/app")
	tip := gitRun(t, dir, "rev-parse", "HEAD")
	gitRun(t, dir, "checkout", "--quiet", "pr")
	gitRun(t, dir, "merge", "--quiet", "--no-ff", "-m", "Merge commit '"+tip+"'", tip)
	merged := gitRun(t, dir, "rev-parse", "HEAD")
	ctx := context.Background()
	org := publictext.Org{}

	// From the base alone, the inherited commit and the newer base commit the merge brings are in range.
	all, err := lintCommits(ctx, dir, base, merged, org)
	if err != nil || len(all) != 2 {
		t.Fatalf("from the base: %v, %v", all, err)
	}
	// From the commit the run started at, the merge of the base (a real commit's id) is clean.
	got, err := lintCommits(ctx, dir, tip, merged, org, inherited)
	if err != nil || len(got) != 0 {
		t.Fatalf("an inherited commit and a merge message with a commit id: %v, %v", got, err)
	}
	// A commit the run adds is still linted, whatever it builds on.
	own := add("d", "added by the run, read from /home/carol/app")
	got, err = lintCommits(ctx, dir, tip, own, org, inherited)
	if err != nil || len(got) != 1 || !strings.Contains(got[0].Where, own[:7]) || got[0].Rule != publictext.RuleLocalPath {
		t.Fatalf("a commit the run adds: %v, %v", got, err)
	}
	// An unknown 40-hex token that is no commit of the repository is still a secret, outside a merge.
	bad := add("e", "see "+"9f3ac1e07b5d82469e0f4a13c8d7256b01e9a4f7"+" for details")
	got, err = lintCommits(ctx, dir, tip, bad, org, inherited, own)
	if err != nil || len(got) != 1 || got[0].Rule != publictext.RuleSecret {
		t.Fatalf("an id that is no commit: %v, %v", got, err)
	}
	// An id that is a commit of the repository is not.
	ok := add("f", "revert of "+inherited)
	got, err = lintCommits(ctx, dir, tip, ok, org, inherited, bad)
	if err != nil || len(got) != 0 {
		t.Fatalf("an id that is a commit: %v, %v", got, err)
	}
}

// A refresh run that pushes the merge of the base into a pull request's branch is not refused for
// a commit the pull request already holds, whose message the lint flags, nor for the merge
// message's commit id; a commit it adds with such a message still is (issue 293).
func TestThePushGateLintsOnlyWhatARefreshRunAdds(t *testing.T) {
	const branch = "lucy/f1-earlier"
	var head, tip string
	f := startPushFixtureFor(t, true, false, func(src, remote string) runner.Task {
		gitRun(t, src, "checkout", "--quiet", "-b", "pr")
		if err := os.WriteFile(filepath.Join(src, "ok.txt"), []byte("ok\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		gitRun(t, src, "add", "ok.txt")
		gitRun(t, src, "commit", "--quiet", "-m", "the flight's work, built in /home/alice/app")
		head = gitRun(t, src, "rev-parse", "HEAD")
		gitRun(t, src, "push", "--quiet", remote, "HEAD:refs/heads/"+branch, "HEAD:refs/pull/7/head")
		gitRun(t, src, "checkout", "--quiet", "main")
		if err := os.WriteFile(filepath.Join(src, "other.txt"), []byte("ok\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		gitRun(t, src, "add", "other.txt")
		gitRun(t, src, "commit", "--quiet", "-m", "someone else's change")
		tip = gitRun(t, src, "rev-parse", "HEAD")
		gitRun(t, src, "push", "--quiet", remote, "HEAD:main")
		return runner.Task{Run: "f1#1", Org: "acme", Project: "web", Flight: "f1", Generation: 1, Goal: "g", Base: "main",
			Head: head, PullRequest: 7, Refresh: branch}
	})
	f.git("merge", "--quiet", "--no-ff", "-m", "Merge commit '"+tip+"'", tip)
	d := f.clear(f.git("rev-parse", "HEAD"))
	if !d.Cleared || d.Branch != branch {
		t.Fatalf("the merge of the base over an inherited commit: %+v", d)
	}
	f.write("more.txt", "more\n")
	d = f.clear(f.commit("added by the run, read from /home/bob/app"))
	if d.Cleared || strings.Join(failed(d), ",") != "public-text" {
		t.Fatalf("a commit the run adds with a local path: %+v", d)
	}
}
