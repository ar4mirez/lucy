package review

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// Mode describes the scope of the model review.
type Mode string

const (
	Full    Mode = "full"
	Refresh Mode = "refresh"
)

// BuildRefreshPack compares the result to both inputs and compares each input to their common
// ancestor. The two input diffs are context, including for interactions across different files.
// A result that takes a one-sided base change verbatim is represented only in the base context.
// It fails when the result's comparisons do not fit whole: the caller then reviews the full PR.
func BuildRefreshPack(ctx context.Context, dir, previous, base, commit, goal, acceptance string, extraSecurity []string, maxBytes int) (Pack, error) {
	ancestor, err := gitText(ctx, dir, "merge-base", "--all", "--end-of-options", previous, base)
	if err != nil {
		return Pack{}, err
	}
	if len(strings.Fields(ancestor)) != 1 {
		return Pack{}, fmt.Errorf("review: refresh needs one common ancestor")
	}
	ancestor = strings.TrimSpace(ancestor)
	for _, parent := range []string{previous, base} {
		if _, err := gitText(ctx, dir, "merge-base", "--is-ancestor", "--end-of-options", parent, commit); err != nil {
			return Pack{}, err
		}
	}
	comparisons := []comparison{
		{title: "refresh result against the prior PR head", from: previous, to: commit, whole: true},
		{title: "refresh result against the incoming base", from: base, to: commit, whole: true},
		{title: "incoming base changes for context", from: ancestor, to: base},
		{title: "previously reviewed PR changes for context", from: ancestor, to: previous},
	}
	for i, comp := range comparisons {
		comparisons[i].paths, err = changedPaths(ctx, dir, comp.from, comp.to)
		if err != nil {
			return Pack{}, err
		}
	}
	result, againstBase, incoming, prior := comparisons[0].paths, comparisons[1].paths, comparisons[2].paths, comparisons[3].paths
	affected := pathSet(result, incoming)
	baseDiff, priorDiff := pathSet(againstBase), pathSet(prior)
	comparisons[0].paths = slices.DeleteFunc(result, func(name string) bool {
		return !baseDiff[name] && !priorDiff[name] // the result took a one-sided base change as is
	})
	comparisons[1].paths = slices.DeleteFunc(slices.Clone(againstBase), func(name string) bool { return !affected[name] })
	paths := make([]string, 0, len(affected))
	for name := range affected {
		paths = append(paths, name)
	}
	slices.Sort(paths)
	p, err := buildPack(ctx, dir, commit, goal, acceptance, extraSecurity, maxBytes, Pack{Mode: Refresh, Changed: paths, fullChanged: againstBase}, comparisons)
	// Keep the full-PR security lens, including on paths present only in the prior PR context.
	for _, name := range againstBase {
		if SecretLike(name) || matchAny(securitySensitive, name) || matchAny(extraSecurity, name) {
			p.Security = true
			if !slices.Contains(p.SecurityPaths, name) {
				p.SecurityPaths = append(p.SecurityPaths, name)
			}
		}
	}
	return p, err
}

func pathSet(lists ...[]string) map[string]bool {
	set := make(map[string]bool)
	for _, paths := range lists {
		for _, name := range paths {
			set[name] = true
		}
	}
	return set
}

// DocsChanges gives the full PR paths to the separately configured docs check.
func (p Pack) DocsChanges() []string {
	if p.Mode == Refresh {
		return p.fullChanged
	}
	return p.Changed
}
