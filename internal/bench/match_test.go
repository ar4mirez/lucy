package bench_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/bench"
)

// The oracle is the benchmark's matching rule (LUCY-VAL-008, docs/tech/bench.md): a blocking catch
// is caught by a blocker lucy reported on the same file within 10 lines, or anywhere in the file
// when either names no line; majors and minors never catch; lucy's blockers that catch nothing are
// extras, never misses; a class matches only when every case replayed and every blocking catch was
// caught.

func TestCaught(t *testing.T) {
	k := bench.Catch{File: "a.go", Line: 40, Blocking: true}
	for name, c := range map[string]struct {
		f    bench.Finding
		want bool
	}{
		"same line":          {bench.Finding{Severity: "blocker", File: "a.go", Line: 40}, true},
		"10 lines after":     {bench.Finding{Severity: "blocker", File: "a.go", Line: 50}, true},
		"10 lines before":    {bench.Finding{Severity: "blocker", File: "a.go", Line: 30}, true},
		"11 lines after":     {bench.Finding{Severity: "blocker", File: "a.go", Line: 51}, false},
		"no line":            {bench.Finding{Severity: "blocker", File: "a.go"}, true},
		"another file":       {bench.Finding{Severity: "blocker", File: "b.go", Line: 40}, false},
		"a major":            {bench.Finding{Severity: "major", File: "a.go", Line: 40}, false},
		"a path that starts": {bench.Finding{Severity: "blocker", File: "a.go.bak", Line: 40}, false},
		"a leading ./":       {bench.Finding{Severity: "blocker", File: "./a.go", Line: 40}, true},
		"a diff's b/":        {bench.Finding{Severity: "blocker", File: "b/a.go", Line: 40}, true},
		"a diff's a/":        {bench.Finding{Severity: "blocker", File: "a/a.go", Line: 40}, true},
		"another directory":  {bench.Finding{Severity: "blocker", File: "c/a.go", Line: 40}, false},
		"a parent directory": {bench.Finding{Severity: "blocker", File: "../a.go", Line: 40}, false},
	} {
		if got := bench.Caught(k, c.f); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	if !bench.Caught(bench.Catch{File: "a.go"}, bench.Finding{Severity: "blocker", File: "a.go", Line: 900}) {
		t.Error("a catch with no line is caught anywhere in its file")
	}
	x := bench.Catch{File: "internal/x.go", Line: 40, Blocking: true}
	for _, file := range []string{"./internal/x.go", "b/internal/x.go", "a/internal/x.go", "internal/./x.go"} {
		if !bench.Caught(x, bench.Finding{Severity: "blocker", File: file, Line: 40}) {
			t.Errorf("%s does not catch internal/x.go", file)
		}
	}
	if !bench.Caught(bench.Catch{File: "b/x.go", Line: 1}, bench.Finding{Severity: "blocker", File: "b/x.go", Line: 1}) {
		t.Error("a catch in a directory named b is not caught by its own path")
	}
	if bench.Caught(bench.Catch{File: "x.go", Line: 1}, bench.Finding{Severity: "blocker", File: "b/c/x.go", Line: 1}) {
		t.Error("a diff prefix is removed only when the rest names the catch's file")
	}
}

func replayed(c bench.Case, fs ...bench.Finding) bench.Replayed {
	return bench.Replayed{Case: c.ID, Digest: bench.Digest(c), Engine: bench.Engine, Findings: fs}
}

func TestReport(t *testing.T) {
	mk := func(id, class string, catches ...bench.Catch) bench.Case {
		return bench.Case{Org: "acme", ID: id, Class: class, Runway: "web", Base: base, Head: head, Catches: catches}
	}
	block := func(file string, line int) bench.Catch {
		return bench.Catch{File: file, Line: line, Severity: "error", Title: "t-" + file, Blocking: true}
	}
	fix := mk("c1", "bugfix", block("a.go", 10), bench.Catch{File: "a.go", Line: 90, Severity: "info", Title: "nit"})
	fix2 := mk("c2", "bugfix", block("b.go", 5))
	feat := mk("c3", "feature", block("c.go", 1))
	feat2 := mk("c4", "feature")
	feat3 := mk("c5", "feature", block("d.go", 1))
	replays := map[string]bench.Replayed{
		"acme/c1": replayed(fix, bench.Finding{Severity: "blocker", File: "a.go", Line: 12}, bench.Finding{Severity: "blocker", File: "z.go", Title: "extra"}),
		"acme/c2": replayed(fix2, bench.Finding{Severity: "major", File: "b.go", Line: 5}),
		"acme/c3": replayed(feat, bench.Finding{Severity: "blocker", File: "c.go", Line: 1}),
		"acme/c4": {Case: "c4", Digest: bench.Digest(feat2), Engine: bench.Engine, Error: "the review could not run", Failure: bench.Transient},
	}
	rs := bench.Report([]bench.Case{fix, fix2, feat, feat2, feat3}, replays)
	if len(rs) != 2 || rs[0].Class != "bugfix" || rs[1].Class != "feature" {
		t.Fatalf("%+v", rs)
	}
	b := rs[0]
	if b.Cases != 2 || b.Replayed != 2 || b.Blocking != 2 || b.Caught != 1 || b.MissedN != 1 || b.Extra != 1 || b.Matching ||
		len(b.Extras) != 1 || b.Extras[0] != "c1 z.go extra" ||
		len(b.Missed) != 1 || !strings.HasPrefix(b.Missed[0], "c2 b.go:5 ") || !strings.Contains(b.Why, "1 correctness blockers missed") {
		t.Fatalf("bugfix %+v", b)
	}
	f := rs[1]
	if f.Cases != 3 || f.Replayed != 1 || f.Failed != 1 || f.Pending != 1 || f.Caught != 1 || f.MissedN != 0 || f.Matching ||
		!strings.Contains(f.Why, "1 cases failed") || !strings.Contains(f.Why, "1 cases not replayed yet") {
		t.Fatalf("feature %+v", f)
	}
	// Every case replayed and every blocking catch caught: the class matches.
	only := bench.Report([]bench.Case{feat}, replays)
	if len(only) != 1 || !only[0].Matching || only[0].Why != "" {
		t.Fatalf("a matching class %+v", only)
	}
	// Every case replayed, but none holds a blocking catch: nothing measured, so not matching.
	feat2ok := map[string]bench.Replayed{"acme/c4": replayed(feat2, bench.Finding{Severity: "blocker", File: "e.go", Line: 3, Title: "x"})}
	if r := bench.Report([]bench.Case{feat2}, feat2ok); len(r) != 1 || r[0].Replayed != 1 || r[0].Blocking != 0 || r[0].Matching ||
		r[0].Why != "no correctness blockers to measure" || len(r[0].Extras) != 1 || r[0].Extras[0] != "c4 e.go:3 x" {
		t.Fatalf("a class with no blocking catch %+v", r)
	}
	// A replay of an older case's contents does not count.
	stale := map[string]bench.Replayed{"acme/c3": {Case: "c3", Digest: "old", Engine: bench.Engine}}
	if r := bench.Report([]bench.Case{feat}, stale); r[0].Pending != 1 || r[0].Matching {
		t.Fatalf("a stale replay %+v", r)
	}
}

// A check catch (no-mistakes found it by running the code) is read from the file, kept with its
// case, and counts as missed with its reason: lucy measures it only by running check stages, which
// a bench run does not do yet, so a class whose blocking catches come from tests cannot pass the
// takeover gate early (LUCY-VAL-008).
func TestACheckCatchCountsAsMissed(t *testing.T) {
	file := caseLine("pr-12") + "\n" + strings.Replace(catchLine, `"blocking":true`, `"blocking":true,"check":true`, 1)
	cs, err := bench.Parse(strings.NewReader(file))
	if err != nil || len(cs) != 1 || !cs[0].Catches[0].Check {
		t.Fatalf("%+v %v", cs, err)
	}
	if _, err := bench.Parse(strings.NewReader(caseLine("pr-12") + "\n" + strings.Replace(catchLine, `"blocking":true`, `"blocking":true,"check":"yes"`, 1))); !errors.Is(err, bench.ErrRefused) {
		t.Fatalf("a check that is not a boolean: %v", err)
	}
	c := cs[0]
	c.Catches = append(c.Catches, bench.Catch{File: "b.go", Line: 5, Severity: "error", Title: "t", Blocking: true},
		bench.Catch{File: "c.go", Line: 1, Severity: "error", Title: "u", Blocking: true},
		bench.Catch{File: "d.go", Line: 1, Severity: "error", Title: "w", Blocking: true})
	// lucy's review reports a blocker on the check catch's very line, and catches the other three.
	r := replayed(c, bench.Finding{Severity: "blocker", File: "internal/auth/login.go", Line: 42},
		bench.Finding{Severity: "blocker", File: "b.go", Line: 5}, bench.Finding{Severity: "blocker", File: "c.go", Line: 1},
		bench.Finding{Severity: "blocker", File: "d.go", Line: 1})
	rs := bench.Report([]bench.Case{c}, map[string]bench.Replayed{"acme/pr-12": r})
	k := rs[0]
	if k.Blocking != 4 || k.Caught != 3 || k.MissedN != 1 || k.Unmeasurable != 1 || k.Matching ||
		len(k.Missed) != 1 || !strings.HasSuffix(k.Missed[0], "(not measurable until check stages run in bench)") ||
		!strings.Contains(k.Why, "not measurable until check stages run in bench") {
		t.Fatalf("%+v", k)
	}
	if open, why := bench.Judge(k, bench.DefaultGate); open || !strings.Contains(why, "1 correctness blockers (not measurable") {
		t.Fatalf("the gate %v %q", open, why)
	}
	// Even an org that lowered its share to let one miss through keeps the class closed.
	if open, _ := bench.Judge(k, bench.Gate{CaughtPercent: 50, MinCaught: 1}); open {
		t.Fatal("a lowered share opened a class with a check catch")
	}
	// A catch without the field keeps the digest it had before the field existed.
	plain := bench.Case{Org: "acme", ID: "x", Class: "c", Runway: "web", Base: base, Head: head,
		Catches: []bench.Catch{{File: "a.go", Severity: "error", Title: "t", Blocking: true}}}
	b, _ := json.Marshal(plain)
	if strings.Contains(string(b), `"check"`) {
		t.Fatalf("a plain catch records a check field: %s", b)
	}
}
