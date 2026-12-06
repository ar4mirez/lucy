package bench_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/bench"
)

// The oracle is docs/tech/bench.md's format (LUCY-VAL-008): versioned JSON Lines read through an
// allowlist, a case line before its catches, every field named and bounded, and no value that looks
// like a credential; one refused line refuses the whole file, naming the line.

var (
	base = strings.Repeat("a", 40)
	head = strings.Repeat("b", 40)
)

func caseLine(id string) string {
	return `{"v":1,"type":"case","org":"acme","case":"` + id + `","class":"bugfix","runway":"web","base":"` + base + `","head":"` + head + `"}`
}

const catchLine = `{"v":1,"type":"catch","case":"pr-12","file":"internal/auth/login.go","line":42,"severity":"error","title":"nil deref on a failed login","blocking":true}`

func TestParse(t *testing.T) {
	file := strings.Join([]string{caseLine("pr-12"), catchLine,
		`{"v":1,"type":"catch","case":"pr-12","file":"README.md","severity":"info","title":"typo","blocking":false}`,
		"", strings.TrimSuffix(caseLine("pr-13"), "}") + `,"goal":"Fix failed login","acceptance":"Return an error.\nKeep the session open."}`}, "\n")
	cs, err := bench.Parse(strings.NewReader(file))
	if err != nil || len(cs) != 2 || len(cs[0].Catches) != 2 || len(cs[0].Blocking()) != 1 || cs[0].Catches[1].Line != 0 || len(cs[1].Catches) != 0 {
		t.Fatalf("%+v %v", cs, err)
	}
	if b := cs[0].Blocking()[0]; b.File != "internal/auth/login.go" || b.Line != 42 {
		t.Fatalf("blocking %+v", b)
	}
	if cs[0].Catches[0].Kind != "" {
		t.Fatalf("omitted kind: %+v", cs[0].Catches[0])
	}
	if cs[0].Goal != "" || cs[0].Acceptance != "" || cs[1].Goal != "Fix failed login" || cs[1].Acceptance != "Return an error.\nKeep the session open." {
		t.Fatalf("task text %+v", cs)
	}
}

