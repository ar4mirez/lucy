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

// An object ID is not a secret when it names a commit of the repository, or sits in git's
// merge-message form; any other secret rule still applies (issue 293).
func TestAnObjectIDIsNotASecret(t *testing.T) {
	const id = "213062b4d5b1c0c1f0e6a1d0e6b3c3a5f9e8d7c6" // 40 lowercase hex
	const id256 = id + "0123456789abcdef01234567"
	known := org
	known.Commit = func(s string) bool { return s == id || s == id256 }
	for _, c := range []struct {
		text string
		org  publictext.Org
		want string
	}{
		{"Merge commit '" + id + "'", org, ""},
		{"Merge branch 'main' of https://github.com/acme/web into fix " + id, org, ""},
		{"Merge commit '" + id256 + "'", org, ""},
		{"Revert " + id, known, ""},
		{"Revert " + id256, known, ""},
		{"Revert " + id, org, "secret"}, // not a merge message, and not a commit of the repository
		{"Revert " + strings.ToUpper(id[:20]) + id[20:], known, "secret"},
		{"Merge commit 'Ab3dE5f7A9c1B3d5E7f9a1C3b5D7e9F1a3C5b7D9'", org, "secret"},
		{"Merge commit 'zz062b4d5b1c0c1f0e6a1d0e6b3c3a5f9e8d7c6q'", org, "secret"},
		{"Merge commit '" + id[:39] + "'", org, "secret"}, // not a full object ID: as it was
		{"Merge " + fakeToken, org, "secret"},
		{"Merge branch 'x' with token=" + id, org, "secret"},
		{"Merge branch 'x' with Authorization: Bearer " + id, org, "secret"},
		{"Fetch https://u:" + id + "@example.com/r", known, "secret"},
		{"Call https://example.com/api?key=" + id, known, "secret"},
	} {
		if got := rules(publictext.Lint("commit 1a2b3c4", c.text, c.org)); got != c.want {
			t.Errorf("%q: %q, want %q", c.text, got, c.want)
		}
	}
}
