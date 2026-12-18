package flightnew

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/spec"
)

const policyDoc = "apiVersion: ai-sdlc.io/v1alpha1\nkind: AutonomyPolicy\nmetadata: { name: standard, namespace: acme }\nspec:\n  levels:\n" +
	"    - { level: 0, name: L0, permissions: { read: ['*'], write: [], execute: [] }, guardrails: { requireApproval: all }, monitoring: continuous }\n" +
	"    - { level: 1, name: L1, permissions: { read: ['*'], write: [], execute: [] }, guardrails: { requireApproval: security-critical-only }, monitoring: continuous }\n" +
	"  promotionCriteria: {}\n  demotionTriggers:\n    - { trigger: critical-security-incident, action: demote-to-0, cooldown: 4w }\n"

// configDir writes an airspace acme with Runway web, whose spec is runwaySpec, and its policy.
func configDir(t *testing.T, runwaySpec string, extra map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"airspace.yaml": "apiVersion: lucy/v1alpha1\nkind: Airspace\nmetadata: { name: acme, namespace: acme }\nspec: {}\n",
		"runway.yaml":   "apiVersion: lucy/v1alpha1\nkind: Runway\nmetadata: { name: web, namespace: acme }\nspec: " + runwaySpec + "\n",
		"policy.yaml":   policyDoc,
	}
	for k, v := range extra {
		files[k] = v
	}
	for name, doc := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func base() Request {
	return Request{Org: "acme", Name: "fix-login", Runway: "web", Goal: "fix the login page", Acceptance: "the login test passes"}
}

// A draft with no problems is written, and the directory then loads as lucy config validate does:
// nothing refused, the Flight Ready, with the fields asked for.
func TestBuildWritesAFlightConfigValidateAdmits(t *testing.T) {
	dir := configDir(t, "{ autonomyPolicy: standard, autonomyLevel: 1 }", nil)
	r := base()
	r.Class, r.Closes, r.Goal = "web-fix", []int{12, 14}, "fix the login page:\n- the form\n- the \"error\" text: it says # nothing"
	d := Build(dir, r, nil)
	if len(d.Problems) > 0 {
		t.Fatalf("problems: %q", d.Problems)
	}
	if d.Rel != "acme/flights/fix-login.yaml" || d.Posture != policy.PostureGreen || !d.Inherits {
		t.Fatalf("draft %+v", d)
	}
	if !strings.Contains(string(d.YAML), "posture applies (green now)") || strings.Contains(string(d.YAML), "autonomy:") {
		t.Fatalf("the YAML should state no autonomy and say whose applies:\n%s", d.YAML)
	}
	if err := Write(dir, d); err != nil {
		t.Fatal(err)
	}
	set, err := spec.LoadDir(dir)
	if err != nil || set.Invalid() != 0 {
		t.Fatalf("load: %v, %d refused", err, set.Invalid())
	}
	var found bool
	for _, res := range set.Results {
		if res.Source.File != d.Rel {
			continue
		}
		found = true
		c, _ := res.Condition(spec.ConditionReady)
		if c.Status != spec.True || res.Resource.Spec["goal"] != r.Goal || res.Resource.Spec["class"] != "web-fix" {
			t.Fatalf("the Flight %+v, ready %+v", res.Resource.Spec, c)
		}
	}
	if !found {
		t.Fatal("the written Flight was not loaded")
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "acme", "flights"))
	if len(entries) != 1 {
		t.Fatalf("the directory holds %d files, want only the Flight", len(entries))
	}
	// The same request again finds its name and its file taken, and writes nothing.
	again := Build(dir, r, nil)
	if !hasProblem(again, `name "fix-login": Flight acme/fix-login already has it`) || !hasProblem(again, "already exists") {
		t.Fatalf("problems %q", again.Problems)
	}
	if err := Write(dir, Draft{Org: "acme", Name: "fix-login", Rel: d.Rel, YAML: []byte("x")}); err == nil {
		t.Fatal("Write overwrote a file")
	}
}

func hasProblem(d Draft, sub string) bool {
	return slices.ContainsFunc(d.Problems, func(p string) bool { return strings.Contains(p, sub) })
}