func TestParseCatchKinds(t *testing.T) {
	for _, kind := range []string{bench.Correctness, bench.Judgment} {
		file := caseLine("pr-12") + "\n" + strings.TrimSuffix(catchLine, "}") + `,"kind":"` + kind + `"}`
		cs, err := bench.Parse(strings.NewReader(file))
		if err != nil || len(cs) != 1 || len(cs[0].Catches) != 1 || cs[0].Catches[0].Kind != kind {
			t.Fatalf("parse %s: %+v, err %v", kind, cs, err)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	token := "gh" + "p_" + strings.Repeat("Ab12", 9) // built at run time, so no scanner takes it for a leak
	for name, file := range map[string]string{
		"an unknown field":         strings.Replace(caseLine("pr-12"), `"v":1,`, `"v":1,"diff":"x",`, 1),
		"another version":          strings.Replace(caseLine("pr-12"), `"v":1`, `"v":2`, 1),
		"a case twice":             caseLine("pr-12") + "\n" + caseLine("pr-12"),
		"a catch before its case":  catchLine + "\n" + caseLine("pr-12"),
		"a short commit":           strings.Replace(caseLine("pr-12"), base, "abc1234", 1),
		"base is head":             strings.Replace(caseLine("pr-12"), base, head, 1),
		"a path outside":           caseLine("pr-12") + "\n" + strings.Replace(catchLine, "internal/auth/login.go", "../etc/passwd", 1),
		"an absolute path":         caseLine("pr-12") + "\n" + strings.Replace(catchLine, "internal/auth/login.go", "/etc/passwd", 1),
		"a credential":             caseLine("pr-12") + "\n" + strings.Replace(catchLine, "nil deref on a failed login", "token "+token, 1),
		"a credential in the goal": strings.TrimSuffix(caseLine("pr-12"), "}") + `,"goal":"token ` + token + `"}`,
		"a long goal":              strings.TrimSuffix(caseLine("pr-12"), "}") + `,"goal":"` + strings.Repeat("é", 801) + `"}`,
		"a long acceptance":        strings.TrimSuffix(caseLine("pr-12"), "}") + `,"acceptance":"` + strings.Repeat("x", 1601) + `"}`,
		"acceptance is a number":   strings.TrimSuffix(caseLine("pr-12"), "}") + `,"acceptance":1}`,
		"a catch with a goal":      caseLine("pr-12") + "\n" + strings.TrimSuffix(catchLine, "}") + `,"goal":"Fix login"}`,
		"an unknown catch kind":    caseLine("pr-12") + "\n" + strings.TrimSuffix(catchLine, "}") + `,"kind":"other"}`,
		"an empty catch kind":      caseLine("pr-12") + "\n" + strings.TrimSuffix(catchLine, "}") + `,"kind":""}`,
		"a null catch kind":        caseLine("pr-12") + "\n" + strings.TrimSuffix(catchLine, "}") + `,"kind":null}`,
		"no blocking field":        caseLine("pr-12") + "\n" + strings.Replace(catchLine, `,"blocking":true`, "", 1),
		"a negative line":          caseLine("pr-12") + "\n" + strings.Replace(catchLine, `"line":42`, `"line":-1`, 1),
		"not JSON":                 "case pr-12",
	} {
		_, err := bench.Parse(strings.NewReader(file))
		if !errors.Is(err, bench.ErrRefused) || !strings.HasPrefix(err.Error(), "line ") {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), token) {
			t.Errorf("%s: the refusal echoes the credential", name)
		}
	}
	var many []string
	many = append(many, caseLine("pr-12"))
	for range bench.MaxCatches + 1 {
		many = append(many, catchLine)
	}
	if _, err := bench.Parse(strings.NewReader(strings.Join(many, "\n"))); !errors.Is(err, bench.ErrRefused) {
		t.Fatalf("too many catches: %v", err)
	}
}

func TestAdjudicationFormat(t *testing.T) {
	catch := strings.TrimSuffix(catchLine, "}") + `,"key":"issue","anchors":[{"file":"internal/server/runner.go","line":45,"end_line":48}]}`
	pair := `{"v":1,"type":"adjudication","case":"pr-12","head":"` + head + `","catch_key":"issue","review_seq":42,"finding":1,"verdict":"same-issue","reason":"Same contract and failure."}`
	file := caseLine("pr-12") + "\n" + catch + "\n" + pair
	cases, err := bench.Parse(strings.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	k := cases[0].Catches[0]
	if k.File != "internal/auth/login.go" || k.Line != 42 || k.Anchors[0].EndLine != 48 || cases[0].Adjudications[0].ReviewSeq != 42 {
		t.Fatalf("native location or scoring evidence lost: %+v", cases)
	}
	for name, bad := range map[string]string{
		"duplicate catch key":  file + "\n" + catch,
		"duplicate pair":       file + "\n" + strings.Replace(pair, "same-issue", "different-issue", 1),
		"unknown catch key":    strings.Replace(file, `"catch_key":"issue"`, `"catch_key":"other"`, 1),
		"wrong reviewed head":  strings.Replace(file, pair, strings.Replace(pair, head, base, 1), 1),
		"missing review event": strings.Replace(file, `"review_seq":42,`, "", 1),
		"zero finding ordinal": strings.Replace(file, `"finding":1`, `"finding":0`, 1),
		"empty reason":         strings.Replace(file, "Same contract and failure.", " ", 1),
		"unknown verdict":      strings.Replace(file, "same-issue", "maybe", 1),
		"outside repo":         strings.Replace(file, "internal/server/runner.go", "../runner.go", 1),
		"reversed range":       strings.Replace(file, `"end_line":48`, `"end_line":44`, 1),
		"zero anchor line":     strings.Replace(file, `"line":45`, `"line":0`, 1),
		"unknown anchor field": strings.Replace(file, `"end_line":48`, `"length":48`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := bench.Parse(strings.NewReader(bad)); !errors.Is(err, bench.ErrRefused) {
				t.Fatalf("got %v, want a refusal", err)
			}
		})
	}
}
