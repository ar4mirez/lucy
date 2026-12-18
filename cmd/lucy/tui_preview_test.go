package main

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/ar4mirez/lucy/internal/api"
)

// The oracle is the redesign's fourth step: a live run's preview reads attach.read for the selected
// run only, only after the cursor rests on it, and never from the refresh; enter still hands off;
// what the run streamed is escaped; a stored run's output scrolls with the keys it had; and nothing
// is wider than the terminal at 100, 80 and 60 columns.

func previewModel(t *testing.T, d *tuiDaemon, width, height int) *tuiModel {
	t.Helper()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	m := newTUI(tuiClient(t, d), func(string) *exec.Cmd { return exec.Command("true") })
	m.width, m.height = width, height
	s := tuiSnap()
	s.gen = m.gen
	s.runs = []api.RunInfo{
		{Run: "f1#1", Org: "acme", Flight: "f1", State: "done", Position: 9, Activity: at},
		{Run: "f2#1", Org: "acme", Flight: "f2", State: "leased", Position: 2, Activity: at},
		{Run: "f3#1", Org: "acme", Flight: "f3", State: "leased", Position: 3, Activity: at},
	}
	m.Update(s)
	return m
}

func (d *tuiDaemon) attached() []api.AttachParams {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]api.AttachParams(nil), d.attaches...)
}

// rested delivers the end of the rest of the choice seq and runs the read it asks for, if any.
func rested(m *tuiModel, seq int) (next tea.Cmd) {
	_, read := m.Update(tuiRested{seq})
	if read == nil {
		return nil
	}
	_, next = m.Update(read())
	return next
}

func TestTUIPreviewReadsOnlyTheRestedLiveRun(t *testing.T) {
	d := &tuiDaemon{attach: api.AttachPage{Next: 4, Asking: true, Question: "which\x1b[2K one?",
		Events: []api.AttachEvent{{Seq: 4, Kind: "output", Text: "hello \x1b]0;owned\x07\nsecond line"}}}}
	m := previewModel(t, d, 100, 30)
	if cmd := m.Init(); cmd == nil || len(d.attached()) != 0 {
		t.Fatal("a preview was read on another view")
	}
	m.Update(key("2")) // f3#1, the newest live run
	passed := m.preview.seq
	m.Update(key("j")) // f2#1
	if cmd := rested(m, passed); cmd != nil || len(d.attached()) != 0 {
		t.Fatalf("a run the cursor passed over was read: %v", d.attached())
	}
	if out := screen(m); !strings.Contains(out, "reading") {
		t.Fatalf("before the rest:\n%s", out)
	}
	if rested(m, m.preview.seq) == nil {
		t.Fatal("the preview does not follow the run")
	}
	got := d.attached()
	if len(got) != 1 || got[0].Run != "acme/f2#1" || got[0].AfterSeq != 0 {
		t.Fatalf("read %+v", got)
	}
	out := m.render()
	fits(t, m, out)
	plain := ansi.Strip(out)
	for _, want := range []string{"╭─ Live ", `hello \u001B]0;owned`, "second line", `asking: which\u001B[2K`, "live preview, view-only", "enter takes over"} {
		if !strings.Contains(plain, want) {
			t.Errorf("no %q in:\n%s", want, plain)
		}
	}
	if strings.Contains(out, "]0;owned\x07") || strings.Contains(out, "which\x1b[2K") {
		t.Fatalf("not escaped:\n%q", out)
	}
	// Following it reads on after what it has, from the same run.
	_, read := m.Update(tuiPreviewMore{m.preview.seq})
	m.Update(read())
	if got := d.attached(); len(got) != 2 || got[1].Run != "acme/f2#1" || got[1].AfterSeq != 4 {
		t.Fatalf("read on %+v", got)
	}
	// A refresh that leaves the cursor on the run reads nothing and rests nothing anew.
	seq := m.preview.seq
	snap := m.snap
	snap.gen = m.gen
	m.Update(snap)
	if m.preview.seq != seq || len(d.attached()) != 2 {
		t.Fatalf("a refresh read the preview again: %v", d.attached())
	}
	// A finished run is not read, and the followed one is let go.
	m.Update(key("j"))
	if _, cmd := m.Update(tuiPreviewMore{seq}); cmd != nil || m.preview.run != "" {
		t.Fatalf("the preview of %q survived", m.preview.run)
	}
	if rested(m, m.preview.seq) != nil || len(d.attached()) != 2 {
		t.Fatalf("a finished run was read: %v", d.attached())
	}
	if out := screen(m); !strings.Contains(out, "╭─ Run ") || !strings.Contains(out, "enter shows what it stored") {
		t.Fatalf("a finished run's pane:\n%s", out)
	}
}

