// Package publictext is lucy's lint of the text it publishes for an org (LUCY-VAL-011): the commit
// messages of a run's work and the pull request's title and body. It finds local paths, a bare
// @handle outside code, anything the secret redaction would redact, internal-note markers, the
// names of other orgs, and the org's own deny terms, with an owner-quote marker beside one named as
// such. A finding names the rule and where, never the text that matched, so a secret is not
// echoed.
package publictext

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/spec"
)

// Rules.
const (
	RuleLocalPath    = "local-path"
	RuleBareHandle   = "bare-handle"
	RuleSecret       = "secret"
	RuleInternalNote = "internal-note"
	RuleOtherOrg     = "other-org"
	RuleDenied       = "denied-term"
	RuleOwnerQuote   = "owner-quote"
)

// Finding is one thing the lint found: the rule, where (as the caller named the text), the line,
// and a short reason that never repeats what matched.
type Finding struct {
	Rule  string
	Where string
	Line  int
	Why   string
}

func (f Finding) String() string {
	return fmt.Sprintf("%s line %d: %s (%s)", f.Where, f.Line, f.Why, f.Rule)
}

// Org is what the lint knows about an org: the other orgs' names and its own deny terms.
type Org struct {
	Others []string // the other orgs' names (their namespaces and display names)
	Deny   []string // the org's spec.public.deny
	// Commit, when set, reports whether a full object ID names a commit in the repository the text
	// is about; such an ID is not a secret.
	Commit func(id string) bool
}

var (
	localPath = regexp.MustCompile(`(?i)(^|[\s"'(=\x60:])(/home/[^\s/]+|/Users/[^\s/]+|/root(/|\b)|/tmp/\S|/private/tmp/\S|/var/folders/\S|[a-z]:\\Users\\|~/\S)`)
	// A handle: @ and a GitHub login, not preceded by a word character (so an email is not one).
	handle    = regexp.MustCompile(`(^|[^\w.@/-])@[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})`)
	codeSpan  = regexp.MustCompile("`[^`\n]*`")
	noteMarks = []string{"note to self", "internal:", "internal note", "do not publish", "don't publish", "not for publication", "todo(owner)", "fixme(owner)", "private note"}
	quoteWord = `(?:said|says|decided|decides|wants|wanted|asked|told|approved|insisted)`
)

// Lint lints text, named where (for example "commit 1a2b3c4" or "title"), for org.
func Lint(where, text string, org Org) []Finding {
	var out []Finding
	add := func(rule string, line int, why string) {
		f := Finding{Rule: rule, Where: where, Line: line, Why: why}
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	inFence := false
	for i, line := range strings.Split(text, "\n") {
		n := i + 1
		trimmed := strings.TrimSpace(line)
		fence := strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")
		if fence {
			inFence = !inFence
		}
		if localPath.MatchString(line) {
			add(RuleLocalPath, n, "a local path")
		}
		if !fence && !inFence && handle.MatchString(codeSpan.ReplaceAllString(line, "")) {
			add(RuleBareHandle, n, "an @handle outside code: write it in backticks unless it should notify someone")
		}
		if masked := maskObjectIDs(line, org); policy.Redact(masked) != masked {
			add(RuleSecret, n, "something that looks like a secret")
		}
		low := strings.ToLower(line)
		for _, m := range noteMarks {
			if strings.Contains(low, m) {
				add(RuleInternalNote, n, "an internal note")
				break
			}
		}
		for _, o := range org.Others {
			if o != "" && word(o).MatchString(line) {
				add(RuleOtherOrg, n, "another org's name")
				break
			}
		}
		for _, d := range org.Deny {
			if d == "" || !word(d).MatchString(line) {
				continue
			}
			if quoted(d).MatchString(line) {
				add(RuleOwnerQuote, n, "an owner quote: a quote marker beside one of the org's deny terms")
			} else {
				add(RuleDenied, n, "one of the org's deny terms")
			}
		}
	}
	return out
}

// tokenRun is a run of the characters a token is made of, as policy.Redact sees one.
var tokenRun = regexp.MustCompile(`[A-Za-z0-9+/=_\-]{32,}`)

// The lengths of a full git object ID: SHA-1 and SHA-256.
const objectIDsha1, objectIDsha256 = 40, 64

// maskObjectIDs replaces each token of line that is exactly a lowercase 40- or 64-hex object ID
// and is not a secret: it names a commit in the repository (org.Commit), or the line is in git's
// merge-message form ("Merge commit '<id>'", "Merge branch 'x' of <url> into y"). Every other token
// is left as it is, so the secret rules keep their reach; a credential-named assignment or query
// parameter holding an ID is still found, since only the ID itself is replaced.
func maskObjectIDs(line string, org Org) string {
	merge := strings.HasPrefix(line, "Merge ")
	return tokenRun.ReplaceAllStringFunc(line, func(tok string) string {
		if len(tok) != objectIDsha1 && len(tok) != objectIDsha256 || strings.Trim(tok, "0123456789abcdef") != "" {
			return tok
		}
		if merge || org.Commit != nil && org.Commit(tok) {
			return "commit"
		}
		return tok
	})
}

// word matches s as a whole word, ignoring case.
func word(s string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(^|[^\pL\pN_])` + regexp.QuoteMeta(s) + `($|[^\pL\pN_])`)
}

// quoted matches a quote marker beside s: "s said", "s decided", "per s", "according to s",
// "as s said".
func quoted(s string) *regexp.Regexp {
	q := regexp.QuoteMeta(s)
	return regexp.MustCompile(`(?i)(^|[^\pL\pN_])(` + q + `\W+` + quoteWord + `|(per|according to|as)\s+` + q + `)($|[^\pL\pN_])`)
}

// Orgs reads each org's lint config from the admitted Airspaces: the other orgs' names and the
// org's spec.public.deny, by org.
func Orgs(rs []spec.Resource) map[string]Org {
	names := map[string][]string{}
	deny := map[string][]string{}
	for _, r := range rs {
		if r.APIVersion != spec.LucyAPIVersion || r.Kind != "Airspace" {
			continue
		}
		org := r.Metadata.Namespace
		ns := []string{org}
		if d, _ := r.Spec["displayName"].(string); d != "" && !strings.EqualFold(d, org) {
			ns = append(ns, d)
		}
		names[org] = ns
		pub, _ := r.Spec["public"].(map[string]any)
		list, _ := pub["deny"].([]any)
		for _, v := range list {
			if s, _ := v.(string); s != "" && !strings.ContainsFunc(s, unicode.IsControl) {
				deny[org] = append(deny[org], s)
			}
		}
	}
	out := map[string]Org{}
	for org := range names {
		o := Org{Deny: deny[org]}
		for other, ns := range names {
			if other != org {
				o.Others = append(o.Others, ns...)
			}
		}
		slices.Sort(o.Others)
		out[org] = o
	}
	return out
}
