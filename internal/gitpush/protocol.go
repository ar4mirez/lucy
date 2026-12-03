// Package gitpush describes the Git smart HTTP operation a push clearance can authorize.
package gitpush

import (
	"regexp"
	"strings"
)

const (
	Service     = "git-receive-pack"
	RequestType = "application/x-git-receive-pack-request"
	ResultType  = "application/x-git-receive-pack-result"
)

var repository = regexp.MustCompile(`^[a-zA-Z0-9-]+/[a-zA-Z0-9_.-]+$`)
var objectID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// Repository reports whether s is a GitHub owner/name.
func Repository(s string) bool {
	return len(s) <= 480 && repository.MatchString(s) && !strings.HasSuffix(s, "/.") && !strings.HasSuffix(s, "/..")
}

// Path is the upstream path for a repository's receive-pack service.
func Path(repo string) string { return "/" + repo + ".git/" + Service }

// ValidUpdate reports whether the IDs have the same object format and the update writes a branch.
func ValidUpdate(ref, old, new string) bool {
	branch, ok := strings.CutPrefix(ref, "refs/heads/")
	return ok && branch != "" && len(ref) <= 255 && !strings.ContainsAny(ref, "\x00\r\n\t ") &&
		old != new && len(old) == len(new) && objectID.MatchString(old) && objectID.MatchString(new) && !NullID(new)
}

// NullID reports whether an object ID denotes an absent ref.
func NullID(id string) bool { return strings.Trim(id, "0") == "" }
