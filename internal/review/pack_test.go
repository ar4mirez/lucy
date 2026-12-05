package review_test

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/review"
)

func packRepo(t *testing.T, before, after map[string]string) (dir, base, head string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir = t.TempDir()
	git(t, dir, "init", "--quiet")
	for name, text := range before {
		write(t, dir, name, text)
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "--quiet", "-m", "base")
	base = git(t, dir, "rev-parse", "HEAD")
	for name, text := range after {
		write(t, dir, name, text)
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "--quiet", "-m", "change")
	return dir, base, git(t, dir, "rev-parse", "HEAD")
}

func filePaths(files []review.File) []string {
	paths := make([]string, 0, len(files))
	for _, file := range files {
		paths = append(paths, file.Path)
	}
	return paths
}

func TestReviewPackTaskChangedFilesAndReferences(t *testing.T) {
	const (
		goal       = "Clean up the checkout."
		acceptance = "1. Release the slot after cleanup.\n2. Record both errors."
		oldGo      = "package check\n\nimport pool \"example.com/sample/pool\"\n\n" +
			"// Whole-file context outside the changed hunk.\n\n" +
			"const one = 1\nconst two = 2\nconst three = 3\n\n" +
			"func Run(p pool.Pool) { noop() }\n"
	)
	dir, base, head := packRepo(t, map[string]string{
		"go.mod":                "module example.com/sample\n",
		"check/run.go":          oldGo,
		"check/a_peer.go":       "package check\nconst peer = 1\n",
		"check/z_cleanup.go":    "package check\nfunc cleanup() {}\n// " + fakeToken + "\n",
		"check/other_test.go":   "package check_test\nfunc cleanup() {}\n",
		"pool/pool.go":          "package pool\ntype Pool struct{}\nfunc (Pool) Release() {}\n",
		"pool/unrelated.go":     "package pool\nconst unrelated = 1\n",
		"guide/check.md":        "Old description.\n",
		"guide/contract.md":     "Cleanup contract.\n",
		"cmd/clean.go":          "package main\n// Cleanup caller.\n",
		"guide/contract.md.bak": "Not linked.\n",
		".env":                  "SECRET=fixture-do-not-send\n",
		"guide/diagram.png":     "fixture\x00binary",
		"AGENTS.md":             "Repository instructions.\n",
	}, map[string]string{
		"check/run.go":   strings.Replace(oldGo, "noop()", "cleanup(); p.Release()", 1),
		"guide/check.md": "See [contract](contract.md#cleanup), `cmd/clean.go`, `.env`, and `diagram.png`.\n",
	})
	write(t, dir, "check/untracked.go", "package check\n")
	write(t, dir, "pool/pool.go", "package pool\n// Dirty checkout.\n")
	bare := filepath.Join(t.TempDir(), "fixture.git")
	git(t, dir, "clone", "--quiet", "--bare", dir, bare)
	wantChanged := []string{"check/run.go", "guide/check.md"}
	wantRefs := []string{"cmd/clean.go", "guide/contract.md", "check/z_cleanup.go", "pool/pool.go", "check/a_peer.go"}
	var previous string
	for _, repo := range []string{dir, bare} {
		pack, err := review.BuildPack(ctx, repo, base, head, goal, acceptance, nil, review.DefaultContextBytes)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(filePaths(pack.Files), wantChanged) || !slices.Equal(filePaths(pack.References), wantRefs) || len(pack.DiffOnly) != 0 {
			t.Fatalf("full %v, referenced %v, diff only %v", filePaths(pack.Files), filePaths(pack.References), pack.DiffOnly)
		}
		prompt := review.Prompt(pack)
		if pack.Goal != goal || pack.Acceptance != acceptance || len(prompt) > review.DefaultContextBytes {
			t.Fatalf("task or cap changed in the pack: %q %q, %d bytes", pack.Goal, pack.Acceptance, len(prompt))
		}
		last := -1
		for _, section := range []string{goal, acceptance, "=== the diff ", "=== file check/run.go ", "=== file guide/check.md ",
			"=== referenced file cmd/clean.go ", "=== referenced file guide/contract.md ", "=== referenced file check/z_cleanup.go ",
			"=== referenced file pool/pool.go ", "=== referenced file check/a_peer.go ", "Repository instructions."} {
			if index := strings.Index(prompt, section); index <= last {
				t.Fatalf("prompt section missing or out of order: %q", section)
			} else {
				last = index
			}
		}
		const outsideHunk = "Whole-file context outside the changed hunk."
		if strings.Contains(pack.Diff, outsideHunk) || !strings.Contains(prompt, outsideHunk) {
			t.Fatalf("the changed file's out-of-hunk text did not come from the full file")
		}
		for _, forbidden := range []string{fakeToken, "fixture-do-not-send", "Dirty checkout.", "untracked.go", "unrelated.go", "other_test.go", "contract.md.bak"} {
			if strings.Contains(prompt, forbidden) {
				t.Errorf("prompt includes %q", forbidden)
			}
		}
		if previous != "" && previous != prompt {
			t.Fatal("bare clone and worktree produced different prompts")
		}
		previous = prompt
	}
}

