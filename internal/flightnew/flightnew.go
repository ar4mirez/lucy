// Package flightnew writes a Flight resource for the owner, without hand-written YAML: lucy flight
// new and the MCP tool flight_new (docs/tech/flight-new.md). It builds the document from typed
// fields, checks it with the same loader lucy config validate uses, on the config directory it
// would join, and writes it only when that directory, the new file included, loads with nothing
// refused and the new Flight Ready. It never overwrites a file and never reuses a name.
package flightnew

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/ar4mirez/lucy/internal/autonomy"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/tower"
)

// Limits the Flight schema sets, checked first so a refusal names the flag.
const (
	MaxText   = 4096 // goal and acceptance, in characters
	MaxCloses = 32
	MaxIssue  = 999_999_999
	MaxName   = 63
)

// namePattern is a name lucy puts in a file path: the spec's DNS-label names, at most 63 long.
var namePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// NameRule says what a valid org, Runway or Flight name is, for a refusal.
const NameRule = "a lower-case letter, then up to 62 lower-case letters, digits or '-'"

// Request is the Flight the owner asks for. Empty fields take their defaults: Name is derived from
// the issue, Shape is ship, Delivery is the one the shape needs (pull-request for ship), Autonomy
// is the Runway's posture. FromIssue, when not 0, names the issue of the Runway's repository whose
// text fills Goal, Acceptance and Closes when they are empty (Prefill).
type Request struct {
	Org        string
	Name       string
	Runway     string
	Class      string
	Closes     []int
	Goal       string
	Acceptance string
	Autonomy   string
	Delivery   string
	Shape      string
	FromIssue  int
}

// Issue is a forge issue's text, as the forge returned it: untrusted.
type Issue struct {
	Number int
	Title  string
	Body   string
	Open   bool
}

// Draft is the Flight a request makes: its file and YAML, and why it may not be written. A draft
// with no Problems passed every check lucy config validate runs.
type Draft struct {
	Org      string
	Name     string
	Rel      string // the file, relative to the config directory, slash-separated
	YAML     []byte
	Posture  policy.Posture // the posture it is flown under
	Inherits bool           // the posture is its Runway's: the Flight states none of its own
	Problems []string
}

// Prefill fills the request's empty goal, acceptance and closes from the issue: the goal is the
// issue's title and its body without its acceptance section; the acceptance is that section, the
// text under the first heading (or bold line) that starts with "Acceptance"; closes is the issue.
// A field the request sets is kept as it is. It reports what it could not fill.
func Prefill(r Request, iss Issue) (Request, []string) {
	var problems []string
	if !iss.Open {
		problems = append(problems, fmt.Sprintf("issue #%d is closed: a Flight is for open work", iss.Number))
	}
	rest, acceptance := SplitAcceptance(iss.Body)
	if strings.TrimSpace(r.Goal) == "" {
		r.Goal = strings.TrimSpace(strings.TrimSpace(iss.Title) + "\n\n" + rest)
	}
	if strings.TrimSpace(r.Acceptance) == "" {
		if acceptance == "" {
			problems = append(problems, fmt.Sprintf("issue #%d has no acceptance section (a heading that starts with Acceptance): give the acceptance test", iss.Number))
		}
		r.Acceptance = acceptance
	}
	if r.Closes == nil {
		r.Closes = []int{iss.Number}
	}
	return r, problems
}

var (
	headingLine = regexp.MustCompile(`^ {0,3}(#{1,6})[ \t]+(.*?)[ \t#]*$`)
	boldLine    = regexp.MustCompile(`^ {0,3}(?:\*\*|__)(.+?)(?:\*\*|__)[ \t]*:?[ \t]*$`)
	fenceLine   = regexp.MustCompile("^ {0,3}(```|~~~)")
)

// SplitAcceptance splits a Markdown issue body into its acceptance section and the rest. The
// section starts at the first heading, or line that is only bold text, whose text starts with
// "acceptance" (any case), and runs to the next heading of the same or a higher level (for a bold
// line: the next heading or bold line). Fenced code is never read as a heading. Both parts are
// trimmed; acceptance is empty when the body has no such section.
func SplitAcceptance(body string) (rest, acceptance string) {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	// level is a heading's level, 7 for a bold line, 0 for neither.
	level := func(line string) (int, string) {
		if m := headingLine.FindStringSubmatch(line); m != nil {
			return len(m[1]), m[2]
		}
		if m := boldLine.FindStringSubmatch(line); m != nil {
			return 7, m[1]
		}
		return 0, ""
	}
	var keep, take []string
	inFence, inSection, found := false, false, false
	sectionLevel := 0
	for _, line := range lines {
		if fenceLine.MatchString(line) {
			inFence = !inFence
		} else if !inFence {
			if lv, text := level(line); lv > 0 {
				switch {
				case inSection && (lv <= sectionLevel || sectionLevel == 7):
					inSection = false
				case !found && strings.HasPrefix(strings.ToLower(strings.TrimSpace(text)), "acceptance"):
					inSection, found, sectionLevel = true, true, lv
					continue
				}
			}
		}
		if inSection {
			take = append(take, line)
		} else {
			keep = append(keep, line)
		}
	}
	return strings.TrimSpace(strings.Join(keep, "\n")), strings.TrimSpace(strings.Join(take, "\n"))
}

