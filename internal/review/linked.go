package review

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/ar4mirez/lucy/internal/policy"
)

const (
	maxLinkedPassages  = 8
	maxLinkedBytes     = 12_000 // rendered, within the pack budget
	maxPassageBytes    = 2_400
	linkedLineRadius   = 12
	maxLinkedScanFiles = 32
	maxLinkedScanBytes = 2_000_000
)

// LinkedPassage is an excerpt of a path at the reviewed commit, with inclusive source lines.
type LinkedPassage struct {
	Path                string
	FirstLine, LastLine int
	Text                string
}

func (p LinkedPassage) title() string {
	return fmt.Sprintf("linked passage %s:%d-%d", policy.Redact(p.Path), p.FirstLine, p.LastLine)
}

var (
	taskPathPattern = regexp.MustCompile(`[\pL\pN_./:#%+@?&=~\\-]+`)
	atxHeading      = regexp.MustCompile(`^ {0,3}(#{1,6})[ \t]+(.+?)\s*$`)
	mdFence         = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")
	colonLocator    = regexp.MustCompile(`^([1-9][0-9]*)(?:-([1-9][0-9]*)|(:[1-9][0-9]*))?$`)
	anchorLocator   = regexp.MustCompile(`^L([1-9][0-9]*)(?:-L([1-9][0-9]*))?$`)
)

type taskReference struct {
	path, anchor string
	line, end    int // end is the last line of a window that starts at line, or 0 to center on line
}

// citedLines returns the first cited line and, for a range or column locator, the last line
// of a window that starts there.
func citedLines(locator string, pattern *regexp.Regexp) (first, end int, ok bool) {
	match := pattern.FindStringSubmatch(locator)
	if match == nil {
		return 0, 0, false
	}
	first, err := strconv.Atoi(match[1])
	if err != nil {
		return 0, 0, false
	}
	switch {
	case match[2] != "":
		last, err := strconv.Atoi(match[2])
		if err != nil || last < first {
			return 0, 0, false
		}
		end = min(last, first+linkedLineRadius)
	case len(match) > 3 && match[3] != "":
		end = first + linkedLineRadius
	}
	return first, end, true
}

func taskReferences(acceptance, goal string, tree map[string]int, changed []string) []taskReference {
	var located, plain []taskReference
	seen := make(map[taskReference]bool)
	for _, text := range []string{acceptance, goal} {
		for _, token := range taskPathPattern.FindAllString(text, -1) {
			token = strings.TrimRight(token, ".:")
			name, anchor, hasAnchor := strings.Cut(token, "#")
			name, number, hasLine := strings.Cut(name, ":")
			ref := taskReference{path: strings.TrimPrefix(name, "./")}
			if _, ok := tree[ref.path]; !ok || hasLine && hasAnchor {
				continue
			}
			if hasAnchor {
				if line, end, ok := citedLines(anchor, anchorLocator); ok {
					ref.line, ref.end = line, end
				} else if decoded, err := url.PathUnescape(anchor); err == nil && decoded != "" {
					ref.anchor = decoded
				} else {
					continue
				}
			}
			if hasLine {
				line, end, ok := citedLines(number, colonLocator)
				if !ok {
					continue
				}
				ref.line, ref.end = line, end
			}
			if seen[ref] {
				continue
			}
			seen[ref] = true
			if hasAnchor || hasLine {
				located = append(located, ref)
			} else if !slices.Contains(changed, ref.path) {
				plain = append(plain, ref)
			}
		}
	}
	return append(located, plain...)
}

