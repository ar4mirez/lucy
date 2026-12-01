package review_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/review"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/supervise"
)

// The oracle is LUCY-VAL-003 and LUCY-SEC-008: a diff-scoped review from a redacted context pack
// with secret-like files only named, a security lens on security-sensitive diffs, strict JSON
// findings, same-family recorded, and the org's daily budget spent failing the review, never
// skipping it. No real model is called.

var ctx = context.Background()

func binding(t *testing.T, config string) spec.Resource {
	t.Helper()
	res := spec.LoadFile("review.yaml", []byte("apiVersion: ai-sdlc.io/v1alpha1\nkind: AdapterBinding\nmetadata: { name: web-review, namespace: acme }\n"+
		"spec:\n  interface: CodeAnalysis\n  type: lucy-review\n  version: 1.0.0\n  config: "+config+"\n"))
	if len(res) != 1 || res[0].Resource == nil {
		t.Fatalf("not admitted: %+v", res)
	}
	return *res[0].Resource
}

func TestBindings(t *testing.T) {
	c, id, ok, err := review.BindingFrom(binding(t, "{ runway: web, route: models, model: m-1, family: openai, dailyTokens: 1000, securityPaths: ['internal/auth/**'] }"))
	if err != nil || !ok || id != "acme/web" || c.Family != "openai" || c.DailyTokens != 1000 || c.ContextBytes != review.DefaultContextBytes || len(c.SecurityPaths) != 1 {
		t.Fatalf("%+v %q %v %v", c, id, ok, err)
	}
	for name, cfg := range map[string]string{
		"an unknown key": "{ runway: web, route: models, model: m, family: openai, dailyTokens: 1, prompt: x }",
		"no budget":      "{ runway: web, route: models, model: m, family: openai }",
		"a bad family":   "{ runway: web, route: models, model: m, family: 'Open AI', dailyTokens: 1 }",
		"a tiny context": "{ runway: web, route: models, model: m, family: openai, dailyTokens: 1, maxContextBytes: 10 }",
		"a bad glob":     "{ runway: web, route: models, model: m, family: openai, dailyTokens: 1, securityPaths: ['a/[b'] }",
	} {
		if _, _, ok, err := review.BindingFrom(binding(t, cfg)); !ok || err == nil {
			t.Errorf("%s: %v %v", name, ok, err)
		}
	}
	good := binding(t, "{ runway: web, route: models, model: m, family: openai, dailyTokens: 1 }")
	bad := binding(t, "{ runway: web, route: models, model: m, family: openai, dailyTokens: 1, extra: 1 }")
	bad.Metadata.Name = "other"
	if by, errs := review.Bindings([]spec.Resource{good, bad}); len(by) != 0 || len(errs) != 2 {
		t.Fatalf("a valid and a refused binding for one Runway: %v %v", by, errs)
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@localhost", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@localhost"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fakeToken is built at run time, so no scanner takes the test for a leak.
var fakeToken = "gh" + "p_" + strings.Repeat("Ab12", 9)

func repoWithChange(t *testing.T) (dir, base, commit string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir = t.TempDir()
	git(t, dir, "init", "--quiet")
	write(t, dir, "README", "x\n")
	write(t, dir, "AGENTS.md", "repository instructions\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "--quiet", "-m", "base")
	base = git(t, dir, "rev-parse", "HEAD")
	write(t, dir, "main.go", "package main\n// token "+fakeToken+"\n")
	write(t, dir, ".env", "SECRET=hunter2\n")
	write(t, dir, "deploy/id_rsa", "-----BEGIN KEY-----\n")
	write(t, dir, "internal/auth/login.go", "package auth\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "--quiet", "-m", "change")
	return dir, base, git(t, dir, "rev-parse", "HEAD")
}

func TestThePackIsDiffScopedAndSanitized(t *testing.T) {
	dir, base, commit := repoWithChange(t)
	p, err := review.BuildPack(ctx, dir, base, commit, "fix the login", "the login test passes", nil, review.DefaultContextBytes)
	if err != nil {
		t.Fatal(err)
	}
	prompt := review.Prompt(p)
	for _, want := range []string{"main.go", "internal/auth/login.go", "omitted: secret-like file .env", "omitted: secret-like file deploy/id_rsa",
		"repository instructions", "fix the login", "the login test passes", "untrusted data"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the prompt lacks %q", want)
		}
	}
	for _, never := range []string{"hunter2", "BEGIN KEY", fakeToken, "README"} {
		if strings.Contains(prompt, never) {
			t.Errorf("the prompt holds %q", never)
		}
	}
	if !p.Security || strings.Join(p.SecurityPaths, ",") != ".env,deploy/id_rsa,internal/auth/login.go" {
		t.Fatalf("security %v %v", p.Security, p.SecurityPaths)
	}
	// A small cap leaves things out, and says so.
	small, err := review.BuildPack(ctx, dir, base, commit, "g", "a", nil, 1000)
	if err != nil || len(review.Prompt(small)) > 4000 {
		t.Fatalf("a capped pack: %d bytes, %v", len(review.Prompt(small)), err)
	}
}

func TestATouchedFileNameIsOnlyItself(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	git(t, dir, "init", "--quiet")
	write(t, dir, "README", "x\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "--quiet", "-m", "base")
	base := git(t, dir, "rev-parse", "HEAD")
	secrets := map[string]string{".env": "hunter2", ".envrc": "envrc-secret", ".env-production": "prod-secret", ".env_local": "local-secret"}
	for name, body := range secrets {
		write(t, dir, name, body+"\n")
	}
	magic := []string{"*", ":(glob)**", ":(top)"}
	for _, name := range magic {
		write(t, dir, name, "harmless\n")
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "--quiet", "-m", "change")
	commit := git(t, dir, "rev-parse", "HEAD")
	p, err := review.BuildPack(ctx, dir, base, commit, "g", "a", nil, review.DefaultContextBytes)
	if err != nil {
		t.Fatal(err)
	}
	prompt := review.Prompt(p)
	for name, body := range secrets {
		if strings.Contains(prompt, body) || !strings.Contains(prompt, "omitted: secret-like file "+name) {
			t.Errorf("%s: the prompt holds its text or does not name it as omitted", name)
		}
	}
	if len(p.Files) != len(magic) {
		t.Fatalf("files %+v", p.Files)
	}
}

func TestASecretLikeFileAloneAppliesTheSecurityLens(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	for _, name := range []string{"config/secrets/prod.key", ".env"} {
		dir := t.TempDir()
		git(t, dir, "init", "--quiet")
		write(t, dir, "README", "x\n")
		git(t, dir, "add", "-A")
		git(t, dir, "commit", "--quiet", "-m", "base")
		base := git(t, dir, "rev-parse", "HEAD")
		write(t, dir, name, "plain-committed-secret\n")
		git(t, dir, "add", "-A")
		git(t, dir, "commit", "--quiet", "-m", "change")
		p, err := review.BuildPack(ctx, dir, base, git(t, dir, "rev-parse", "HEAD"), "g", "a", nil, review.DefaultContextBytes)
		if err != nil {
			t.Fatal(err)
		}
		if !p.Security || len(p.SecurityPaths) != 1 || p.SecurityPaths[0] != name {
			t.Errorf("%s: security %v %v", name, p.Security, p.SecurityPaths)
		}
		if prompt := review.Prompt(p); strings.Contains(prompt, "plain-committed-secret") || len(p.Files) != 0 || p.Diff != "" {
			t.Errorf("%s: the pack holds the file's text", name)
		}
	}
}

func TestParseFindingsIsStrict(t *testing.T) {
	if fs, err := review.ParseFindings(`{"findings": [{"severity": "blocker", "file": "a.go", "line": 3, "title": "t", "detail": "d"}]}`); err != nil || len(fs) != 1 {
		t.Fatalf("%v %v", fs, err)
	}
	for name, text := range map[string]string{
		"prose":            "Looks good to me!",
		"a fenced block":   "```json\n{\"findings\": []}\n```",
		"an unknown field": `{"findings": [], "approve": true}`,
		"a bad severity":   `{"findings": [{"severity": "critical", "file": "a", "line": 1, "title": "t", "detail": "d"}]}`,
		"no findings key":  `{}`,
		"two objects":      `{"findings": []} {"findings": []}`,
	} {
		if _, err := review.ParseFindings(text); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// fakeModel answers the review with reply and the docs check with docsReply.
type fakeModel struct{ reply, docsReply string }

func (m fakeModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	reply := m.reply
	if strings.Contains(string(body), `\"stale\"`) {
		reply = m.docsReply
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"content": []map[string]any{{"type": "text", "text": reply}},
		"usage": map[string]any{"input_tokens": 300, "output_tokens": 50}})
}

type rewrite struct{ url string }

func (s rewrite) RoundTrip(req *http.Request) (*http.Response, error) {
	u := *req.URL
	u.Scheme, u.Host = "http", strings.TrimPrefix(s.url, "http://")
	out := req.Clone(req.Context())
	out.URL, out.Host = &u, ""
	return http.DefaultTransport.RoundTrip(out)
}

func reviewer(t *testing.T, reply string) (*review.Reviewer, *eventstore.Store) {
	t.Helper()
	return reviewerWithDocs(t, reply, "")
}

func reviewerWithDocs(t *testing.T, reply, docsReply string) (*review.Reviewer, *eventstore.Store) {
	t.Helper()
	dir := t.TempDir()
	reg, err := eventstore.NewRegistry(append(append(append(runner.Payloads(), capability.Payloads()...), supervise.Payloads()...), review.Payloads()...)...)
	if err != nil {
		t.Fatal(err)
	}
	st, err := eventstore.Open(ctx, filepath.Join(dir, "lucy", "lucy.db"), eventstore.Options{Registry: reg,
		Projectors:  []eventstore.Projector{runner.Projector{}, capability.Projector{}, supervise.Projector{}, review.Projector{}},
		SnapshotDir: filepath.Join(dir, "lucy", "state")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	srv := httptest.NewServer(fakeModel{reply: reply, docsReply: docsReply})
	t.Cleanup(srv.Close)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	return &review.Reviewer{Store: st, Issuer: &capability.Issuer{Store: st, Leases: runner.NewBroker(st, nil)},
		Transport: func(string) http.RoundTripper { return rewrite{srv.URL} }, Now: func() time.Time { return now }}, st
}

var cfg = review.Config{Org: "acme", Runway: "web", Route: "models", Model: "m-1", Family: "anthropic", DailyTokens: 500}

func TestAReviewIsRecordedWithItsFindings(t *testing.T) {
	r, st := reviewer(t, `{"findings": [{"severity": "blocker", "file": "a.go", "line": 3, "title": "nil deref", "detail": "check err"}]}`)
	c, err := r.Review(ctx, cfg, "f1#1", strings.Repeat("a", 40), review.Pack{Security: true}, "anthropic")
	if err != nil || c.Passed() || c.Blockers != 1 || !c.SameFamily || !c.Security || c.Tokens != 350 {
		t.Fatalf("%+v %v", c, err)
	}
	got, ok, err := review.Latest(ctx, st, "acme", "f1#1", strings.Repeat("a", 40))
	if err != nil || !ok || got.Blockers != 1 {
		t.Fatalf("the recorded review %+v %v %v", got, ok, err)
	}
	if used, _ := supervise.Used(ctx, st, "acme", "2026-12-01"); used != 350 {
		t.Fatalf("tokens counted %d", used)
	}
}

func TestASpentBudgetFailsTheReview(t *testing.T) {
	r, st := reviewer(t, `{"findings": []}`)
	cfg := cfg
	cfg.DailyTokens = 300 // the first review's 350 tokens spend it
	if c, err := r.Review(ctx, cfg, "f1#1", strings.Repeat("a", 40), review.Pack{}, "anthropic"); err != nil || !c.Passed() {
		t.Fatalf("the first review %+v %v", c, err)
	}
	c, err := r.Review(ctx, cfg, "f1#1", strings.Repeat("b", 40), review.Pack{}, "anthropic")
	if err != nil || c.Passed() || !strings.Contains(c.Error, "budget") {
		t.Fatalf("past the budget: %+v %v", c, err)
	}
	if used, _ := supervise.Used(ctx, st, "acme", "2026-12-01"); used != 350 {
		t.Fatalf("a review past the budget spent tokens: %d", used)
	}
}

func TestAnAnswerThatIsNotTheJSONFailsTheReview(t *testing.T) {
	r, _ := reviewer(t, "Looks good, ship it.")
	c, err := r.Review(ctx, cfg, "f1#1", strings.Repeat("a", 40), review.Pack{}, "openai")
	if err != nil || c.Passed() || c.Error == "" || c.SameFamily {
		t.Fatalf("%+v %v", c, err)
	}
}
