package review_test

import (
	"fmt"
	"os"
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
	if !slices.Contains(pack.Omitted, "omitted: part or all of the diff of a.go (the context cap was reached)") {
		t.Errorf("the trimmed diff is not named: %q", pack.Omitted)
	}
	docs, err := review.BuildDocsPack(ctx, dir, base, head, []review.Surface{{Name: "a", Paths: []string{"a.go"}}}, pack.Changed, 1000)
	if err != nil || !slices.Equal(docs.Omitted, []string{"omitted: the diff of a.go (the context cap was reached)"}) {
		t.Errorf("the docs check's omitted diff: %q, %v", docs.Omitted, err)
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

func TestReviewPackLinksTaskPassagesBeforeFullFiles(t *testing.T) {
	const goal = "Read [the contract](docs/contract.md#checkout-safety)."
	const acceptance = "Use `./check/run.go:30`, then see check/plain.go. " +
		"Ignore unknown.go:2, docs/contract.md#missing, check/run.go:99, .env:1, link.txt, binary.txt, " +
		"https://example.com/check/unrelated.go and /check/unrelated.go."
	code := "package check\n\n" + strings.Repeat("// surrounding context\n", 26) +
		"// anchor before\n// the cited behavior " + fakeToken + "\n// anchor after\n" +
		strings.Repeat("// after the window\n", 15) + "const value = 1\n"
	dir, base, head := packRepo(t, map[string]string{
		"check/run.go":       code,
		"check/plain.go":     "package check\n// Bare path context.\n",
		"check/unrelated.go": "package check\n",
		"docs/contract.md": "# Overview\nOutside the section.\n\n" +
			"```md\n## Checkout safety\nWrong heading.\n```\n\n" +
			"## Checkout safety\nOnly remove the issued checkout.\n### Cleanup\nRetry after teardown.\n" +
			"## Delivery\nAfter the section.\n",
		".env":       "fixture-secret-text\n",
		"binary.txt": "fixture\x00binary",
	}, map[string]string{"check/run.go": strings.Replace(code, "value = 1", "value = 2", 1)})
	if err := os.Symlink("docs/contract.md", filepath.Join(dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "link.txt")
	git(t, dir, "commit", "--quiet", "-m", "add link fixture")
	head = git(t, dir, "rev-parse", "HEAD")
	write(t, dir, "docs/contract.md", "Uncommitted document.\n")

	var previous string
	for range 2 {
		pack, err := review.BuildPack(ctx, dir, base, head, goal, acceptance, nil, review.DefaultContextBytes)
		if err != nil {
			t.Fatal(err)
		}
		const docSection = "## Checkout safety\nOnly remove the issued checkout.\n### Cleanup\nRetry after teardown."
		if len(pack.Linked) != 3 || pack.Linked[0].Path != "check/run.go" ||
			pack.Linked[0].FirstLine != 18 || pack.Linked[0].LastLine != 42 ||
			!strings.Contains(pack.Linked[0].Text, "// anchor before\n// the cited behavior <redacted>\n// anchor after") ||
			pack.Linked[1].Path != "docs/contract.md" || pack.Linked[1].Text != docSection ||
			pack.Linked[2].Path != "check/plain.go" {
			t.Fatalf("linked passages %+v", pack.Linked)
		}
		prompt := review.Prompt(pack)
		last := -1
		for _, section := range []string{goal, acceptance, "=== the diff ", "=== linked passage check/run.go:18-42 ",
			"=== linked passage docs/contract.md:9-12 ", "=== linked passage check/plain.go:1-2 ",
			"=== file check/run.go ", "=== referenced file check/unrelated.go "} {
			index := strings.Index(prompt, section)
			if index <= last {
				t.Fatalf("prompt section missing or out of order: %q", section)
			}
			last = index
		}
		for _, forbidden := range []string{fakeToken, "fixture-secret-text", "Uncommitted document."} {
			if strings.Contains(prompt, forbidden) {
				t.Errorf("prompt includes %q", forbidden)
			}
		}
		if previous != "" && prompt != previous {
			t.Fatal("rebuilding the same pack changed the prompt")
		}
		previous = prompt
	}
}

func TestReviewPackBudgetKeepsDiffThenLinks(t *testing.T) {
	const acceptance = "Follow check/dependency.go#L2."
	code := "package check\n" + strings.Repeat("// unchanged context\n", 200) + "const value = 1\n"
	dir, base, head := packRepo(t, map[string]string{
		"check/run.go":        code,
		"check/dependency.go": "package check\n// required context\n",
		"check/peer.go":       "package check\n// incidental context\n",
	}, map[string]string{"check/run.go": strings.Replace(code, "value = 1", "value = 2", 1)})
	full, err := review.BuildPack(ctx, dir, base, head, "", acceptance, nil, review.DefaultContextBytes)
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Linked) != 1 || len(full.Files) != 1 || !slices.Contains(filePaths(full.References), "check/peer.go") {
		t.Fatalf("full pack doesn't contain the fixture: %+v", full)
	}
	required := review.Pack{Acceptance: full.Acceptance, Diff: full.Diff, Linked: full.Linked}
	limit := len(review.Prompt(required))
	tight, err := review.BuildPack(ctx, dir, base, head, "", acceptance, nil, limit)
	if err != nil {
		t.Fatal(err)
	}
	if review.Prompt(tight) != review.Prompt(required) || tight.Diff != full.Diff ||
		len(tight.Linked) != 1 || len(tight.Files) != 0 || len(tight.References) != 0 {
		t.Fatalf("tight pack didn't keep the full diff and just the linked context:\n%s", review.Prompt(tight))
	}
	required.Linked = nil
	limit = len(review.Prompt(required))
	diffOnly, err := review.BuildPack(ctx, dir, base, head, "", acceptance, nil, limit)
	if err != nil {
		t.Fatal(err)
	}
	if review.Prompt(diffOnly) != review.Prompt(required) || diffOnly.Diff != full.Diff || len(diffOnly.Linked) != 0 {
		t.Fatalf("diff lost space to a link:\n%s", review.Prompt(diffOnly))
	}
}

func TestReviewPackLinkedCaps(t *testing.T) {
	for _, tc := range []struct {
		name    string
		padding int
		count   int
	}{
		{name: "count limit", padding: 1, count: 8},
		{name: "rendered byte limit", padding: 8_000, count: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := map[string]string{"change.go": "package fixture\nconst change = 0\n"}
			var goal strings.Builder
			for i := range 10 {
				name := fmt.Sprintf("dependency%02d.txt", i)
				before[name] = "first line\n" + strings.Repeat("á", tc.padding) + " cited line\n"
				fmt.Fprintf(&goal, "`%s:2` ", name)
			}
			dir, base, head := packRepo(t, before, map[string]string{"change.go": "package fixture\nconst change = 1\n"})
			pack, err := review.BuildPack(ctx, dir, base, head, goal.String(), "", nil, review.DefaultContextBytes)
			if err != nil {
				t.Fatal(err)
			}
			if len(pack.Linked) != tc.count {
				t.Fatalf("got %d passages, want %d", len(pack.Linked), tc.count)
			}
			linkedBytes := len(review.Prompt(review.Pack{Linked: pack.Linked})) - len(review.Prompt(review.Pack{}))
			if linkedBytes > 12_000 || len(review.Prompt(pack)) > review.DefaultContextBytes {
				t.Fatalf("linked passages render %d bytes, the pack %d bytes", linkedBytes, len(review.Prompt(pack)))
			}
			for i, passage := range pack.Linked {
				if passage.Path != fmt.Sprintf("dependency%02d.txt", i) || len(passage.Text) > 2_400 {
					t.Fatalf("invalid passage %s (%d bytes)", passage.Path, len(passage.Text))
				}
			}
		})
	}
}

func TestAReviewRecordsHowThePackHeldEachPath(t *testing.T) {
	oldLarge := "old line\n" + strings.Repeat("unchanged large file content\n", 150)
	dir, base, head := packRepo(t, map[string]string{
		"large.txt": oldLarge,
		"small.md":  "small before\n",
		"extra.txt": "dependency\n",
		"link.txt":  "linked context\n",
	}, map[string]string{
		"large.txt": strings.Replace(oldLarge, "old line", "new line", 1),
		"small.md":  "small after, see extra.txt.\n",
	})
	pack, err := review.BuildPack(ctx, dir, base, head, "g", "See `link.txt` and `link.txt:1`.", nil, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if len(pack.Linked) != 1 {
		t.Fatalf("linked passages %+v, want a single copy of link.txt", pack.Linked)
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
		!slices.Equal(got.Pack.Referenced, []string{"extra.txt"}) || !slices.Equal(got.Pack.Linked, []string{"link.txt"}) || got.Pack.Unlisted != 0 {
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

func TestReviewPackLinksCitedRangesAndSkipsBareChangedPaths(t *testing.T) {
	const acceptance = "Edit check/run.go near `check/run.go:35`. Keep `check/dep.go:20-24`, `check/dep.go:2:5` " +
		"and [the helper](check/other.go#L10-L12) within check/other.go#L2-L19. Ignore check/bad.go:12-, check/bad.go:9-3, " +
		"check/bad.go:0:1, check/bad.go:4:x and check/bad.go#L4-5."
	numbered := func(prefix string, count int) string {
		var text strings.Builder
		for i := 1; i <= count; i++ {
			fmt.Fprintf(&text, "// %s line %d\n", prefix, i)
		}
		return text.String()
	}
	code := numbered("run", 40)
	dir, base, head := packRepo(t, map[string]string{
		"check/run.go":   code,
		"check/dep.go":   numbered("dep", 40),
		"check/other.go": numbered("other", 20),
		"check/bad.go":   numbered("bad", 20),
	}, map[string]string{"check/run.go": strings.Replace(code, "run line 40", "run line forty", 1)})
	pack, err := review.BuildPack(ctx, dir, base, head, "", acceptance, nil, review.DefaultContextBytes)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, passage := range pack.Linked {
		got = append(got, fmt.Sprintf("%s:%d-%d", passage.Path, passage.FirstLine, passage.LastLine))
	}
	want := []string{"check/run.go:23-40", "check/dep.go:20-24", "check/dep.go:2-14", "check/other.go:10-12", "check/other.go:2-14"}
	if !slices.Equal(got, want) {
		t.Fatalf("linked passages %v, want %v", got, want)
	}
	prompt := review.Prompt(pack)
	for _, section := range want {
		if !strings.Contains(prompt, "=== linked passage "+section+" ") {
			t.Errorf("prompt lacks linked passage %s", section)
		}
	}
	for _, line := range []string{"// dep line 20\n", "// dep line 2\n", "// other line 10\n", "// run line 35\n"} {
		if !strings.Contains(prompt, line) {
			t.Errorf("prompt lacks cited line %q", line)
		}
	}
	if strings.Contains(prompt, "linked passage check/run.go:1-") || strings.Contains(prompt, "bad line") {
		t.Fatalf("prompt links a bare changed path or a malformed locator:\n%s", prompt)
	}
	if !slices.Contains(filePaths(pack.Files), "check/run.go") {
		t.Fatalf("full changed files %v", filePaths(pack.Files))
	}
}

func TestReviewPackConnectsARequirementRowToTheChangedGateHunk(t *testing.T) {
	const acceptance = "Satisfy the row at docs/prd/quality.md:4 in internal/bench/gate.go:6-8. " +
		"Ignore ../internal/bench/gate.go:6, internal/bench/../bench/gate.go:6, ./../docs/prd/quality.md:4 and /docs/prd/quality.md:4."
	quality := "# Quality\n\n| ID | Requirement |\n| Q-07 | The takeover gate refuses a dirty checkout. |\n| Q-08 | Other row. |\n"
	gate := "package bench\n\nfunc gate(dirty bool) error {\n\treturn nil\n}\n\n// tail\n"
	changed := "package bench\n\nfunc gate(dirty bool) error {\n\tif dirty {\n\t\treturn errDirty\n\t}\n\treturn nil\n}\n\n// tail\n"
	dir, base, head := packRepo(t, map[string]string{
		"docs/prd/quality.md":    quality,
		"internal/bench/gate.go": gate,
	}, map[string]string{"internal/bench/gate.go": changed})
	pack, err := review.BuildPack(ctx, dir, base, head, "", acceptance, nil, review.DefaultContextBytes)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, passage := range pack.Linked {
		got = append(got, fmt.Sprintf("%s:%d-%d", passage.Path, passage.FirstLine, passage.LastLine))
	}
	if want := []string{"docs/prd/quality.md:1-5", "internal/bench/gate.go:6-8"}; !slices.Equal(got, want) {
		t.Fatalf("linked passages %v, want %v", got, want)
	}
	prompt := review.Prompt(pack)
	last := -1
	for _, section := range []string{"=== the diff ", "+\tif dirty {\n+\t\treturn errDirty\n+\t}\n",
		"=== linked passage docs/prd/quality.md:1-5 ", "| Q-07 | The takeover gate refuses a dirty checkout. |",
		"=== linked passage internal/bench/gate.go:6-8 ", "\t}\n\treturn nil\n}", "=== file internal/bench/gate.go "} {
		index := strings.Index(prompt, section)
		if index <= last {
			t.Fatalf("prompt section missing or out of order: %q\n%s", section, prompt)
		}
		last = index
	}
}