func TestReviewPackBudgetPreservesHunksAndTask(t *testing.T) {
	const (
		goal       = "Fix the small part of a large file."
		acceptance = "Keep the new line visible.\nThe small file is available in full."
		limit      = 1200
	)
	oldLarge := "old line\n" + strings.Repeat("unchanged large file content\n", 150)
	dir, base, head := packRepo(t, map[string]string{
		"large.txt": oldLarge,
		"small.txt": "small before\n",
		"extra.md":  strings.Repeat("unchanged dependency\n", 100),
	}, map[string]string{
		"large.txt": strings.Replace(oldLarge, "old line", "new line (see extra.md)", 1),
		"small.txt": "small after\n",
	})
	pack, err := review.BuildPack(ctx, dir, base, head, goal, acceptance, nil, limit)
	if err != nil {
		t.Fatal(err)
	}
	if pack.Goal != goal || pack.Acceptance != acceptance || len(review.Prompt(pack)) > limit ||
		!slices.Equal(pack.DiffOnly, []string{"large.txt"}) || !slices.Equal(filePaths(pack.Files), []string{"small.txt"}) ||
		!strings.Contains(pack.Diff, "+new line (see extra.md)") || len(pack.References) != 0 {
		t.Fatalf("small pack: full %v, diff only %v, refs %v\n%s", filePaths(pack.Files), pack.DiffOnly, filePaths(pack.References), review.Prompt(pack))
	}

	longGoal, longAcceptance := strings.Repeat("goal text ", 150), strings.Repeat("acceptance clause\n", 80)
	pack, err = review.BuildPack(ctx, dir, base, head, longGoal, longAcceptance, nil, limit)
	if err != nil {
		t.Fatal(err)
	}
	prompt := review.Prompt(pack)
	if pack.Goal != longGoal || pack.Acceptance != longAcceptance || !strings.Contains(prompt, longGoal) ||
		!strings.Contains(prompt, longAcceptance) || pack.Diff != "" || len(pack.Files)+len(pack.References) != 0 || strings.Contains(prompt, "left out") {
		t.Fatalf("oversized task should retain only its full goal and acceptance criteria, got %d bytes", len(prompt))
	}
}

func TestReviewPackIncludesLaterHunksThatFit(t *testing.T) {
	before := "first line\n" + strings.Repeat("spacer\n", 12) + "last line\n"
	after := strings.Repeat("large addition\n", 200) + before
	after = strings.Replace(after, "last line", "retained change", 1)
	dir, base, head := packRepo(t, map[string]string{"a.go": before}, map[string]string{"a.go": after})
	pack, err := review.BuildPack(ctx, dir, base, head, "g", "a", nil, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pack.Diff, "diff --git a/a.go b/a.go") || !strings.Contains(pack.Diff, "+retained change") ||
		strings.Contains(pack.Diff, "+large addition") || !slices.Equal(pack.DiffOnly, []string{"a.go"}) || len(review.Prompt(pack)) > 1000 {
		t.Fatalf("did not retain the hunk that fits: %q", pack.Diff)
	}
}

