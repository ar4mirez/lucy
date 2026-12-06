// Package bench is lucy's validation benchmark (LUCY-VAL-008): past pull requests, with the
// blocking catches no-mistakes made on them, imported from an offline file lucy never fetches,
// replayed through lucy's own pipeline, and matched per task class before lucy takes a class over.
// lucy reads no live state for it: it never pushes, opens a pull request, writes to a remote or
// touches a repository's working copies, and it reads commits only from its own bare clone of the
// Runway's repository. The file is the owner's to produce; its format is docs/tech/bench.md.
//
// The format is versioned JSON Lines read through an allowlist, as shadow mode's: every field is
// named and bounded, anything else is refused, and so is any value that looks like a credential.
package bench

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/ar4mirez/lucy/internal/shadow"
)

// Version is the format version this lucy reads.
const Version = 1

// Limits.
const (
	MaxFileBytes     = 8 << 20  // one import file
	MaxLineBytes     = 4 << 10  // one line
	MaxCaseBytes     = 60 << 10 // encoded case, leaving room for the 64 KiB RPC envelope
	MaxCases         = 1000     // cases in one file
	MaxCatches       = 50       // catches of one case
	MaxAnchors       = 4        // verified sites of one catch
	MaxAdjudications = 100      // findings paired with catches of one case
	MaxReason        = 240      // bytes of an adjudication's reason
	MaxTitle         = 200      // bytes of a catch's title
	MaxPath          = 512      // bytes of a catch's file
	MaxTaskText      = 1600     // bytes each of the goal and acceptance criteria
)

// Case is one past pull request: where it is, its commits, and what no-mistakes caught on it.
type Case struct {
	Org           string         `json:"org"`
	ID            string         `json:"case"`
	Class         string         `json:"class"`
	Runway        string         `json:"runway"`
	Base          string         `json:"base"` // the commit the pull request was based on
	Head          string         `json:"head"` // its head commit
	Catches       []Catch        `json:"catches"`
	Goal          string         `json:"goal,omitempty"`
	Acceptance    string         `json:"acceptance,omitempty"`
	Adjudications []Adjudication `json:"adjudications,omitempty"`
}

// Catch is one finding no-mistakes made on a case, and whether it blocked.
type Catch struct {
	File     string `json:"file"`
	Line     int    `json:"line"` // 0 when it names no line
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Blocking bool   `json:"blocking"`
	// Check marks a catch no-mistakes made by running the code (a failing build, test or lint),
	// not by reading it: lucy can measure it only by running the Runway's check stages on the
	// case, which a bench run does not do yet, so a blocking one counts as missed.
	Check bool   `json:"check,omitempty"`
	Kind  string `json:"kind,omitempty"` // empty means Correctness
	Key   string `json:"key,omitempty"`  // stable issue key within the case
	// Anchors are the verified primary site and any alternates, in order. When supplied, File
	// and Line retain the native location as provenance, and Anchors replace it for lookup.
	Anchors []Anchor `json:"anchors,omitempty"`
}

// Anchor is a verified site on the reviewed head. EndLine is inclusive, or zero for a single line.
type Anchor struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	EndLine int    `json:"end_line,omitempty"`
}

// Adjudication compares one baseline issue with one finding on a specific recorded review.
// Finding is the one-based ordinal in that review.completed event's findings array.
type Adjudication struct {
	Head      string `json:"head"`
	CatchKey  string `json:"catch_key"`
	ReviewSeq int64  `json:"review_seq"`
	Finding   int    `json:"finding"`
	Verdict   string `json:"verdict"`
	Reason    string `json:"reason"`
}

const (
	SameIssue      = "same-issue"
	DifferentIssue = "different-issue"
)

// The kinds of baseline catches.
const (
	Correctness = "correctness"
	Judgment    = "judgment"
)

// Blocking returns the catches that blocked.
func (c Case) Blocking() []Catch {
	var out []Catch
	for _, k := range c.Catches {
		if k.Blocking {
			out = append(out, k)
		}
	}
	return out
}