// Under 100 columns there is no pane, so nothing is read; enter on a live run hands off as before,
// and ends the preview.
func TestTUIPreviewNeedsItsPaneAndEnterHandsOff(t *testing.T) {
	for _, width := range []int{100, 80, 60} {
		d := &tuiDaemon{}
		m := previewModel(t, d, width, 30)
		m.Update(key("2"))
		if (m.preview.run != "") != (width >= tuiWide) {
			t.Fatalf("at %d the preview is of %q", width, m.preview.run)
		}
		out := m.render()
		fits(t, m, out)
		for _, want := range []string{"live", "finished", "▌ acme/f3#1", "enter attach (view-only)"} {
			if !strings.Contains(ansi.Strip(out), want) {
				t.Errorf("at %d no %q:\n%s", width, want, ansi.Strip(out))
			}
		}
		seq := m.preview.seq
		if _, cmd := m.Update(key("enter")); cmd == nil {
			t.Fatalf("at %d enter did not hand off", width)
		}
		if _, cmd := m.Update(tuiPreviewMore{seq}); width >= tuiWide && (cmd != nil && m.preview.seq == seq) {
			t.Fatal("the preview read on under the hand-off")
		}
		if len(d.attached()) != 0 {
			t.Fatalf("read %v", d.attached())
		}
	}
}

// A stored run's output scrolls with j/k, pgup/pgdn and g/G, in its box, at every width.
func TestTUIStoredViewportKeys(t *testing.T) {
	var events []api.EventInfo
	for i := 1; i <= 60; i++ {
		events = append(events, api.EventInfo{Seq: int64(i), Type: fmt.Sprintf("step%02d.done", i), Actor: "runner/local"})
	}
	for _, width := range []int{100, 80, 60} {
		m := previewModel(t, &tuiDaemon{}, width, 20)
		m.detail = &tuiDetail{run: api.RunInfo{Org: "acme", Flight: "f1", Run: "f1#1", State: "done", CostMicros: 910000}, loaded: true, events: events}
		m.layoutDetail()
		page := m.detailRoom()
		press := func(k tea.KeyPressMsg, top int) {
			t.Helper()
			m.Update(k)
			out := m.View().Content
			fits(t, m, out)
			plain := ansi.Strip(out)
			want := fmt.Sprintf("%d-%d of 60", top+1, top+page)
			if m.detail.view.YOffset() != top || !strings.Contains(plain, fmt.Sprintf("step%02d.done", top+1)) || (width >= 80 && !strings.Contains(plain, want)) {
				t.Errorf("at %d, %q: top %d, want %d:\n%s", width, k.String(), m.detail.view.YOffset(), top, plain)
			}
		}
		press(key("j"), 1)
		press(tea.KeyPressMsg{Code: tea.KeyDown}, 2)
		press(key("k"), 1)
		press(tea.KeyPressMsg{Code: tea.KeyPgDown}, 1+page)
		press(tea.KeyPressMsg{Code: tea.KeyPgUp}, 1)
		press(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}, 1+page)
		press(key("G"), 60-page)
		press(key("g"), 0)
		press(tea.KeyPressMsg{Code: tea.KeyEnd}, 60-page)
		press(tea.KeyPressMsg{Code: tea.KeyHome}, 0)
		press(key("f"), 0) // the viewport's own keys that lucy does not bind do nothing
		press(key("d"), 0)
		plain := ansi.Strip(m.View().Content)
		if !strings.Contains(plain, "╭─ Stored output ") || strings.Contains(plain, "╭─ Run ") != (width >= tuiWide) {
			t.Errorf("at %d the boxes:\n%s", width, plain)
		}
		if width >= tuiWide && !strings.Contains(plain, "$0.91") {
			t.Errorf("at %d no cost:\n%s", width, plain)
		}
		m.Update(tea.WindowSizeMsg{Width: width, Height: 8})
		fits(t, m, m.View().Content)
	}
}

// A read that fails says so and stops; r tries again.
func TestTUIPreviewStopsOnAnError(t *testing.T) {
	d := &tuiDaemon{refuseAttach: "no such run\x1b[2K"}
	m := previewModel(t, d, 120, 30)
	m.Update(key("2"))
	if rested(m, m.preview.seq) != nil {
		t.Fatal("a failed read was retried")
	}
	if out := screen(m); !strings.Contains(out, "cannot read the session") || !strings.Contains(out, `run\u001B[2K`) {
		t.Fatalf("the error:\n%s", out)
	}
	seq := m.preview.seq
	m.Update(key("r"))
	if m.preview.seq == seq || m.preview.run != "acme/f3#1" || m.preview.err != nil {
		t.Fatalf("r did not rest the preview again: %+v", m.preview.run)
	}
}
