package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	bkey "charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/decision"
)

// The act key of the decisions view: a on a held merge asks y/n and then calls flights.approve, as
// lucy approve does; a on a question lists the options the Pilot offered, and the picked one, after
// y/n, is sent with questions.answer, as lucy answer does. Nothing is sent without the y. The
// daemon still decides, and its refusal is shown.

// tuiMaxChoices is how many offered options the number keys can pick.
const tuiMaxChoices = 9

// tuiDecide is the action in progress on one decision.
type tuiDecide struct {
	id, kind, org, flight, body string
	choices                     []string // a question's offered options
	answer                      string   // the picked one; empty while picking, and for a merge
}

func (d tuiDecide) name() string { return d.org + "/" + d.flight }

// confirming is whether y sends now; a question first needs one of its options picked.
func (d tuiDecide) confirming() bool { return d.kind == decision.KindMerge || d.answer != "" }

// tuiDecided is what the daemon answered to an approval or an answer.
type tuiDecided struct {
	act   tuiDecide
	state string
	err   error
}

// questionChoices reads the options a question offers. The harness writes each question of a prompt
// as one line, "text (first | second)". The one answer sent reaches every question of the prompt,
// so a prompt with several offers none here.
func questionChoices(body string) (choices []string, several bool) {
	for _, line := range strings.Split(body, "\n") {
		opts := lineChoices(line)
		if opts == nil {
			continue
		}
		if choices != nil {
			return nil, true
		}
		choices = opts
	}
	return choices, false
}

// lineChoices is the options in the parentheses that end line, or nil. A label may hold
// parentheses of its own.
func lineChoices(line string) []string {
	if !strings.HasSuffix(line, ")") {
		return nil
	}
	depth := 0
	for i := len(line) - 1; i >= 0; i-- {
		switch line[i] {
		case ')':
			depth++
		case '(':
			if depth--; depth == 0 {
				opts := strings.Split(line[i+1:len(line)-1], " | ")
				if i == 0 || line[i-1] != ' ' || len(opts) < 2 {
					return nil
				}
				return opts
			}
		}
	}
	return nil
}

// selectedDecision is the decision under the cursor in the decisions view.
func (m *tuiModel) selectedDecision() (api.CatalogDecision, bool) {
	ds := m.snap.decisions.Decisions
	if tuiTabs[m.tab] != "decisions" || m.cursor >= len(ds) {
		return api.CatalogDecision{}, false
	}
	return ds[m.cursor], true
}

// decideTarget is what a would do on d, or why the dashboard cannot settle it.
func decideTarget(d api.CatalogDecision) (act tuiDecide, refusal string) {
	act = tuiDecide{id: d.ID, kind: d.Kind, org: d.Org, flight: d.Subject, body: d.Body}
	switch d.Kind {
	case decision.KindMerge:
		return act, ""
	case decision.KindQuestion:
		choices, several := questionChoices(d.Body)
		hint := ": answer with lucy answer " + d.Subject + " <answer>"
		switch {
		case several:
			return act, d.ID + " asks several questions at once" + hint
		case choices == nil:
			return act, d.ID + " offers no options" + hint
		case len(choices) > tuiMaxChoices:
			return act, fmt.Sprintf("%s offers more than %d options%s", d.ID, tuiMaxChoices, hint)
		}
		act.choices = choices
		return act, ""
	}
	if len(d.Options) > 0 {
		return act, d.ID + " is settled outside the dashboard: " + d.Options[0].Description
	}
	return act, d.ID + " is settled outside the dashboard: lucy decisions"
}

// decideHint is the footer's entry for a on the selected decision, or empty when it does nothing.
func (m *tuiModel) decideHint() string {
	d, ok := m.selectedDecision()
	if !ok {
		return ""
	}
	if _, refusal := decideTarget(d); refusal != "" {
		return ""
	}
	if d.Kind == decision.KindMerge {
		return "a approve merge"
	}
	return "a answer"
}

// startDecide is the a key.
func (m *tuiModel) startDecide() {
	d, ok := m.selectedDecision()
	if !ok {
		return
	}
	act, refusal := decideTarget(d)
	m.note = refusal
	if refusal == "" {
		m.decide = &act
	}
}

