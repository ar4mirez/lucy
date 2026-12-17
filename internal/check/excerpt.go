package check

import (
	"bytes"
	"regexp"
	"strings"
	"unicode/utf8"
)

// A failure's output is shown as its failing lines first, then its end, so a failure that scrolled
// above the end (a `--- FAIL` line followed by a long run of `ok` lines) is never hidden:
//
//	[lucy check: the failing lines]
//	--- FAIL: TestTimingFlake (0.01s)
//	    flake_test.go:12: took 3s, want under 1s
//	[lucy check: the end of the output]
//	ok  	example.com/a	0.2s
//	FAIL
//
// The failing lines are only the ones the end does not already show, and the whole excerpt stays
// within TailLines lines and TailBytes bytes.
const (
	// FailHeader and EndHeader are the two lines that mark the failing lines and the end of the
	// output in an excerpt that has both.
	FailHeader = "[lucy check: the failing lines]"
	EndHeader  = "[lucy check: the end of the output]"

	failLines   = 16       // at most this many failing lines are shown above the end
	failBytes   = 2048     // and at most this many bytes of them
	maxMarked   = 200      // lines kept while a stage runs: the first failures are the cause
	markedBytes = 32 << 10 // and at most this many bytes of them
	maxLineKept = 512      // a failing line is kept to this many bytes
	followLines = 5        // indented lines after a failing line are its messages: this many are kept
	panicLines  = 4        // the lines after a panic, indented or not: its goroutine and first frames
	tabWidth    = 8
)

// failMarker matches the lines that say a stage failed, whatever the stage: go test's `--- FAIL`,
// `FAIL` and `FAIL pkg` lines, a panic or a fatal error, and other tools' FAILED and FAIL: lines.
var failMarker = regexp.MustCompile(`^\s*(--- FAIL\b|FAIL\b|=== (FAIL|ERROR)\b|panic: |fatal error: )|\bFAILED\b|\bFAIL:`)

// marked is one line of a stage's output that shows a failure, with its number from the output's
// first line, which is 0.
type marked struct {
	no   int
	text string
}

// scanner finds a stage's failing lines as its output is written, so one that scrolls out of the
// part of the output that is kept is not lost. It keeps each line failMarker matches and the
// indented lines after it (a test's messages), at most maxMarked lines and markedBytes bytes: the
// first failures, which are the cause of the later ones.
type scanner struct {
	line   []byte // the line being written, to maxLineKept bytes
	long   bool   // the line being written is longer than that
	no     int    // the number of the line being written
	follow int    // lines after a failing line still to keep when they are indented
	force  int    // lines after a panic still to keep, indented or not
	marks  []marked
	size   int
}

func (s *scanner) Write(p []byte) (int, error) {
	for _, b := range p {
		switch {
		case b == '\n':
			s.endLine()
		case len(s.line) < maxLineKept:
			s.line = append(s.line, b)
		default:
			s.long = true
		}
	}
	return len(p), nil
}

func (s *scanner) endLine() {
	line := strings.ToValidUTF8(string(s.line), "")
	if s.long {
		line += "..."
	}
	s.line, s.long = s.line[:0], false
	s.consider(line)
	s.no++
}

// consider keeps line when it shows a failure, or is a message after one.
func (s *scanner) consider(line string) {
	if strings.Contains(line, "FAIL") || strings.Contains(line, "panic: ") || strings.Contains(line, "fatal error: ") {
		if failMarker.MatchString(line) {
			s.follow, s.force = followLines, 0
			if t := strings.TrimSpace(line); strings.HasPrefix(t, "panic: ") || strings.HasPrefix(t, "fatal error: ") {
				s.force = panicLines
			}
			s.keep(line)
			return
		}
	}
	switch {
	case s.force > 0:
		s.force--
		s.keep(line)
	case s.follow > 0 && line != "" && (line[0] == ' ' || line[0] == '\t'):
		s.follow--
		s.keep(line)
	default:
		s.follow = 0
	}
}

func (s *scanner) keep(line string) {
	if len(s.marks) >= maxMarked || s.size+len(line) > markedBytes {
		return
	}
	s.marks = append(s.marks, marked{no: s.no, text: line})
	s.size += len(line)
}

// done ends the line being written, if there is one, and returns the failing lines found.
func (s *scanner) done() []marked {
	if len(s.line) > 0 || s.long {
		s.endLine()
	}
	return s.marks
}

// expandTabs turns each tab into spaces up to the next tab stop, as a terminal shows it, so a line
// is shown as written and not with its tabs escaped (go test separates `FAIL` and its package with
// tabs).
func expandTabs(line string) string {
	if !strings.Contains(line, "\t") {
		return line
	}
	var b strings.Builder
	col := 0
	for _, r := range line {
		if r == '\t' {
			n := tabWidth - col%tabWidth
			b.WriteString(strings.Repeat(" ", n))
			col += n
			continue
		}
		b.WriteRune(r)
		col++
	}
	return b.String()
}