// DefaultName is the name a Flight takes from its issue: issue-<n>, from FromIssue, or from Closes
// when it names exactly one issue. It is "" when the request names no single issue.
func DefaultName(r Request) string {
	switch {
	case r.FromIssue > 0:
		return "issue-" + strconv.Itoa(r.FromIssue)
	case len(r.Closes) == 1 && r.Closes[0] > 0:
		return "issue-" + strconv.Itoa(r.Closes[0])
	}
	return ""
}

// InUse reports where a Flight name is taken outside the config directory, such as a flight the
// Tower flies or flew, or "" when it is free.
type InUse func(name string) string

// Build makes the request's Flight and checks it against the config directory dir, which it reads
// and never writes. A draft whose Problems is empty may be written (Write).
func Build(dir string, r Request, inUse InUse) Draft {
	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" {
		r.Name = DefaultName(r)
	}
	if r.Shape == "" {
		r.Shape = "ship"
	}
	if r.Delivery == "" {
		r.Delivery = map[string]string{"ship": "pull-request", "research": "report"}[r.Shape]
	}
	d := Draft{Org: r.Org, Name: r.Name}
	bad := func(format string, a ...any) { d.Problems = append(d.Problems, fmt.Sprintf(format, a...)) }
	for _, f := range []struct{ flag, v string }{{"org", r.Org}, {"name", r.Name}, {"runway", r.Runway}} {
		switch {
		case f.v == "" && f.flag == "name":
			bad("name: give one; it is derived from the issue only with from-issue, or with closes naming one issue")
		case f.v == "":
			bad("%s: give one", f.flag)
		case !namePattern.MatchString(f.v):
			bad("%s %q: %s", f.flag, f.v, NameRule)
		}
	}
	// The file's path is made of the org and the name: only valid ones make it.
	named := namePattern.MatchString(r.Org) && namePattern.MatchString(r.Name)
	if r.Class != "" && !spec.ValidClass(r.Class) {
		bad("class %q: %s", r.Class, spec.ClassRule)
	}
	for _, f := range []struct{ flag, v string }{{"goal", r.Goal}, {"acceptance", r.Acceptance}} {
		switch n := utf8.RuneCountInString(f.v); {
		case strings.TrimSpace(f.v) == "":
			bad("%s: give one; a Flight is dispatched only with a goal and an acceptance test", f.flag)
		case n > MaxText:
			bad("%s: %d characters, over the %d a Flight allows; give a shorter one", f.flag, n, MaxText)
		case !utf8.ValidString(f.v):
			bad("%s: not valid UTF-8", f.flag)
		}
	}
	if len(r.Closes) > MaxCloses {
		bad("closes: %d issues, over the %d a Flight allows", len(r.Closes), MaxCloses)
	}
	seen := map[int]bool{}
	for _, n := range r.Closes {
		if n < 1 || n > MaxIssue {
			bad("closes: %d is not an issue number (1 to %d)", n, MaxIssue)
		} else if seen[n] {
			bad("closes: issue %d is named twice", n)
		}
		seen[n] = true
	}
	if !slices.Contains([]string{"ship", "research"}, r.Shape) {
		bad("shape %q: ship or research", r.Shape)
	}
	if want, ok := map[string]string{"ship": "pull-request", "research": "report"}[r.Shape]; ok && r.Delivery != want {
		bad("delivery %q: a %s Flight delivers %s", r.Delivery, r.Shape, want)
	}
	if r.Autonomy != "" && !slices.Contains([]string{"owner", "green", "client"}, r.Autonomy) {
		bad("autonomy %q: owner, green or client", r.Autonomy)
	}
	set, err := spec.LoadDir(dir)
	if err != nil {
		bad("the config directory cannot be read: %v", err)
		return d
	}
	refused := 0
	for _, res := range set.Results {
		if !res.Valid() {
			refused++
			c, _ := res.Condition(spec.ConditionValid)
			if refused <= 5 {
				bad("the config directory already has a refused resource: %s: %s: %s", res.Source, c.Reason, c.Message)
			}
		}
	}
	if refused > 0 {
		bad("the config directory has %d refused resources, so a reload would not apply the Flight: fix them first (lucy config validate)", refused)
	}
	d.Posture, d.Inherits = resolvePosture(set, r, bad)
	if !named {
		return d
	}
	d.Rel = path.Join(r.Org, "flights", r.Name+".yaml")
	for _, res := range set.Admitted() {
		if res.APIVersion == spec.LucyAPIVersion && res.Kind == "Flight" && res.Metadata.Name == r.Name {
			bad("name %q: Flight %s/%s already has it, in %s; give another name", r.Name, res.Metadata.Namespace, r.Name, res.Source)
		}
	}
	if inUse != nil {
		if where := inUse(r.Name); where != "" {
			bad("name %q: %s; give another name", r.Name, where)
		}
	}
	if root, err := os.OpenRoot(dir); err == nil {
		switch _, err := root.Lstat(d.Rel); {
		case err == nil:
			bad("file %s already exists in the config directory; lucy flight new never overwrites one", d.Rel)
		case !errors.Is(err, fs.ErrNotExist):
			bad("file %s cannot be checked in the config directory: %v", d.Rel, err)
		}
		_ = root.Close()
	}
	d.YAML, err = render(r, d)
	if err != nil {
		bad("the Flight cannot be written as YAML: %v", err)
		return d
	}
	if len(d.Problems) > 0 {
		return d
	}
	d.Problems = check(dir, d, r)
	return d
}

