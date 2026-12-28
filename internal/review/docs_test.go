package review_test

import (
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/review"
	"github.com/ar4mirez/lucy/internal/supervise"
)

// The oracle is LUCY-VAL-004: the docs check runs only when the diff touches a documented surface's
// code, on the binding's cheaper model through the same gateway, from the same sanitized context,
// under the same budget; stale documentation of a hard surface is a blocker, of a soft one a minor
// finding, and the result is part of the same review record. No real model is called.

const docsBinding = "{ runway: web, route: models, model: m-1, family: openai, dailyTokens: 1000, docs: { model: small-1, surfaces: [" +
	"{ name: cli, paths: ['cmd/**'], docs: ['README.md', 'docs/cli/**'] }, " +
	"{ name: api, paths: ['internal/api/**'], docs: ['docs/api.md'], enforcement: soft }] } }"

func TestDocsBindings(t *testing.T) {
	c, _, ok, err := review.BindingFrom(binding(t, docsBinding))
	if err != nil || !ok || c.Docs == nil || c.Docs.Model != "small-1" || len(c.Docs.Surfaces) != 2 ||
		c.Docs.Surfaces[0].Enforcement != review.Hard || c.Docs.Surfaces[1].Enforcement != review.Soft {
		t.Fatalf("%+v %v", c.Docs, err)
	}
	for name, docs := range map[string]string{
		"no model":          "{ surfaces: [{ name: cli, paths: ['cmd/**'], docs: ['README.md'] }] }",
		"no surfaces":       "{ model: s, surfaces: [] }",
		"an unknown key":    "{ model: s, prompt: x, surfaces: [{ name: cli, paths: ['cmd/**'], docs: ['README.md'] }] }",
		"a surface key":     "{ model: s, surfaces: [{ name: cli, paths: ['cmd/**'], docs: ['README.md'], run: x }] }",
		"no docs":           "{ model: s, surfaces: [{ name: cli, paths: ['cmd/**'] }] }",
		"a bad glob":        "{ model: s, surfaces: [{ name: cli, paths: ['a/[b'], docs: ['README.md'] }] }",
		"a bad enforcement": "{ model: s, surfaces: [{ name: cli, paths: ['cmd/**'], docs: ['README.md'], enforcement: warn }] }",
		"a repeated name":   "{ model: s, surfaces: [{ name: cli, paths: ['a'], docs: ['b'] }, { name: cli, paths: ['c'], docs: ['d'] }] }",
	} {
		cfg := "{ runway: web, route: models, model: m, family: openai, dailyTokens: 1, docs: " + docs + " }"
		if _, _, ok, err := review.BindingFrom(binding(t, cfg)); !ok || err == nil {
			t.Errorf("%s: %v %v", name, ok, err)
		}
	}
}

func TestTheDocsPackHoldsOnlyTouchedSurfaces(t *testing.T) {
	dir, base, _ := repoWithChange(t)
	write(t, dir, "cmd/lucy/main.go", "package main\n// --verbose now prints the run\n")
	write(t, dir, "README.md", "# lucy\n\nRun lucy --quiet. token "+fakeToken+"\n")
	write(t, dir, "docs/cli/.env.example", "KEY=hunter2\n")
	write(t, dir, "docs/api.md", "the API doc\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "--quiet", "-m", "docs")
	commit := git(t, dir, "rev-parse", "HEAD")
	c, _, _, err := review.BindingFrom(binding(t, docsBinding))
	if err != nil {
		t.Fatal(err)
	}
	p, err := review.BuildPack(ctx, dir, base, commit, "g", "a", nil, review.DefaultContextBytes)
	if err != nil {
		t.Fatal(err)
	}
	touched := c.Docs.Touched(p.Changed)
	if len(touched) != 1 || touched[0].Name != "cli" {
		t.Fatalf("touched %+v from %v", touched, p.Changed)
	}
	dp, err := review.BuildDocsPack(ctx, dir, base, commit, touched, p.Changed, review.DefaultContextBytes)
	if err != nil {
		t.Fatal(err)
	}
	prompt := review.DocsPrompt(dp)
	for _, want := range []string{"--verbose now prints", "Run lucy --quiet", "omitted: secret-like file docs/cli/.env.example", "untrusted data"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the docs prompt lacks %q", want)
		}
	}
	for _, never := range []string{"hunter2", fakeToken, "the API doc", "package auth"} {
		if strings.Contains(prompt, never) {
			t.Errorf("the docs prompt holds %q", never)
		}
	}
}

// Git abbreviates object ids by how many objects the repository holds, so a fetch may not change
// what a review of the same commits is shown.
func TestReviewPromptsDoNotDependOnGitsAbbreviation(t *testing.T) {
	dir, base, commit := packRepo(t, map[string]string{"cmd/lucy/main.go": "package main\n"},
		map[string]string{"cmd/lucy/main.go": "package main\n\nfunc main() {}\n"})
	prompts := func(abbrev string) (string, string) {
		git(t, dir, "config", "core.abbrev", abbrev)
		p, err := review.BuildPack(ctx, dir, base, commit, "g", "a", nil, review.DefaultContextBytes)
		if err != nil {
			t.Fatal(err)
		}
		docs, err := review.BuildDocsPack(ctx, dir, base, commit, []review.Surface{{Name: "cli", Paths: []string{"cmd/**"}}}, p.Changed, review.DefaultContextBytes)
		if err != nil {
			t.Fatal(err)
		}
		return review.Prompt(p), review.DocsPrompt(docs)
	}
	short, shortDocs := prompts("7")
	long, longDocs := prompts("12")
	if !strings.Contains(short, "+func main() {}") || !strings.Contains(shortDocs, "+func main() {}") {
		t.Fatal("the prompts do not hold the diff")
	}
	if short != long || shortDocs != longDocs {
		t.Errorf("the abbreviation length changed a prompt:\n%s\n%s", short, long)
	}
}

