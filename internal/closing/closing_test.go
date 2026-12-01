package closing_test

import (
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/closing"
)

// The oracle is GitHub's closing keywords (close, closes, closed, fix, fixes, fixed, resolve,
// resolves, resolved, ignoring case, with an optional colon, before #n, owner/repo#n or an issue
// URL) and the corpus rules closing-02/03: a keyword counts wherever it appears; "Part of" closes
// nothing.
func TestRefs(t *testing.T) {
	for text, want := range map[string]string{
		"Part of #12":               "",
		"Closes #12":                "#12",
		"fixes: #3 and resolves #4": "#3,#4",
		"> As the issue says, closed #7 is wrong":            "#7",
		"`fix #9` in a code span still closes":               "#9",
		"Fixes acme/web#5":                                   "#5",
		"Resolves globex/api#8":                              "globex/api#8",
		"Closes https://github.com/acme/web/issues/21":       "#21",
		"Refs #12, closing nothing":                          "",
		"prefix#12 and closes#13 are not keywords with refs": "",
		"CLOSES #1 and closes #1 again":                      "#1",
	} {
		if got := strings.Join(closing.Refs("acme/web", text), ","); got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
	if got := strings.Join(closing.Refs("acme/web", "body: part of #2", "commit: Fixes #2", "commit: closes #5"), ","); got != "#2,#5" {
		t.Fatalf("across the body and commits: %q", got)
	}
}

func TestUnintended(t *testing.T) {
	got := closing.Unintended([]string{"#2", "#5", "globex/api#8"}, []int{2})
	if strings.Join(got, ",") != "#5,globex/api#8" {
		t.Fatalf("%v", got)
	}
}
