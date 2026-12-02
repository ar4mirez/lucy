package policy

import (
	"path/filepath"
	"strings"
	"unicode"
)

// FixtureGitAction describes one request that the runner can carry out without a shell.
// Exactly one field is set. Each stage request names a single literal checkout-relative path.
type FixtureGitAction struct {
	Path, Message string
}

// ParseFixtureGit accepts only a single git add or git commit request with one literal argument.
// Quoting can delimit the argument; no shell expansion, operators, or Git options are interpreted.
func ParseFixtureGit(command string) (FixtureGitAction, bool) {
	if strings.IndexFunc(command, unicode.IsControl) >= 0 {
		return FixtureGitAction{}, false
	}
	if arg, ok := strings.CutPrefix(command, "git commit -m "); ok {
		message, ok := fixtureLiteral(arg)
		return FixtureGitAction{Message: message}, ok && strings.TrimSpace(message) != ""
	}
	arg, ok := strings.CutPrefix(command, "git add ")
	if !ok {
		return FixtureGitAction{}, false
	}
	arg = strings.TrimPrefix(arg, "-- ")
	path, ok := fixtureLiteral(arg)
	if !ok || path == "." || !filepath.IsLocal(path) || filepath.Clean(path) != path || strings.HasPrefix(path, "-") {
		return FixtureGitAction{}, false
	}
	for _, part := range strings.Split(path, string(filepath.Separator)) {
		if strings.EqualFold(part, ".git") {
			return FixtureGitAction{}, false
		}
	}
	return FixtureGitAction{Path: path}, true
}

func fixtureLiteral(arg string) (string, bool) {
	if len(arg) >= 2 && (arg[0] == '\'' || arg[0] == '"') && arg[len(arg)-1] == arg[0] {
		literal := arg[1 : len(arg)-1]
		forbidden := string(arg[0])
		if arg[0] == '"' {
			forbidden += "$`\\"
		}
		return literal, !strings.ContainsAny(literal, forbidden)
	}
	for _, r := range arg {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._/-", r) {
			return "", false
		}
	}
	return arg, arg != ""
}