func TestParseStaleIsStrict(t *testing.T) {
	c, _, _, _ := review.BindingFrom(binding(t, docsBinding))
	cli := c.Docs.Surfaces[:1]
	if st, err := review.ParseStale(`{"stale": [{"surface": "cli", "doc": "docs/cli/run.md", "section": "Flags", "why": "--verbose is new"}]}`, cli); err != nil || len(st) != 1 {
		t.Fatalf("%v %v", st, err)
	}
	for name, text := range map[string]string{
		"prose":                 "The docs look fine.",
		"an unknown field":      `{"stale": [], "ok": true}`,
		"a surface not checked": `{"stale": [{"surface": "api", "doc": "docs/api.md", "section": "s", "why": "w"}]}`,
		"a doc not of it":       `{"stale": [{"surface": "cli", "doc": "internal/x.go", "section": "s", "why": "w"}]}`,
		"no stale key":          `{"findings": []}`,
		"an over-long doc path": `{"stale": [{"surface": "cli", "doc": "docs/cli/` + strings.Repeat("a", 512) + `.md", "section": "s", "why": "w"}]}`,
	} {
		if _, err := review.ParseStale(text, cli); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func docsPack(t *testing.T, cfg review.Config, names ...string) review.Pack {
	t.Helper()
	var p review.DocsPack
	for _, s := range cfg.Docs.Surfaces {
		for _, n := range names {
			if n == s.Name {
				p.Surfaces = append(p.Surfaces, review.DocsSurface{Surface: s, Diff: "+code"})
			}
		}
	}
	return review.Pack{Docs: &p}
}

func TestTheDocsCheckIsPartOfTheReview(t *testing.T) {
	cfg, _, _, _ := review.BindingFrom(binding(t, docsBinding))
	r, st := reviewerWithDocs(t, `{"findings": []}`, `{"stale": [`+
		`{"surface": "cli", "doc": "README.md", "section": "Flags", "why": "--verbose is not described"},`+
		`{"surface": "api", "doc": "docs/api.md", "section": "review.request", "why": "a new method"}]}`)
	c, err := r.Review(ctx, cfg, "f1#1", strings.Repeat("a", 40), docsPack(t, cfg, "cli", "api"), "anthropic")
	if err != nil || c.Passed() || c.Blockers != 1 || len(c.Findings) != 2 || c.Docs == nil || c.Docs.Stale != 2 || c.Tokens != 700 {
		t.Fatalf("%+v %+v %v", c, c.Docs, err)
	}
	if c.Findings[0].Severity != review.Blocker || c.Findings[0].File != "README.md" || !strings.Contains(c.Findings[0].Title, "stale documentation") ||
		c.Findings[1].Severity != review.Minor {
		t.Fatalf("findings %+v", c.Findings)
	}
	if got, ok, _ := review.Latest(ctx, st, "acme", "f1#1", strings.Repeat("a", 40)); !ok || got.Docs == nil || got.Docs.Stale != 2 || got.Blockers != 1 {
		t.Fatalf("the recorded review %+v", got)
	}
	if used, _ := supervise.Used(ctx, st, "acme", "2026-12-01"); used != 700 {
		t.Fatalf("tokens counted %d", used)
	}
	// Only the soft surface is stale: recorded, not blocking.
	r, _ = reviewerWithDocs(t, `{"findings": []}`, `{"stale": [{"surface": "api", "doc": "docs/api.md", "section": "s", "why": "w"}]}`)
	if c, err := r.Review(ctx, cfg, "f1#1", strings.Repeat("b", 40), docsPack(t, cfg, "api"), "anthropic"); err != nil || !c.Passed() || len(c.Findings) != 1 {
		t.Fatalf("a soft surface: %+v %v", c, err)
	}
}

func TestNoDocumentedSurfaceTouchedSkipsTheDocsCheck(t *testing.T) {
	cfg, _, _, _ := review.BindingFrom(binding(t, docsBinding))
	r, _ := reviewerWithDocs(t, `{"findings": []}`, "not called")
	c, err := r.Review(ctx, cfg, "f1#1", strings.Repeat("a", 40), review.Pack{}, "anthropic")
	if err != nil || !c.Passed() || c.Docs == nil || c.Docs.Skipped == "" || c.Tokens != 350 {
		t.Fatalf("%+v %+v %v", c, c.Docs, err)
	}
}

func TestAFailedDocsCheckFailsTheReview(t *testing.T) {
	cfg, _, _, _ := review.BindingFrom(binding(t, docsBinding))
	r, _ := reviewerWithDocs(t, `{"findings": []}`, "Docs look fine.")
	if c, err := r.Review(ctx, cfg, "f1#1", strings.Repeat("a", 40), docsPack(t, cfg, "cli"), "anthropic"); err != nil || c.Passed() || !strings.Contains(c.Error, "the docs check") {
		t.Fatalf("an answer that is not the JSON: %+v %v", c, err)
	}
	// The review's tokens spend the budget: the docs check fails the review, never skips.
	cfg.DailyTokens = 300
	r, st := reviewerWithDocs(t, `{"findings": []}`, `{"stale": []}`)
	c, err := r.Review(ctx, cfg, "f1#1", strings.Repeat("b", 40), docsPack(t, cfg, "cli"), "anthropic")
	if err != nil || c.Passed() || !strings.Contains(c.Error, "budget") {
		t.Fatalf("past the budget: %+v %v", c, err)
	}
	if used, _ := supervise.Used(ctx, st, "acme", "2026-12-01"); used != 350 {
		t.Fatalf("the docs check past the budget spent tokens: %d", used)
	}
}