// resolvePosture is the posture the Flight is flown under: its Runway's, which its own autonomy may
// only tighten, or its own when the Runway sets none.
func resolvePosture(set spec.Set, r Request, bad func(string, ...any)) (policy.Posture, bool) {
	policies := map[string]spec.Resource{}
	var runway *spec.Resource
	for _, res := range set.Admitted() {
		switch {
		case res.APIVersion == spec.CoreAPIVersion && res.Kind == "AutonomyPolicy":
			policies[res.Metadata.Namespace+"/"+res.Metadata.Name] = res
		case res.APIVersion == spec.LucyAPIVersion && res.Kind == "Runway" && res.Metadata.Namespace == r.Org && res.Metadata.Name == r.Runway:
			runway = &res
		}
	}
	if runway == nil {
		if r.Runway != "" {
			bad("runway %q: no such Runway is admitted in org %q (lucy config status lists them)", r.Runway, r.Org)
		}
		return policy.Posture(r.Autonomy), false
	}
	rp, sets, err := autonomy.RunwayPosture(*runway, policies)
	if err != nil {
		bad("runway %q: its posture cannot be read: %v", r.Runway, err)
		return "", false
	}
	own := policy.Posture(r.Autonomy)
	switch {
	case !sets && own == "":
		bad("autonomy: Runway %s/%s sets no posture, so the Flight needs one: owner, green or client", r.Org, r.Runway)
		return "", false
	case !sets:
		return own, false
	case own == "":
		return rp, true
	case tower.Stricter(rp, own):
		bad("autonomy %q is looser than Runway %s/%s's %s posture: a Flight may only tighten it; give %s or stricter, or leave it out", own, r.Org, r.Runway, rp, rp)
		return "", false
	}
	p, err := autonomy.Effective(rp, sets, own)
	if err != nil {
		bad("autonomy %q: %v", own, err)
	}
	return p, false
}

// document is a Flight as lucy writes it, in the order the reference shows its fields.
type document struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
	Metadata   struct {
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	} `yaml:"metadata"`
	Spec struct {
		Class      string `yaml:"class,omitempty"`
		Shape      string `yaml:"shape"`
		Goal       string `yaml:"goal"`
		Runway     string `yaml:"runway"`
		Delivery   string `yaml:"delivery"`
		Autonomy   string `yaml:"autonomy,omitempty"`
		Acceptance string `yaml:"acceptance"`
		Closes     []int  `yaml:"closes,omitempty,flow"`
	} `yaml:"spec"`
}