var (
	idRE       = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	nameRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	orgRE      = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	commitRE   = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	severityRE = regexp.MustCompile(`^[a-z]{1,16}$`)
)

// ErrRefused wraps every reason a file, a line or a case is refused.
var ErrRefused = errors.New("bench: refused")

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrRefused, fmt.Sprintf(format, args...))
}

// line is one line of the file, as the allowlist reads it.
type line struct {
	V          *int     `json:"v"`
	Type       string   `json:"type"`
	Org        *string  `json:"org"`
	Case       *string  `json:"case"`
	Class      *string  `json:"class"`
	Runway     *string  `json:"runway"`
	Base       *string  `json:"base"`
	Head       *string  `json:"head"`
	Goal       *string  `json:"goal"`
	Acceptance *string  `json:"acceptance"`
	File       *string  `json:"file"`
	Line       *int     `json:"line"`
	Severity   *string  `json:"severity"`
	Title      *string  `json:"title"`
	Blocking   *bool    `json:"blocking"`
	Check      *bool    `json:"check"`
	Kind       *string  `json:"kind"`
	Key        string   `json:"key"`
	Anchors    []Anchor `json:"anchors"`
	CatchKey   string   `json:"catch_key"`
	ReviewSeq  int64    `json:"review_seq"`
	Finding    int      `json:"finding"`
	Verdict    string   `json:"verdict"`
	Reason     string   `json:"reason"`
}

// fields each line type may carry; any other field is refused.
var fields = map[string][]string{
	"case":         {"v", "type", "org", "case", "class", "runway", "base", "head", "goal", "acceptance"},
	"catch":        {"v", "type", "case", "file", "line", "severity", "title", "blocking", "check", "kind", "key", "anchors"},
	"adjudication": {"v", "type", "case", "head", "catch_key", "review_seq", "finding", "verdict", "reason"},
}

// Parse reads an import file: a case line before its catches, every line a JSON object of version
// 1. It refuses the whole file, naming the line, if any line is refused or any case is invalid.
func Parse(r io.Reader) ([]Case, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxFileBytes {
		return nil, refuse("the file is over %d bytes", MaxFileBytes)
	}
	var cases []Case
	var caseLines []int
	index := map[string]int{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, MaxLineBytes), MaxLineBytes)
	n := 0
	for sc.Scan() {
		n++
		raw := bytes.TrimSpace(sc.Bytes())
		if len(raw) == 0 {
			continue
		}
		l, err := readLine(raw)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		switch l.Type {
		case "case":
			c := Case{Org: *l.Org, ID: *l.Case, Class: *l.Class, Runway: *l.Runway, Base: *l.Base, Head: *l.Head}
			if l.Goal != nil {
				c.Goal = *l.Goal
			}
			if l.Acceptance != nil {
				c.Acceptance = *l.Acceptance
			}
			if _, dup := index[c.ID]; dup {
				return nil, fmt.Errorf("line %d: %w", n, refuse("case %q appears twice", c.ID))
			}
			if len(cases) == MaxCases {
				return nil, fmt.Errorf("line %d: %w", n, refuse("more than %d cases", MaxCases))
			}
			index[c.ID] = len(cases)
			cases = append(cases, c)
			caseLines = append(caseLines, n)
		case "catch":
			i, ok := index[*l.Case]
			if !ok {
				return nil, fmt.Errorf("line %d: %w", n, refuse("a catch of case %q before its case line", *l.Case))
			}
			k := Catch{File: *l.File, Severity: *l.Severity, Title: *l.Title, Blocking: *l.Blocking, Key: l.Key, Anchors: l.Anchors}
			if l.Line != nil {
				k.Line = *l.Line
			}
			if l.Check != nil {
				k.Check = *l.Check
			}
			if l.Kind != nil {
				k.Kind = *l.Kind
			}
			if err := validCatch(k); err != nil {
				return nil, fmt.Errorf("line %d: %w", n, err)
			}
			if len(cases[i].Catches) == MaxCatches {
				return nil, fmt.Errorf("line %d: %w", n, refuse("case %q has more than %d catches", *l.Case, MaxCatches))
			}
			cases[i].Catches = append(cases[i].Catches, k)
		case "adjudication":
			i, ok := index[*l.Case]
			if !ok {
				return nil, fmt.Errorf("line %d: %w", n, refuse("an adjudication of case %q before its case line", *l.Case))
			}
			if len(cases[i].Adjudications) == MaxAdjudications {
				return nil, fmt.Errorf("line %d: %w", n, refuse("case %q has more than %d adjudications", *l.Case, MaxAdjudications))
			}
			cases[i].Adjudications = append(cases[i].Adjudications, Adjudication{
				Head: *l.Head, CatchKey: l.CatchKey, ReviewSeq: l.ReviewSeq, Finding: l.Finding, Verdict: l.Verdict, Reason: l.Reason,
			})
		}
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return nil, fmt.Errorf("line %d: %w", n+1, refuse("a line is over %d bytes", MaxLineBytes))
		}
		return nil, err
	}
	for i, c := range cases {
		if err := Validate(c); err != nil {
			return nil, fmt.Errorf("line %d: case %q: %w", caseLines[i], c.ID, err)
		}
	}
	return cases, nil
}

