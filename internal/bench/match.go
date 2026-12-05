package bench

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// Window is how many lines away from a blocking catch a blocker lucy reported on the same file may
// be and still catch it (LUCY-VAL-008).
const Window = 10

// MaxListed bounds the misses, and the extras, a class's report lists.
const MaxListed = 20

// Unmeasurable is why a check catch counts as missed: lucy measures one only by running the
// Runway's check stages on the case, which a bench run does not do yet (they wait for runs with an
// OS boundary of their own, issue #36).
const Unmeasurable = "(not measurable until check stages run in bench)"

// Caught reports whether finding f, lucy's, catches catch k: a blocker on the same file within
// Window lines of it, or anywhere in the file when either names no line.
func Caught(k Catch, f Finding) bool {
	if k.Check { // found by running the code: not measurable until check stages run in bench
		return false
	}
	if f.Severity != "blocker" || !sameFile(k.File, f.File) {
		return false
	}
	if k.Line == 0 || f.Line == 0 {
		return true
	}
	d := f.Line - k.Line
	return d >= -Window && d <= Window
}

// sameFile reports whether file, as lucy's reviewer named it, names a catch's file: cleaned, so a
// leading "./" does not count, and with a diff header's leading "a/" or "b/" when the rest names it.
func sameFile(catch, file string) bool {
	p := path.Clean(file)
	if p == catch {
		return true
	}
	rest, ok := strings.CutPrefix(p, "a/")
	if !ok {
		rest, ok = strings.CutPrefix(p, "b/")
	}
	return ok && rest == catch
}

// listed is how a report lists a catch or a finding: "case file:line title".
func listed(id, file string, line int, title string) string {
	if line > 0 {
		file = fmt.Sprintf("%s:%d", file, line)
	}
	return fmt.Sprintf("%s %s %s", id, file, title)
}

// Match matches a case's blocking catches with a replay's findings: the catches lucy caught, those
// it missed, and lucy's blockers that caught none (extras, never misses).
func Match(c Case, r Replayed) (caught, missed []Catch, extra []Finding) {
	used := make([]bool, len(r.Findings))
	for _, k := range c.Blocking() {
		hit := false
		for i, f := range r.Findings {
			if Caught(k, f) {
				hit, used[i] = true, true
			}
		}
		if hit {
			caught = append(caught, k)
		} else {
			missed = append(missed, k)
		}
	}
	for i, f := range r.Findings {
		if f.Severity == "blocker" && !used[i] {
			extra = append(extra, f)
		}
	}
	return caught, missed, extra
}

// ClassReport is one org's task class in the benchmark's report.
type ClassReport struct {
	Org, Class   string
	Cases        int
	Replayed     int
	Failed       int
	Pending      int
	Blocking     int // the correctness blocking catches of the replayed cases
	Caught       int
	Missed       []string // each missed catch, "case file:line title", at most MaxListed
	MissedN      int      // how many were missed
	Unmeasurable int      // of the missed, how many are check catches: not measurable until check stages run in bench
	Extras       []string // each of lucy's blockers that caught no catch, as Missed, at most MaxListed
	Extra        int      // how many of lucy's blockers caught no catch
	SameFamily   int      // replays by a reviewer of the implementer's family
	Matching     bool     // some correctness blocker to measure, every one caught, every case replayed
	Why          string   // when not matching: why, in lucy's words

	JudgmentCaught  int
	JudgmentMissed  int
	JudgmentCatches []string // listed caught judgments, at most MaxListed
	JudgmentMisses  []string // listed missed judgments, at most MaxListed
}

// Report matches every case with its replay and reports per org and class, sorted.
func Report(cases []Case, replays map[string]Replayed) []ClassReport {
	by := map[string]*ClassReport{}
	var keys []string
	for _, c := range cases {
		key := c.Org + "/" + c.Class
		cr, ok := by[key]
		if !ok {
			cr = &ClassReport{Org: c.Org, Class: c.Class}
			by[key] = cr
			keys = append(keys, key)
		}
		cr.Cases++
		r, ok := replays[c.Org+"/"+c.ID]
		switch {
		case !Current(c, r, ok):
			cr.Pending++
			continue
		case r.Error != "":
			cr.Failed++
			continue
		}
		cr.Replayed++
		if r.SameFamily {
			cr.SameFamily++
		}
		caught, missed, extra := Match(c, r)
		cr.Extra += len(extra)
		for _, k := range caught {
			if k.Kind == Judgment {
				cr.JudgmentCaught++
				cr.JudgmentCatches = listCatch(cr.JudgmentCatches, c.ID, k)
				continue
			}
			cr.Blocking++
			cr.Caught++
		}
		for _, k := range missed {
			if k.Kind == Judgment {
				cr.JudgmentMissed++
				cr.JudgmentMisses = listCatch(cr.JudgmentMisses, c.ID, k)
				continue
			}
			cr.Blocking++
			cr.MissedN++
			if k.Check {
				cr.Unmeasurable++
			}
			cr.Missed = listCatch(cr.Missed, c.ID, k)
		}
		for _, f := range extra {
			if len(cr.Extras) < MaxListed {
				cr.Extras = append(cr.Extras, listed(c.ID, f.File, f.Line, f.Title))
			}
		}
	}
	slices.Sort(keys)
	out := make([]ClassReport, 0, len(keys))
	for _, key := range keys {
		cr := by[key]
		var why []string
		if cr.MissedN > 0 {
			why = append(why, fmt.Sprintf("%d correctness blockers missed", cr.MissedN))
		}
		if cr.Unmeasurable > 0 {
			why = append(why, fmt.Sprintf("%d of them %s", cr.Unmeasurable, Unmeasurable))
		}
		if cr.Failed > 0 {
			why = append(why, fmt.Sprintf("%d cases failed to replay and are not comparable", cr.Failed))
		}
		if cr.Pending > 0 {
			why = append(why, fmt.Sprintf("%d cases not replayed yet", cr.Pending))
		}
		if cr.Blocking == 0 {
			why = append(why, "no correctness blockers to measure")
		}
		cr.Matching, cr.Why = len(why) == 0, strings.Join(why, "; ")
		out = append(out, *cr)
	}
	return out
}

func listCatch(list []string, id string, k Catch) []string {
	if len(list) >= MaxListed {
		return list
	}
	entry := listed(id, k.File, k.Line, k.Title)
	if k.Check {
		entry += " " + Unmeasurable
	}
	return append(list, entry)
}
