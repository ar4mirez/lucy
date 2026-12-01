package publictext_test

import (
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/publictext"
)

// The oracle is LUCY-VAL-011's list and the corpus rules public-01/02/03: no internal notes, owner
// quotes, local paths or other orgs' names; no bare @handle outside code; nothing that looks like a
// secret. A finding never repeats the text it matched.

var org = publictext.Org{Others: []string{"globex", "Globex Corp"}, Deny: []string{"Jane Doe", "firstmate"}}

// fakeToken is built at run time, so no scanner takes the test for a leak.
var fakeToken = "gh" + "p_" + strings.Repeat("Ab12", 9)

func rules(fs []publictext.Finding) string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Rule)
	}
	return strings.Join(out, ",")
}

func TestLint(t *testing.T) {
	for text, want := range map[string]string{
		"Fix the login retry":                          "",
		"Read config from /home/alice/src/app":         "local-path",
		"Built in ~/work/app first":                    "local-path",
		"See C:\\Users\\bob\\app":                      "local-path",
		"Thanks @octocat for the report":               "bare-handle",
		"Thanks `@octocat` for the report":             "",
		"Mail me at dev@example.com":                   "",
		"Use the `@types/node` package":                "",
		"token " + fakeToken:                           "secret",
		"Note to self: tidy this later":                "internal-note",
		"Do not publish: the outage cause":             "internal-note",
		"Ported the fix from globex":                   "other-org",
		"Ported from Globex Corp's fork":               "other-org",
		"Globexian tooling is unrelated":               "",
		"Asked Jane Doe about the schema":              "denied-term",
		"Jane Doe decided to drop the flag":            "owner-quote",
		"Per Jane Doe, the flag goes":                  "owner-quote",
		"As firstmate said, keep it":                   "owner-quote",
		"The firstmate ran it":                         "denied-term",
		"A plain sentence about the decided behaviour": "",
	} {
		if got := rules(publictext.Lint("title", text, org)); got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}

func TestCodeIsNotABareHandle(t *testing.T) {
	text := "Intro\n```\nnpm i @scope/pkg\n@decorator\n```\nAfter"
	if fs := publictext.Lint("body", text, org); len(fs) != 0 {
		t.Fatalf("%v", fs)
	}
}

func TestAFindingNamesWhereNotWhat(t *testing.T) {
	fs := publictext.Lint("commit 1a2b3c4", "subject\n\nline two "+fakeToken, org)
	if len(fs) != 1 || fs[0].Line != 3 || fs[0].Where != "commit 1a2b3c4" || strings.Contains(fs[0].String(), fakeToken) {
		t.Fatalf("%+v", fs)
	}
}

// A fence line opens or closes a code block, but is linted by every rule but the bare-handle one.
func TestAFenceLineIsStillLinted(t *testing.T) {
	for text, want := range map[string]string{
		"```sh /home/alice/app\nls\n```":   "local-path",
		"intro\n~~~" + fakeToken + "\n~~~": "secret",
		"```sh @scope/pkg\nnpm i\n```":     "",
	} {
		if got := rules(publictext.Lint("body", text, org)); got != want {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
	}
}