// Every invalid request lists why, and Build writes nothing for any.
func TestBuildRefusesAndListsWhy(t *testing.T) {
	for name, c := range map[string]struct {
		runway string
		extra  map[string]string
		edit   func(*Request)
		inUse  string
		want   []string
	}{
		"looser than the Runway": {runway: "{ autonomyPolicy: standard, autonomyLevel: 0 }", edit: func(r *Request) { r.Autonomy = "green" },
			want: []string{`autonomy "green" is looser than Runway acme/web's owner posture`}},
		"no posture anywhere": {runway: "{}", want: []string{"autonomy: Runway acme/web sets no posture"}},
		"no such runway": {runway: "{}", edit: func(r *Request) { r.Runway, r.Autonomy = "api", "owner" },
			want: []string{`runway "api": no such Runway is admitted in org "acme"`}},
		"missing fields": {runway: "{}", edit: func(r *Request) { *r = Request{Org: "acme", Runway: "web", Autonomy: "owner"} },
			want: []string{"name: give one", "goal: give one", "acceptance: give one"}},
		"bad values": {runway: "{}", edit: func(r *Request) {
			r.Name, r.Class, r.Shape, r.Autonomy, r.Closes = "Fix_Login", "Web", "build", "yolo", []int{3, 3, 0}
		}, want: []string{`name "Fix_Login"`, `class "Web"`, `shape "build"`, `autonomy "yolo"`, "issue 3 is named twice", "0 is not an issue number"}},
		"research needs a report": {runway: "{}", edit: func(r *Request) { r.Shape, r.Delivery, r.Autonomy = "research", "pull-request", "owner" },
			want: []string{`delivery "pull-request": a research Flight delivers report`}},
		"a goal too long": {runway: "{}", edit: func(r *Request) { r.Goal, r.Autonomy = strings.Repeat("é", MaxText+1), "owner" },
			want: []string{"goal: 4097 characters"}},
		"a refused resource in the directory": {runway: "{}", extra: map[string]string{"broken.yaml": "kind: Nope\n"},
			edit: func(r *Request) { r.Autonomy = "owner" }, want: []string{"already has a refused resource: broken.yaml", "has 1 refused resources"}},
		"a name in another org": {runway: "{}", extra: map[string]string{"other.yaml": "apiVersion: lucy/v1alpha1\nkind: Flight\nmetadata: { name: fix-login, namespace: beta }\nspec: {}\n"},
			edit: func(r *Request) { r.Autonomy = "owner" }, want: []string{"Flight beta/fix-login already has it, in other.yaml"}},
		"a name the Tower flew": {runway: "{}", edit: func(r *Request) { r.Autonomy = "owner" }, inUse: "the Tower flew flight fix-login",
			want: []string{`name "fix-login": the Tower flew flight fix-login`}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := configDir(t, c.runway, c.extra)
			r := base()
			if c.edit != nil {
				c.edit(&r)
			}
			d := Build(dir, r, func(string) string { return c.inUse })
			for _, w := range c.want {
				if !hasProblem(d, w) {
					t.Errorf("no problem mentions %q: %q", w, d.Problems)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, "acme")); err == nil {
				t.Fatal("Build wrote into the config directory")
			}
		})
	}
}

// A posture the Flight states is written; one at least as strict as its Runway's is kept.
func TestBuildKeepsAStricterAutonomy(t *testing.T) {
	dir := configDir(t, "{ autonomyPolicy: standard, autonomyLevel: 1 }", nil)
	r := base()
	r.Autonomy = "owner"
	d := Build(dir, r, nil)
	if len(d.Problems) > 0 || d.Posture != policy.PostureOwner || d.Inherits || !strings.Contains(string(d.YAML), "autonomy: owner") {
		t.Fatalf("draft %+v\n%s", d, d.YAML)
	}
}

func TestPrefillFromAnIssue(t *testing.T) {
	body := "The login page fails.\r\n\r\n## Steps\n\n1. open it\n\n## Acceptance test\n\n- the login test passes\n- no regressions\n\n```\n## Acceptance not a heading in code\n```\n\n## Notes\n\nsee #3\n"
	r, problems := Prefill(Request{Org: "acme", Runway: "web", FromIssue: 7}, Issue{Number: 7, Title: " Fix login ", Body: body, Open: true})
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	if r.Acceptance != "- the login test passes\n- no regressions\n\n```\n## Acceptance not a heading in code\n```" {
		t.Fatalf("acceptance %q", r.Acceptance)
	}
	if r.Goal != "Fix login\n\nThe login page fails.\n\n## Steps\n\n1. open it\n\n## Notes\n\nsee #3" {
		t.Fatalf("goal %q", r.Goal)
	}
	if !slices.Equal(r.Closes, []int{7}) || DefaultName(r) != "issue-7" {
		t.Fatalf("closes %v, name %q", r.Closes, DefaultName(r))
	}
	// What the owner gives is kept; a closed issue, or one with no acceptance, is refused.
	r, problems = Prefill(Request{Goal: "mine", Acceptance: "mine too", Closes: []int{}}, Issue{Number: 8, Title: "t", Body: "**Acceptance:**\nfrom the issue", Open: false})
	if r.Goal != "mine" || r.Acceptance != "mine too" || len(r.Closes) != 0 || len(problems) != 1 || !strings.Contains(problems[0], "closed") {
		t.Fatalf("%+v %q", r, problems)
	}
	_, problems = Prefill(Request{}, Issue{Number: 9, Title: "t", Body: "no section", Open: true})
	if len(problems) != 1 || !strings.Contains(problems[0], "no acceptance section") {
		t.Fatalf("%q", problems)
	}
	if _, acc := SplitAcceptance("**Acceptance**\nit works\n**Out of scope**\nmore"); acc != "it works" {
		t.Fatalf("bold section %q", acc)
	}
}

// A refused draft is never written, and a write through a symlink out of the directory fails.
func TestWriteRefusesProblemsAndEscapes(t *testing.T) {
	dir := configDir(t, "{}", nil)
	if err := Write(dir, Draft{Rel: "acme/flights/x.yaml", Problems: []string{"no"}}); err == nil {
		t.Fatal("wrote a draft with problems")
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "acme")); err != nil {
		t.Fatal(err)
	}
	if err := Write(dir, Draft{Name: "x", Rel: "acme/flights/x.yaml", YAML: []byte("x: 1\n")}); err == nil {
		t.Fatal("wrote through a symlink")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatal("wrote outside the config directory")
	}
}