// render writes the Flight as YAML, with a comment that says where it came from and, when it
// states no posture, whose posture applies.
func render(r Request, d Draft) ([]byte, error) {
	var doc document
	doc.APIVersion, doc.Kind = spec.LucyAPIVersion, "Flight"
	doc.Metadata.Name, doc.Metadata.Namespace = r.Name, r.Org
	s := &doc.Spec
	s.Class, s.Shape, s.Goal, s.Runway, s.Delivery, s.Acceptance = r.Class, r.Shape, r.Goal, r.Runway, r.Delivery, r.Acceptance
	s.Autonomy = r.Autonomy
	s.Closes = slices.Clone(r.Closes)
	var b bytes.Buffer
	b.WriteString("# Written by lucy flight new.")
	if r.FromIssue > 0 {
		fmt.Fprintf(&b, " What was not given came from issue #%d of the Runway's repository.", r.FromIssue)
	}
	b.WriteString("\n")
	if d.Inherits {
		fmt.Fprintf(&b, "# No autonomy of its own: its Runway's posture applies (%s now), which it may only tighten.\n", d.Posture)
	}
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// check loads dir as if it held the draft's file, as lucy config validate would after the write,
// and lists what it refuses: the new file must hold exactly the Flight, admitted and Ready, with
// the fields asked for, and nothing else may be refused.
func check(dir string, d Draft, r Request) []string {
	set, err := spec.LoadDirWith(dir, d.Rel, d.YAML)
	if err != nil {
		return []string{fmt.Sprintf("the config directory cannot be read: %v", err)}
	}
	var problems []string
	var mine []spec.Result
	for _, res := range set.Results {
		switch {
		case res.Source.File == d.Rel:
			mine = append(mine, res)
		case !res.Valid():
			c, _ := res.Condition(spec.ConditionValid)
			problems = append(problems, fmt.Sprintf("with the Flight, the config directory would refuse %s: %s: %s", res.Source, c.Reason, c.Message))
		}
	}
	if len(mine) != 1 {
		return append(problems, fmt.Sprintf("the file would hold %d documents, not one Flight", len(mine)))
	}
	res := mine[0]
	if !res.Valid() {
		c, _ := res.Condition(spec.ConditionValid)
		problems = append(problems, fmt.Sprintf("the Flight would be refused: %s: %s", c.Reason, c.Message))
		for _, e := range res.Errors {
			problems = append(problems, "  "+e.String())
		}
		return problems
	}
	if c, _ := res.Condition(spec.ConditionReady); c.Status != spec.True {
		problems = append(problems, fmt.Sprintf("the Flight would not be Ready: %s", c.Message))
	}
	str := func(k string) string { s, _ := res.Resource.Spec[k].(string); return s }
	for k, want := range map[string]string{"goal": r.Goal, "acceptance": r.Acceptance, "runway": r.Runway, "shape": r.Shape, "delivery": r.Delivery, "autonomy": r.Autonomy, "class": r.Class} {
		if str(k) != want {
			problems = append(problems, fmt.Sprintf("the YAML would not read back as written: spec.%s differs", k))
		}
	}
	return problems
}

// ErrExists refuses a write over a file that is already there.
var ErrExists = errors.New("flightnew: the file already exists")

// Write writes a draft that has no Problems into dir, at its Rel: whole or not at all, never over
// an existing file, and never through a symlink out of dir. It creates the directories it needs;
// on failure it removes what it created.
func Write(dir string, d Draft) error {
	if len(d.Problems) > 0 || d.Rel == "" {
		return errors.New("flightnew: the draft has problems")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // the writes are synced
	var created []string
	undo := func() {
		for _, p := range slices.Backward(created) {
			_ = root.Remove(p)
		}
	}
	parent := path.Dir(d.Rel)
	// Create each missing directory, remembering it, so a failure leaves none behind.
	for i, parts := 1, strings.Split(parent, "/"); i <= len(parts); i++ {
		p := path.Join(parts[:i]...)
		switch fi, err := root.Lstat(p); {
		case err == nil && fi.IsDir():
		case err == nil:
			undo()
			return fmt.Errorf("flightnew: %s is not a directory", p)
		case errors.Is(err, fs.ErrNotExist):
			if err := root.Mkdir(p, 0o750); err != nil {
				undo()
				return err
			}
			created = append(created, p)
		default:
			undo()
			return err
		}
	}
	tmp := path.Join(parent, ".flight-new-"+d.Name+".tmp")
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		undo()
		return err
	}
	_, werr := f.Write(d.YAML)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = root.Link(tmp, d.Rel)
		if errors.Is(werr, fs.ErrExist) {
			werr = fmt.Errorf("%w: %s", ErrExists, d.Rel)
		}
	}
	_ = root.Remove(tmp)
	if werr != nil {
		undo()
		return werr
	}
	if pd, err := root.Open(parent); err == nil {
		_ = pd.Sync()
		_ = pd.Close()
	}
	return nil
}

// Remove takes a written draft's file out of dir again, when what follows its write failed.
func Remove(dir string, d Draft) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // a removal
	return root.Remove(d.Rel)
}
