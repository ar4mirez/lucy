package review_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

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
	// The org's review cap is set explicitly per binding; a 1M/day cap is admitted unchanged.
	if c, _, ok, err := review.BindingFrom(binding(t, "{ runway: web, route: models, model: m, family: openai, dailyTokens: 1000000 }")); err != nil || !ok || c.DailyTokens != 1_000_000 {
		t.Fatalf("a 1M/day cap: %+v %v %v", c, ok, err)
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
	write(t, dir, "nested", "a file at the base commit\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "--quiet", "-m", "base")
	base := git(t, dir, "rev-parse", "HEAD")
	if err := os.Remove(filepath.Join(dir, "nested")); err != nil {
		t.Fatal(err)
	}
	secrets := map[string]string{".env": "hunter2", ".envrc": "envrc-secret", ".env-production": "prod-secret",
		".env_local": "local-secret", "nested/.env": "nested-secret"}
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

const b02Placeholder = `{"findings":[{"severity":"minor","file":"x","line":0,"title":"x","detail":"placeholder"}]}`

func TestParseFindingsIsStrict(t *testing.T) {
	const finding = `{"severity":"blocker","file":"a.go","line":3,"title":"Race","detail":"Lock it."}`
	if fs, err := review.ParseFindings(`{"findings":[]}`); err != nil || len(fs) != 0 {
		t.Fatalf("empty findings: %v %v", fs, err)
	}
	if fs, err := review.ParseFindings(`{"findings":[` + finding + `]}`); err != nil || len(fs) != 1 {
		t.Fatalf("%v %v", fs, err)
	}
	long := strings.Replace(finding, `"title":"Race"`, `"title":"`+strings.Repeat("é", 101)+`"`, 1)
	long = strings.Replace(long, `"detail":"Lock it."`, `"detail":"`+strings.Repeat("d", 2001)+`"`, 1)
	long = strings.Replace(long, `"file":"a.go"`, `"file":"`+strings.Repeat("f", 513)+`"`, 1)
	if fs, err := review.ParseFindings(`{"findings":[` + long + `]}`); err != nil || len(fs) != 1 ||
		fs[0].Title != strings.Repeat("é", 100) || len(fs[0].Detail) != 2000 || len(fs[0].File) != 512 {
		t.Fatalf("a long finding was not trimmed: %v %v", fs, err)
	}
	for _, file := range []string{"./x.go", "dir/", "a//b.go", " ./internal/review/ "} {
		text := `{"findings":[` + strings.Replace(finding, `"file":"a.go"`, `"file":"`+file+`"`, 1) + `]}`
		if fs, err := review.ParseFindings(text); err != nil || len(fs) != 1 {
			t.Errorf("path %q: expected acceptance, got %v %v", file, fs, err)
		}
	}
	for name, text := range map[string]string{
		"prose":              "Looks good to me!",
		"a fenced block":     "```json\n{\"findings\": []}\n```",
		"an unknown field":   `{"findings": [], "approve": true}`,
		"a bad severity":     `{"findings": [{"severity": "critical", "file": "a", "line": 1, "title": "t", "detail": "d"}]}`,
		"no findings key":    `{}`,
		"null findings":      `{"findings": null}`,
		"duplicate key":      `{"findings": [], "findings": []}`,
		"wrong case":         `{"Findings": []}`,
		"two objects":        `{"findings": []} {"findings": []}`,
		"trailing garbage":   `{"findings": []} ]`,
		"missing file":       `{"findings":[` + strings.Replace(finding, `"file":"a.go",`, "", 1) + `]}`,
		"empty file":         `{"findings":[` + strings.Replace(finding, `"file":"a.go"`, `"file":""`, 1) + `]}`,
		"blank file":         `{"findings":[` + strings.Replace(finding, `"file":"a.go"`, `"file":"\t "`, 1) + `]}`,
		"empty title":        `{"findings":[` + strings.Replace(finding, `"title":"Race"`, `"title":""`, 1) + `]}`,
		"blank title":        `{"findings":[` + strings.Replace(finding, `"title":"Race"`, `"title":" \u00a0"`, 1) + `]}`,
		"truncated blank":    `{"findings":[` + strings.Replace(finding, `"title":"Race"`, `"title":"`+strings.Repeat(" ", 200)+`t"`, 1) + `]}`,
		"empty detail":       `{"findings":[` + strings.Replace(finding, `"detail":"Lock it."`, `"detail":""`, 1) + `]}`,
		"blank detail":       `{"findings":[` + finding + "," + strings.Replace(finding, `"detail":"Lock it."`, `"detail":"\r\n"`, 1) + `]}`,
		"B02 placeholder":    b02Placeholder,
		"placeholder title":  `{"findings":[` + strings.Replace(finding, `"title":"Race"`, `"title":" \tTODO "`, 1) + `]}`,
		"placeholder detail": `{"findings":[` + finding + "," + strings.Replace(finding, `"detail":"Lock it."`, `"detail":" N/A "`, 1) + `]}`,
		"unknown short path": `{"findings":[` + strings.Replace(finding, `"file":"a.go"`, `"file":"x"`, 1) + `]}`,
		"absolute path":      `{"findings":[` + strings.Replace(finding, `"file":"a.go"`, `"file":"/a.go"`, 1) + `]}`,
		"parent path":        `{"findings":[` + strings.Replace(finding, `"file":"a.go"`, `"file":"../a.go"`, 1) + `]}`,
		"etc passwd":         `{"findings":[` + strings.Replace(finding, `"file":"a.go"`, `"file":"/etc/passwd"`, 1) + `]}`,
		"parent short path":  `{"findings":[` + strings.Replace(finding, `"file":"a.go"`, `"file":"../x"`, 1) + `]}`,
		"escaping path":      `{"findings":[` + strings.Replace(finding, `"file":"a.go"`, `"file":"a/../../x.go"`, 1) + `]}`,
		"null line":          `{"findings":[` + strings.Replace(finding, `"line":3`, `"line":null`, 1) + `]}`,
		"negative line":      `{"findings":[` + strings.Replace(finding, `"line":3`, `"line":-1`, 1) + `]}`,
		"too many":           `{"findings":[` + strings.Repeat(finding+",", 50) + finding + `]}`,
	} {
		if fs, err := review.ParseFindings(text); err == nil || len(fs) != 0 {
			t.Errorf("%s: expected rejection of the whole answer, got %v %v", name, fs, err)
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
	_ = json.NewEncoder(w).Encode(map[string]any{"stop_reason": "end_turn", "content": []map[string]any{{"type": "text", "text": reply}},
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
	return reviewerWithHandler(t, fakeModel{reply: reply, docsReply: docsReply})
}

func reviewerWithHandler(t *testing.T, handler http.Handler) (*review.Reviewer, *eventstore.Store) {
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
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	return &review.Reviewer{Store: st, Issuer: &capability.Issuer{Store: st, Leases: runner.NewBroker(st, nil)},
		Transport: func(string) http.RoundTripper { return rewrite{srv.URL} }, Now: func() time.Time { return now }}, st
}

var cfg = review.Config{Org: "acme", Runway: "web", Route: "models", Model: "m-1", Family: "anthropic", DailyTokens: 500}

func TestAReviewIsRecordedWithItsFindings(t *testing.T) {
	const detail = "docs/queue.md:12 requires releasing a slot on error. When setup fails, Retry reaches this return without releasing the slot and the next job stays queued."
	r, st := reviewer(t, `{"findings":[{"severity":"blocker","file":"queue.go","line":42,"title":"Setup failure keeps slot reserved","detail":"`+detail+`"}]}`)
	c, err := r.Review(ctx, cfg, "f1#1", strings.Repeat("a", 40), review.Pack{Security: true}, "anthropic")
	if err != nil || c.Passed() || c.Blockers != 1 || !c.SameFamily || !c.Security || c.Tokens != 350 {
		t.Fatalf("%+v %v", c, err)
	}
	got, ok, err := review.Latest(ctx, st, "acme", "f1#1", strings.Repeat("a", 40))
	if err != nil || !ok || got.Blockers != 1 {
		t.Fatalf("the recorded review %+v %v %v", got, ok, err)
	}
	want := review.Finding{Severity: review.Blocker, File: "queue.go", Line: 42, Title: "Setup failure keeps slot reserved", Detail: detail}
	if len(got.Findings) != 1 || got.Findings[0] != want {
		t.Fatalf("recorded findings %+v, want %+v", got.Findings, want)
	}
	if used, _ := supervise.Used(ctx, st, "acme", "2026-12-01"); used != 350 {
		t.Fatalf("tokens counted %d", used)
	}
}

// B01: a guard that checks one representation of a path and forwards another is a blocker,
// and a blocker fails the review gate.
func TestABoundaryMismatchBlockerFailsTheReview(t *testing.T) {
	const detail = "The merge guard classifies the incoming worker-facing path before the route's upstream base is applied, " +
		"so the request is checked on one representation and forwarded on another; a merge the policy refuses reaches the upstream."
	r, st := reviewer(t, `{"findings":[{"severity":"blocker","file":"internal/gateway/gateway.go","line":486,"title":"Merge guard checks the worker path but forwards the upstream path","detail":"`+detail+`"}]}`)
	commit := strings.Repeat("c", 40)
	c, err := r.Review(ctx, cfg, "f1#1", commit, review.Pack{Security: true, Changed: []string{"internal/gateway/gateway.go"}}, "anthropic")
	if err != nil || c.Passed() || c.Blockers != 1 || c.Failure != "" {
		t.Fatalf("a boundary-mismatch blocker: %+v %v", c, err)
	}
	got, ok, err := review.Latest(ctx, st, "acme", "f1#1", commit)
	if err != nil || !ok || got.Passed() || got.Blockers != 1 || len(got.Findings) != 1 ||
		got.Findings[0].Severity != review.Blocker || got.Findings[0].File != "internal/gateway/gateway.go" || got.Findings[0].Line != 486 {
		t.Fatalf("the recorded review %+v %v %v", got, ok, err)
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

func TestStructuredReviewRetriesAndAccountsForUsage(t *testing.T) {
	const (
		valid   = `{"findings":[]}`
		bad     = `{"findings":[{"severity":"blocker","line":1,"title":"missing file","detail":"add it"}]}`
		blank   = `{"findings":[{"severity":"minor","file":"","line":0,"title":"","detail":""}]}`
		concise = `{"findings":[{"severity":"minor","file":"x","line":3,"title":"Race","detail":"Lock it."}]}`
	)
	for _, tc := range []struct {
		name, first, second, stop, failure, errorText, retryHint string
		budget                                                   int64
		pack                                                     review.Pack
		findings                                                 int
	}{
		{name: "valid", first: valid, budget: 500},
		{name: "malformed then valid", first: "Looks good, ship it.", second: valid, budget: 500},
		{name: "schema violation then valid", first: bad, second: valid, budget: 500},
		{name: "blank finding then valid", first: blank, second: valid, budget: 500},
		{name: "placeholder then valid", first: b02Placeholder, second: concise, budget: 500,
			pack: review.Pack{Files: []review.File{{Path: "x"}}}, findings: 1, retryHint: "finding 1 has a placeholder title or detail"},
		{name: "unlisted short path then valid", first: strings.Replace(concise, `"file":"x"`, `"file":"y"`, 1), second: concise,
			budget: 500, pack: review.Pack{Changed: []string{"x"}}, findings: 1,
			retryHint: "finding 1 has a one-character path the review pack does not list"},
		{name: "truncated then valid", first: valid, stop: "max_tokens", second: valid, budget: 500},
		{name: "two invalid answers", first: bad, second: "Looks good, ship it.", failure: review.FailAnswer, budget: 500},
		{name: "two blank finding answers", first: blank, second: blank, failure: review.FailAnswer, budget: 500},
		{name: "two placeholder answers", first: b02Placeholder, second: b02Placeholder, failure: review.FailAnswer,
			errorText: "placeholder", budget: 500},
		{name: "placeholder retry would start past budget", first: b02Placeholder, failure: review.FailBudget, budget: 350},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			r, st := reviewerWithHandler(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				call := calls.Add(1)
				body, _ := io.ReadAll(req.Body)
				req.Body = io.NopCloser(bytes.NewReader(body))
				checkFindingsSchema(t, req)
				var sent struct {
					System    string `json:"system"`
					MaxTokens int    `json:"max_tokens"`
				}
				if err := json.Unmarshal(body, &sent); err != nil {
					t.Error(err)
				}
				if sent.MaxTokens != 8192 {
					t.Errorf("max_tokens %d, want 8192", sent.MaxTokens)
				}
				if call > 1 && tc.retryHint != "" && !strings.Contains(sent.System, "The previous answer was rejected: the reviewer did not answer with the JSON asked for: "+tc.retryHint+".") {
					t.Errorf("retry system prompt does not name the failed rule %q", tc.retryHint)
				}
				reply, stop := tc.first, tc.stop
				if call > 1 {
					reply, stop = tc.second, ""
				}
				if stop == "" {
					stop = "end_turn"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"stop_reason": stop, "content": []map[string]any{{"type": "text", "text": reply}},
					"usage": map[string]any{"input_tokens": 300, "output_tokens": 50},
				})
			}))
			cfg := cfg
			cfg.Model = "claude-sonnet-4-6"
			cfg.DailyTokens = tc.budget
			commit := strings.Repeat("a", 40)
			c, err := r.Review(ctx, cfg, "f1#1", commit, tc.pack, "openai")
			wantCalls := int32(1)
			if tc.second != "" {
				wantCalls = 2
			}
			wantTokens := int64(wantCalls) * 350
			if err != nil || c.Passed() != (tc.failure == "") || c.Failure != tc.failure || len(c.Findings) != tc.findings ||
				c.Tokens != wantTokens || calls.Load() != wantCalls {
				t.Fatalf("review %+v, calls %d, err %v", c, calls.Load(), err)
			}
			if used, err := supervise.Used(ctx, st, "acme", "2026-12-01"); err != nil || used != wantTokens {
				t.Fatalf("daily tokens %d, want %d, err %v", used, wantTokens, err)
			}
			if saved, ok, err := review.Latest(ctx, st, "acme", "f1#1", commit); err != nil || !ok || saved.Failure != tc.failure ||
				saved.Tokens != wantTokens || saved.Passed() != (tc.failure == "") || !strings.Contains(saved.Error, tc.errorText) {
				t.Fatalf("recorded review %+v, found %v, err %v", saved, ok, err)
			}
		})
	}
}

// Check the Messages request against the review rubric and independent schema examples.
func checkFindingsSchema(t *testing.T, req *http.Request) {
	t.Helper()
	var body struct {
		Model        string `json:"model"`
		System       string `json:"system"`
		OutputConfig struct {
			Format struct {
				Type   string `json:"type"`
				Schema any    `json:"schema"`
			} `json:"format"`
		} `json:"output_config"`
	}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.Model != "claude-sonnet-4-6" || body.OutputConfig.Format.Type != "json_schema" {
		t.Errorf("expected a Sonnet 4.6 JSON-schema request, got %+v, err %v", body, err)
		return
	}
	compiler := jsonschema.NewCompiler()
	const id = "urn:lucy:test:findings"
	if err := compiler.AddResource(id, body.OutputConfig.Format.Schema); err != nil {
		t.Error(err)
		return
	}
	schema, err := compiler.Compile(id)
	if err != nil {
		t.Error(err)
		return
	}
	// The review-rubric specification requires the same definitions in both model inputs.
	const wantSeverityRubric = "Use blocker for a source-supported, reachable regression in a required path, " +
		"violation of an explicit acceptance or scope rule, or a published contract materially contradicted by behavior. " +
		"A security or policy boundary mismatch is a blocker when a check, allowlist, or guard evaluates one representation " +
		"of an input but the system uses or forwards another (such as after normalization or decoding), letting a disallowed action through. " +
		"This includes a guard that inspects the incoming or worker-side value while the system forwards a rewritten, prefixed, joined, " +
		"or route-mapped value (such as a path under a configured upstream base); that is a blocker even when reaching it depends " +
		"on an ordinary supported configuration. " +
		"Dropping or cutting short output, data, or events that a feature's published contract or documented field semantics promise " +
		"is a blocker when it happens on a reachable normal path (not only a crash or error path), even when a later fix is possible. " +
		"State the violated rule and concrete consequence. Use major for a material issue that can safely be fixed after delivery, " +
		"and minor for a localized low-impact issue. A choice of remedy has no bearing on whether the defect blocks."
	beforeRubric, _, ok := strings.Cut(body.System, "\n\n"+wantSeverityRubric+"\n\n")
	if !ok {
		t.Error("review system prompt is missing the severity rubric paragraph")
	}
	for _, want := range []string{
		"map mandatory acceptance criteria to changed behavior",
		"through one caller or sibling entry point to its observable result",
		"failures immediately after a reservation, cross-boundary clocks or error mappings, and behavior that contradicts docs",
		"name the violated rule or cite the contract site and state the traced consequence in one or two sentences",
		"Set `line` to the changed line in the head commit, or the nearest verified causal line, and cite the contract site in `detail`.",
	} {
		if !strings.Contains(beforeRubric, want) {
			t.Errorf("review system prompt is missing %q before the severity rubric", want)
		}
	}
	severity, err := compiler.Compile(id + "#/properties/findings/items/properties/severity")
	if err != nil {
		t.Error(err)
	} else if severity.Description != wantSeverityRubric {
		t.Errorf("severity schema description = %q, want %q", severity.Description, wantSeverityRubric)
	}
	// A guard on the incoming value while a rewritten or route-mapped value is forwarded blocks in both inputs.
	const forwardedClause = "inspects the incoming or worker-side value while the system forwards a rewritten, prefixed, joined, " +
		"or route-mapped value (such as a path under a configured upstream base); that is a blocker even when reaching it depends " +
		"on an ordinary supported configuration."
	if !strings.Contains(body.System, forwardedClause) {
		t.Error("review system prompt is missing the forwarded-value guard clause")
	}
	if severity != nil && !strings.Contains(severity.Description, forwardedClause) {
		t.Error("severity schema description is missing the forwarded-value guard clause")
	}
	for example, valid := range map[string]bool{
		`{"findings":[]}`: true,
		`{"findings":[{"severity":"blocker","file":"a.go","line":3,"title":"t","detail":"d"}]}`: true,
		`{"findings":[],"approved":true}`: false,
		`{"findings":[{"severity":"critical","file":"a.go","line":3,"title":"t","detail":"d"}]}`:                                                                        false,
		`{"findings":[{"severity":"blocker","line":3,"title":"t","detail":"d"}]}`:                                                                                       false,
		`{"findings":[{"severity":"minor","file":"","line":0,"title":"t","detail":"d"}]}`:                                                                               false,
		`{"findings":[{"severity":"minor","file":"a.go","line":0,"title":"","detail":"d"}]}`:                                                                            false,
		`{"findings":[{"severity":"minor","file":"a.go","line":0,"title":"t","detail":""}]}`:                                                                            false,
		`{"findings":[{"severity":"major","file":"internal/review/review.go","line":61,"title":"nil deref on retry","detail":"Check the error.\nThen return early."}]}`: true,
		`{"findings":[{"severity":"minor","file":"a.go","line":0,"title":" ","detail":"d"}]}`:                                                                           true,
	} {
		var data any
		if err := json.Unmarshal([]byte(example), &data); err != nil {
			t.Error(err)
			continue
		}
		if err := schema.Validate(data); (err == nil) != valid {
			t.Errorf("schema validation for %s: %v", example, err)
		}
	}
}