// readLine decodes one line through the allowlist.
func readLine(raw []byte) (line, error) {
	if !utf8.Valid(raw) {
		return line{}, refuse("not UTF-8")
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return line{}, refuse("not a JSON object")
	}
	var l line
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		return line{}, refuse("a field is unknown or of the wrong type")
	}
	if l.V == nil || *l.V != Version {
		return line{}, refuse("v must be %d", Version)
	}
	allowed, ok := fields[l.Type]
	if !ok {
		return line{}, refuse("type must be case, catch or adjudication")
	}
	for k := range keys {
		if !slices.Contains(allowed, k) {
			return line{}, refuse("a %s line has no field %q", l.Type, k)
		}
	}
	switch l.Type {
	case "case":
		for _, p := range []*string{l.Org, l.Case, l.Class, l.Runway, l.Base, l.Head} {
			if p == nil {
				return line{}, refuse("a case line needs org, case, class, runway, base and head")
			}
		}
	case "catch":
		if l.Case == nil || l.File == nil || l.Severity == nil || l.Title == nil || l.Blocking == nil {
			return line{}, refuse("a catch line needs case, file, severity, title and blocking")
		}
		if keys["kind"] != nil && (l.Kind == nil || *l.Kind == "") {
			return line{}, refuse("kind: correctness or judgment")
		}
	case "adjudication":
		if l.Case == nil || l.Head == nil {
			return line{}, refuse("an adjudication line needs case and head")
		}
	}
	return l, nil
}

// Validate checks a case as an import accepts it: its names, commits, catches and bounds, and that
// no value looks like a credential. The daemon checks every case again, whatever a client checked.
func Validate(c Case) error {
	switch {
	case !orgRE.MatchString(c.Org):
		return refuse("org %q is not an org name", c.Org)
	case !idRE.MatchString(c.ID):
		return refuse("case %q: lower-case letters, digits, '.', '_' and '-', at most 64", c.ID)
	case !nameRE.MatchString(c.Class):
		return refuse("class %q: lower-case letters, digits and '-', at most 32", c.Class)
	case !nameRE.MatchString(c.Runway):
		return refuse("runway %q is not a Runway name", c.Runway)
	case !commitRE.MatchString(c.Base) || !commitRE.MatchString(c.Head):
		return refuse("base and head are full commit ids: 40 or 64 lower-case hex digits")
	case c.Base == c.Head:
		return refuse("base and head are the same commit")
	case len(c.Catches) > MaxCatches:
		return refuse("at most %d catches", MaxCatches)
	case len(c.Adjudications) > MaxAdjudications:
		return refuse("at most %d adjudications", MaxAdjudications)
	}
	for _, field := range []struct{ name, text string }{{"goal", c.Goal}, {"acceptance", c.Acceptance}} {
		if len(field.text) > MaxTaskText || !utf8.ValidString(field.text) {
			return refuse("%s: at most %d bytes of UTF-8", field.name, MaxTaskText)
		}
		if shadow.LooksLikeCredential(field.text) {
			return refuse("%s holds what looks like a credential", field.name)
		}
	}
	keys := make(map[string]bool)
	for i, k := range c.Catches {
		if err := validCatch(k); err != nil {
			return fmt.Errorf("catch %d: %w", i+1, err)
		}
		if k.Key != "" {
			if keys[k.Key] {
				return refuse("catch %d: duplicate key %q", i+1, k.Key)
			}
			keys[k.Key] = true
		}
	}
	if err := validateAdjudications(c, keys); err != nil {
		return err
	}
	encoded, _ := json.Marshal(c) // a Case always marshals
	if len(encoded) > MaxCaseBytes {
		return refuse("the encoded case is over %d bytes", MaxCaseBytes)
	}
	return nil
}