// shown is end as lines to show: valid UTF-8, no trailing newline, tabs as spaces.
func shown(end []byte) []string {
	lines := strings.Split(strings.ToValidUTF8(strings.TrimRight(string(end), "\n"), "\uFFFD"), "\n")
	for i, l := range lines {
		lines[i] = expandTabs(l)
	}
	return lines
}

// excerpt is a failure's output as it is shown. end is the end of the output, whose first line is
// numbered first; marks are the failing lines found in all of the output. The end is shown capped;
// when the failing lines are not all in what it shows, the ones above it come first, under their
// own marker line, and the end gets what room is left.
func excerpt(end []byte, first int, marks []marked) string {
	lines := shown(end)
	from, win := window(lines, TailLines, TailBytes)
	if !hiddenFailure(marks, first+from) {
		return strings.Join(win, "\n")
	}
	from, win = window(lines, TailLines-failLines-2, TailBytes-failBytes-len(FailHeader)-len(EndHeader)-2)
	var block []string
	used := 0
	for _, m := range marks {
		l := expandTabs(m.text)
		if m.no >= first+from || len(block) >= failLines || used+len(l)+1 > failBytes {
			break
		}
		block, used = append(block, l), used+len(l)+1
	}
	out := append([]string{FailHeader}, block...)
	return strings.Join(append(append(out, EndHeader), win...), "\n")
}

// hiddenFailure reports whether a failing line comes before the line numbered first.
func hiddenFailure(marks []marked, first int) bool {
	return len(marks) > 0 && marks[0].no < first
}

// window is the last of lines that fit maxLines lines and maxBytes bytes (the lines and their
// newlines), as whole lines, and the index of its first line in lines. A last line over maxBytes
// is cut to its end, at a rune start.
func window(lines []string, maxLines, maxBytes int) (int, []string) {
	from := max(len(lines)-maxLines, 0)
	size := -1
	for _, l := range lines[from:] {
		size += len(l) + 1
	}
	for from < len(lines)-1 && size > maxBytes {
		size -= len(lines[from]) + 1
		from++
	}
	out := append([]string(nil), lines[from:]...)
	if last := len(out) - 1; last >= 0 && len(out[last]) > max(maxBytes, 0) {
		l := out[last][len(out[last])-max(maxBytes, 0):]
		for len(l) > 0 && !utf8.RuneStart(l[0]) {
			l = l[1:]
		}
		out[last] = l
	}
	return from, out
}

// Fit is a failure's excerpt cut to at most n bytes, for a short text such as an event: failing
// lines above the end keep the first half of the room and the end keeps the rest, so neither
// hides the other; an excerpt of the end alone keeps its end.
func Fit(tail string, n int) string {
	if len(tail) <= n {
		return tail
	}
	if rest, ok := strings.CutPrefix(tail, FailHeader+"\n"); ok {
		if above, end, ok := strings.Cut(rest, "\n"+EndHeader+"\n"); ok {
			above = FailHeader + "\n" + keepStart(above, n/2-len(FailHeader)-1)
			return above + "\n" + keepEnd(end, n-len(above)-1)
		}
	}
	return keepEnd(tail, n)
}

// keepStart is the first of s's lines that fit n bytes.
func keepStart(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if i := strings.LastIndexByte(s[:max(n, 0)], '\n'); i >= 0 {
		return s[:i]
	}
	return ""
}

// keepEnd is the end of s in at most n bytes, from a rune start.
func keepEnd(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-max(n, 0):]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}

// outputBuffer keeps what a stage writes: its failing lines as they go by, and the end of it.
type outputBuffer struct {
	scan scanner
	end  tailBuffer
}

func newOutputBuffer() *outputBuffer { return &outputBuffer{end: tailBuffer{max: keepBytes}} }

func (o *outputBuffer) Write(p []byte) (int, error) {
	_, _ = o.scan.Write(p)
	return o.end.Write(p)
}

// Excerpt is the output as a failure shows it.
func (o *outputBuffer) Excerpt() string {
	marks := o.scan.done()
	end, first := o.end.Bytes(), o.end.dropped
	if o.end.cut { // the first line kept may be a part of one
		if i := bytes.IndexByte(end, '\n'); i >= 0 {
			end, first = end[i+1:], first+1
		}
	}
	return excerpt(end, first, marks)
}

// Tail is a failure's output as it is shown: valid UTF-8, its tabs as spaces, at most TailLines
// lines and TailBytes bytes, starting on a line. It is the end of the output, with the failing
// lines (FAIL and panic lines and the messages after them) above it when the end does not show
// them, so a failure that scrolled up is not hidden.
func Tail(b []byte) string {
	var s scanner
	_, _ = s.Write(b)
	return excerpt(b, 0, s.done())
}
