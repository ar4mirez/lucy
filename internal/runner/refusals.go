package runner

import (
	"fmt"

	"github.com/ar4mirez/lucy/internal/harness"
)

// RefusalLimit is the refusal breaker's threshold (issue 230): a Pilot whose tool calls are refused
// this many times in a row, or whose one tool is refused this many times without being allowed in
// between, has its session ended, and the run ends needs_owner with NeedRefused. A Pilot whose every
// call is refused cannot succeed, but keeps asking, and each ask costs tokens; the breaker stops it
// at the threshold and puts the one question to the owner, who then changes the policy or the goal.
//
// Only a refusal of a prompted tool counts: a command the runner handled itself, a second question
// and a request lucy does not serve do not. An allowed call of any tool ends the run of refusals in a
// row, and an allowed call of a tool clears that tool's own count.
const RefusalLimit = 5

// maxRefusedTools bounds the tools the breaker tracks, as the model names them: past it, the
// per-tool counts start over. The count in a row still stops the session.
const maxRefusedTools = 64

// refusalBreaker counts a session's refused tool calls. It is not safe for concurrent use: the
// session's executor calls it with its lock held.
type refusalBreaker struct {
	row    int            // refusals in a row
	byTool map[string]int // refusals of a tool since it was last allowed
	done   bool           // it tripped: it trips once
}

// observe notes one decision on a prompted tool and returns why the session must end, "" while it
// need not. It returns a reason once.
func (b *refusalBreaker) observe(tool string, refused bool, text string) string {
	if b.done {
		return ""
	}
	if !refused {
		b.row = 0
		delete(b.byTool, tool)
		return ""
	}
	if b.byTool == nil || len(b.byTool) >= maxRefusedTools {
		b.byTool = map[string]int{}
	}
	b.row++
	b.byTool[tool]++
	switch {
	case b.row >= RefusalLimit:
		b.done = true
		return fmt.Sprintf("%d tool calls in a row were refused; the last: %s", b.row, text)
	case b.byTool[tool] >= RefusalLimit:
		b.done = true
		return fmt.Sprintf("%s was refused %d times without being allowed once; the last: %s", tool, b.byTool[tool], text)
	}
	return ""
}

// breakRefusals feeds a decoded batch of events to the refusal breaker, and returns why the session
// must end, "" when it need not; pe.mu is held. With end set it records the end as a note in the
// run's events and as the need the run ends with, and the caller then kills the session. Without it
// (the batch ends a turn, so nothing more is spent) it only counts.
func (pe *processExecution) breakRefusals(evs []harness.Event, end bool) string {
	for _, e := range evs {
		if e.Tool == "" {
			continue
		}
		if why := pe.refusals.observe(capText(e.Tool), e.Refused, capText(e.Text)); why != "" {
			why = capText(why)
			if !end {
				pe.refusals = refusalBreaker{} // the next turn counts afresh
				return why
			}
			pe.need, pe.needReason = NeedRefused, why
			pe.push(Event{Kind: KindActivity, Text: capText("lucy: the refusal breaker ended the session, so it spends no more tokens: " + why)})
			return why
		}
	}
	return ""
}