func validCatch(k Catch) error {
	switch {
	case !validPath(k.File):
		return refuse("file: a clean relative path in the repository, at most %d bytes", MaxPath)
	case k.Line < 0 || k.Line > maxLineNumber:
		return refuse("line: 0 (none) or a line number")
	case !severityRE.MatchString(k.Severity):
		return refuse("severity: lower-case letters, at most 16")
	case k.Kind != "" && k.Kind != Correctness && k.Kind != Judgment:
		return refuse("kind: correctness or judgment")
	case k.Title == "" || len(k.Title) > MaxTitle || !utf8.ValidString(k.Title):
		return refuse("title: 1 to %d bytes of UTF-8", MaxTitle)
	case shadow.LooksLikeCredential(k.Title) || shadow.LooksLikeCredential(k.File):
		return refuse("a catch holds what looks like a credential")
	case k.Key != "" && (!idRE.MatchString(k.Key) || shadow.LooksLikeCredential(k.Key)):
		return refuse("key: lower-case letters, digits, '.', '_' and '-', at most 64, without credential-like text")
	case len(k.Anchors) > MaxAnchors:
		return refuse("at most %d verified anchors", MaxAnchors)
	}
	for _, a := range k.Anchors {
		if !validPath(a.File) || shadow.LooksLikeCredential(a.File) {
			return refuse("an anchor needs a clean relative file path without credential-like text")
		}
		if a.Line <= 0 || a.Line > maxLineNumber || a.EndLine != 0 && (a.EndLine < a.Line || a.EndLine > maxLineNumber) {
			return refuse("an anchor needs a positive line and an optional inclusive end_line at or after it")
		}
	}
	return nil
}

const maxLineNumber = 10_000_000

func validPath(file string) bool {
	return file != "" && len(file) <= MaxPath && utf8.ValidString(file) && path.Clean(file) == file && !path.IsAbs(file) &&
		file != ".." && !strings.HasPrefix(file, "../") && !strings.ContainsAny(file, "\x00\n\r")
}

func validateAdjudications(c Case, keys map[string]bool) error {
	type pair struct {
		catchKey  string
		reviewSeq int64
		finding   int
	}
	seen := make(map[pair]bool)
	for i, a := range c.Adjudications {
		k := pair{a.CatchKey, a.ReviewSeq, a.Finding}
		switch {
		case a.Head != c.Head:
			return refuse("adjudication %d: head must equal the case's head", i+1)
		case !keys[a.CatchKey]:
			return refuse("adjudication %d: catch_key must name a catch of the case", i+1)
		case a.ReviewSeq <= 0 || a.Finding <= 0:
			return refuse("adjudication %d: review_seq and finding must be positive", i+1)
		case a.Verdict != SameIssue && a.Verdict != DifferentIssue:
			return refuse("adjudication %d: verdict must be same-issue or different-issue", i+1)
		case strings.TrimSpace(a.Reason) == "" || len(a.Reason) > MaxReason || !utf8.ValidString(a.Reason) ||
			shadow.LooksLikeCredential(a.Reason):
			return refuse("adjudication %d: reason needs 1 to %d bytes of UTF-8 without credential-like text", i+1, MaxReason)
		case seen[k]:
			return refuse("adjudication %d: duplicate catch and finding pair", i+1)
		}
		seen[k] = true
	}
	return nil
}
