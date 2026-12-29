package runner

import (
	"slices"
	"strings"
	"unicode"

	"github.com/ar4mirez/lucy/internal/policy"
)

// checkpointGit reports whether command is, as a whole, one git request that a session checkpoint
// needs: staging literal paths or everything, one commit with a literal message, or a push of HEAD
// to branch, the run's own, on origin. Shell operators, expansion, other options and other
// destinations are not. It clears nothing: the command is still decided as any other is.
func checkpointGit(command, branch string) bool {
	if strings.IndexFunc(command, unicode.IsControl) >= 0 {
		return false
	}
	if strings.HasPrefix(command, "git commit ") {
		_, ok := policy.ParseFixtureGit(command)
		return ok
	}
	if ref, ok := strings.CutPrefix(command, "git push origin "); ok {
		if a, ok := policy.ParseFixtureGit("git add " + branch); !ok || a.Path != branch {
			return false
		}
		return slices.Contains([]string{"HEAD", branch, "HEAD:" + branch, "HEAD:refs/heads/" + branch}, ref)
	}
	paths, ok := strings.CutPrefix(command, "git add ")
	if !ok {
		return false
	}
	if paths == "-A" || paths == "--all" {
		return true
	}
	return literalPaths(strings.TrimPrefix(paths, "-- "))
}

// literalPaths reports whether args is one or more literal paths, each quoted or not, with one
// space between them.
func literalPaths(args string) bool {
	for {
		end := strings.IndexByte(args, ' ')
		if args != "" && (args[0] == '\'' || args[0] == '"') {
			if end = strings.IndexByte(args[1:], args[0]); end < 0 {
				return false
			}
			end += 2
		}
		if end < 0 {
			end = len(args)
		}
		if _, ok := policy.ParseFixtureGit("git add -- " + args[:end]); !ok && args[:end] != "." {
			return false
		}
		if end == len(args) {
			return true
		}
		if args[end] != ' ' {
			return false
		}
		args = args[end+1:]
	}
}