func linkedPassages(ctx context.Context, dir, commit string, p Pack, tree map[string]int, budget int) ([]LinkedPassage, int) {
	room := min(budget, maxLinkedBytes)
	if room <= sectionBytes("linked passage", "") || len(tree) == 0 {
		return nil, budget
	}
	var passages []LinkedPassage
	linesByPath := make(map[string][]string)
	scanFiles, scanBytes := maxLinkedScanFiles, maxLinkedScanBytes
	for _, ref := range taskReferences(p.Acceptance, p.Goal, tree, p.Changed) {
		if len(passages) == maxLinkedPassages || room <= sectionBytes("linked passage", "") {
			break
		}
		lines, read := linesByPath[ref.path]
		if !read {
			size := tree[ref.path]
			if scanFiles == 0 || size > scanBytes {
				continue
			}
			scanFiles--
			scanBytes -= size
			lines = linkedLines(ctx, dir, commit, ref.path)
			linesByPath[ref.path] = lines
		}
		passage, ok := linkedPassage(ref, lines)
		if !ok || slices.Contains(passages, passage) {
			continue
		}
		cost := sectionBytes(passage.title(), passage.Text)
		if cost <= room {
			passages = append(passages, passage)
			room -= cost
			budget -= cost
		}
	}
	return passages, budget
}

func linkedLines(ctx context.Context, dir, commit, name string) []string {
	raw, ok := readReviewFile(ctx, dir, commit, name)
	if !ok || raw == "" {
		return nil
	}
	text := policy.Redact(raw)
	// Redact before slicing so a credential that spans lines stays masked. If redaction
	// folded lines, this blob cannot supply a passage with accurate source line numbers.
	if strings.Count(text, "\n") != strings.Count(raw, "\n") {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

func linkedPassage(ref taskReference, lines []string) (LinkedPassage, bool) {
	if len(lines) == 0 || ref.line > len(lines) {
		return LinkedPassage{}, false
	}
	first, end := 0, min(len(lines), 2*linkedLineRadius+1)
	if ref.anchor != "" {
		if ext := strings.ToLower(path.Ext(ref.path)); ext != ".md" && ext != ".markdown" {
			return LinkedPassage{}, false
		}
		first, end = headingSection(lines, ref.anchor)
		if first == end {
			return LinkedPassage{}, false
		}
	}
	if ref.end > 0 {
		first, end = ref.line-1, min(len(lines), ref.end)
	} else if ref.line > 0 {
		first = ref.line - 1
		end = min(len(lines), ref.line+linkedLineRadius)
		// Reserve space for the cited line and nearby following lines before adding any lead-in.
		room := max(0, maxPassageBytes-len(lines[first])) / 2
		for first > max(0, ref.line-1-linkedLineRadius) && len(lines[first-1])+1 <= room {
			first--
			room -= len(lines[first]) + 1
		}
	}
	last := first
	size := len(lines[first])
	for last+1 < end && size+1+len(lines[last+1]) <= maxPassageBytes {
		last++
		size += 1 + len(lines[last])
	}
	text := strings.Join(lines[first:last+1], "\n")
	return LinkedPassage{Path: ref.path, FirstLine: first + 1, LastLine: last + 1, Text: capText(text, maxPassageBytes)}, true
}

func headingSection(lines []string, anchor string) (first, end int) {
	wanted := headingAnchor(anchor)
	counts := make(map[string]int)
	var fence string
	level := 0
	for i, line := range lines {
		if marks := mdFence.FindStringSubmatch(line); marks != nil {
			if fence == "" {
				fence = marks[1]
			} else if strings.HasPrefix(marks[1], fence) && strings.TrimSpace(strings.TrimPrefix(strings.TrimLeft(line, " "), marks[1])) == "" {
				fence = ""
			}
			continue
		}
		if fence != "" {
			continue
		}
		if heading := atxHeading.FindStringSubmatch(line); heading != nil {
			if level != 0 {
				if len(heading[1]) <= level {
					return first, i
				}
				continue
			}
			slug := headingAnchor(heading[2])
			count := counts[slug]
			counts[slug]++
			if count > 0 {
				slug += "-" + strconv.Itoa(count)
			}
			if slug == wanted {
				first, level = i, len(heading[1])
			}
		}
	}
	if level != 0 {
		return first, len(lines)
	}
	return 0, 0
}

func headingAnchor(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsLetter(r), unicode.IsNumber(r), r == '-', r == '_':
			return unicode.ToLower(r)
		case r == ' ':
			return '-'
		default:
			return -1
		}
	}, strings.TrimSpace(strings.TrimRight(text, "#")))
}