func TestReviewPackReferenceCaps(t *testing.T) {
	for _, tc := range []struct {
		name    string
		padding int
		count   int
	}{
		{name: "count limit", padding: 1, count: 8},
		{name: "byte limit", padding: 8100, count: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := map[string]string{"change.go": "package fixture\nconst change = 0\n"}
			var want []string
			for i := 12; i >= 1; i-- {
				name := fmt.Sprintf("peer%02d.go", i)
				before[name] = "package fixture\n// " + strings.Repeat("x", tc.padding) + "\n"
				if i <= tc.count {
					want = append(want, name)
				}
			}
			slices.Sort(want)
			dir, base, head := packRepo(t, before, map[string]string{"change.go": "package fixture\nconst change = 1\n"})
			for range 2 {
				pack, err := review.BuildPack(ctx, dir, base, head, "g", "a", nil, review.DefaultContextBytes)
				if err != nil {
					t.Fatal(err)
				}
				if got := filePaths(pack.References); !slices.Equal(got, want) {
					t.Fatalf("references %v, want %v", got, want)
				}
			}
		})
	}
}

func TestReviewPackReferencesAPathThatEndsASentence(t *testing.T) {
	dir, base, head := packRepo(t, map[string]string{
		"SECURITY.md":               "Cleanup is checked.\n",
		"internal/worktree/pool.go": "package worktree\nfunc Release() {}\n",
	}, map[string]string{
		"SECURITY.md": "Cleanup is done in internal/worktree/pool.go.\nSee docs/missing/.\n",
	})
	pack, err := review.BuildPack(ctx, dir, base, head, "g", "a", nil, review.DefaultContextBytes)
	if err != nil {
		t.Fatal(err)
	}
	if got := filePaths(pack.References); !slices.Equal(got, []string{"internal/worktree/pool.go"}) {
		t.Fatalf("references %v", got)
	}
}

func TestAReviewRecordsHowThePackHeldEachPath(t *testing.T) {
	oldLarge := "old line\n" + strings.Repeat("unchanged large file content\n", 150)
	dir, base, head := packRepo(t, map[string]string{
		"large.txt": oldLarge,
		"small.md":  "small before\n",
		"extra.txt": "dependency\n",
	}, map[string]string{
		"large.txt": strings.Replace(oldLarge, "old line", "new line", 1),
		"small.md":  "small after, see extra.txt.\n",
	})
	pack, err := review.BuildPack(ctx, dir, base, head, "g", "a", nil, 2000)
	if err != nil {
		t.Fatal(err)
	}
	r, st := reviewer(t, `{"findings": []}`)
	cfg := cfg
	cfg.DailyTokens = 10_000
	commit := strings.Repeat("b", 40)
	if _, err := r.Review(ctx, cfg, "f1#1", commit, pack, "openai"); err != nil {
		t.Fatal(err)
	}
	got, ok, err := review.Latest(ctx, st, "acme", "f1#1", commit)
	if err != nil || !ok || got.Pack == nil {
		t.Fatalf("the recorded review %+v %v %v", got, ok, err)
	}
	if !slices.Equal(got.Pack.Full, []string{"small.md"}) || !slices.Equal(got.Pack.DiffOnly, []string{"large.txt"}) ||
		!slices.Equal(got.Pack.Referenced, []string{"extra.txt"}) || got.Pack.Unlisted != 0 {
		t.Fatalf("the recorded pack %+v", *got.Pack)
	}

	var many review.Pack
	for i := range 103 {
		many.Files = append(many.Files, review.File{Path: fmt.Sprintf("f%03d.go", i)})
	}
	if _, err := r.Review(ctx, cfg, "f1#2", commit, many, "openai"); err != nil {
		t.Fatal(err)
	}
	got, ok, err = review.Latest(ctx, st, "acme", "f1#2", commit)
	if err != nil || !ok || got.Pack == nil || len(got.Pack.Full) != 100 || got.Pack.Full[99] != "f099.go" || got.Pack.Unlisted != 3 {
		t.Fatalf("the recorded pack is not bounded: %+v %v %v", got.Pack, ok, err)
	}
	if _, err := r.Review(ctx, cfg, "f1#3", commit, review.Pack{}, "openai"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ = review.Latest(ctx, st, "acme", "f1#3", commit); got.Pack != nil {
		t.Fatalf("an empty pack recorded paths: %+v", got.Pack)
	}
}
