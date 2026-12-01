// Package closing reads the issues a pull request would close (LUCY-VAL-009): every closing keyword
// (close, closes, closed, fix, fixes, fixed, resolve, resolves, resolved, as GitHub reads them,
// ignoring case, with an optional colon) followed by an issue reference, wherever it appears: in
// the body and in every commit message, quoted prose and code included, since the forge does not
// care where a keyword sits.
package closing

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// ref is a closing keyword and the issue reference after it: #12, owner/repo#12, or the issue's
// URL on github.com.
var ref = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\b:?\s+` +
	`(?:https?://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/issues/(\d{1,9})|([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)?#(\d{1,9}))\b`)

// Refs returns the issues text would close, for a pull request in repo ("owner/name"): "#12" for an
// issue of repo itself, "owner/other#12" for another repository's, sorted, each once.
func Refs(repo string, texts ...string) []string {
	var out []string
	for _, text := range texts {
		for _, m := range ref.FindAllStringSubmatch(text, -1) {
			other, n := m[1], m[2]
			if n == "" {
				other, n = m[3], m[4]
			}
			out = append(out, Name(repo, other, n))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Name names issue n of other ("" for repo itself) as Refs does.
func Name(repo, other, n string) string {
	num, err := strconv.Atoi(n)
	if err != nil || num <= 0 {
		return ""
	}
	if other == "" || strings.EqualFold(other, repo) {
		return "#" + strconv.Itoa(num)
	}
	return fmt.Sprintf("%s#%d", strings.ToLower(other), num)
}

// Unintended returns the refs that name an issue intended does not: every issue of another
// repository, and each of repo's issues not in intended.
func Unintended(refs []string, intended []int) []string {
	var out []string
	for _, r := range refs {
		n, ok := strings.CutPrefix(r, "#")
		if num, err := strconv.Atoi(n); ok && err == nil && slices.Contains(intended, num) {
			continue
		}
		out = append(out, r)
	}
	return out
}