// decideKey answers the open picker or y/n: a number picks an option, y sends, n, q or esc drop it,
// ctrl+c quits; any other key leaves it open.
func (m *tuiModel) decideKey(k tea.KeyPressMsg) tea.Cmd {
	act, keys := *m.decide, m.keys
	switch {
	case bkey.Matches(k, keys.Interrupt):
		return tea.Quit
	case bkey.Matches(k, keys.Drop) || (bkey.Matches(k, keys.SendNo) && act.confirming()):
		m.decide = nil
		m.note = "nothing sent for " + act.id
	case bkey.Matches(k, keys.SendYes) && act.confirming():
		m.decide = nil
		m.note = "sending " + act.id + m.theme.ellipsis()
		return m.sendDecide(act)
	case !act.confirming() && bkey.Matches(k, keys.Pick):
		if i := int(k.String()[0] - '1'); i < len(act.choices) {
			m.decide.answer = act.choices[i]
		}
	}
	return nil
}

// checkDecide drops an open picker or y/n when the decision it is about is no longer the one shown:
// a yes must not reach a newer pull request head or a newer question.
func (m *tuiModel) checkDecide() {
	if m.decide == nil || m.snap.err != nil {
		return
	}
	for _, d := range m.snap.decisions.Decisions {
		if d.ID == m.decide.id && d.Body == m.decide.body {
			return
		}
	}
	m.note = m.decide.id + " changed or closed: nothing sent"
	m.decide = nil
}

// sendDecide makes the call lucy approve or lucy answer makes.
func (m *tuiModel) sendDecide(act tuiDecide) tea.Cmd {
	c := m.c
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
		defer cancel()
		if act.kind == decision.KindMerge {
			var res api.ApproveResult
			err := c.Call(ctx, api.MethodApprove, api.ApproveParams{Flight: act.flight}, &res)
			return tuiDecided{act: act, state: res.State, err: err}
		}
		res, err := c.Answer(ctx, api.AnswerParams{Flight: act.flight, Answer: act.answer})
		return tuiDecided{act: act, state: res.State, err: err}
	}
}

// decidedNote says on one line what an approval or an answer did.
func decidedNote(msg tuiDecided) string {
	done, failed := "approved", "not approved"
	if msg.act.kind == decision.KindQuestion {
		done, failed = "answered", "not answered"
	}
	if msg.err == nil {
		return done + " " + msg.act.name() + ": " + msg.state
	}
	why := msg.err.Error()
	var apiErr *api.Error
	if errors.As(msg.err, &apiErr) {
		why = apiErr.Message
		if apiErr.Data != nil && apiErr.Data.Help != "" {
			why += ": " + apiErr.Data.Help
		}
	}
	return failed + " " + msg.act.name() + ": " + why
}

// decidePrompt is the lines the footer shows while a picker or a y/n is open. A question's text and
// options are the Pilot's: escaped.
func (m *tuiModel) decidePrompt() []string {
	act, width := m.decide, m.width-2
	if act.kind == decision.KindMerge {
		return []string{m.theme.warn.Render(m.cut("approve the merge of "+untrusted(act.name())+" ("+act.id+")?  y/n", width))}
	}
	var out []string
	for _, line := range strings.Split(act.body, "\n") {
		out = append(out, wrap(untrusted(line), max(width, 20))...)
	}
	if room := max(m.height/3, 2); len(out) > room {
		out = append(out[:room-1], m.theme.ellipsis()+" (lucy questions shows it all)")
	}
	if act.answer != "" {
		return append(out, m.theme.warn.Render(m.cut("answer "+untrusted(act.name())+" with "+untrusted(act.answer)+"?  y/n", width)))
	}
	for i, c := range act.choices {
		out = append(out, m.cut(fmt.Sprintf("[%d] %s", i+1, untrusted(c)), width))
	}
	return append(out, m.theme.helpView(width).ShortHelpView([]bkey.Binding{
		described(m.keys.Pick, fmt.Sprintf("1-%d", len(act.choices)), "pick"), m.keys.Drop}))
}
