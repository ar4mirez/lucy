// Package decision is lucy's decision catalog (LUCY-SPEC-013): every decision that waits on the
// owner, projected from the event log into the spec's Decision resource (RFC-0035,
// decision.v1.schema.json). A decision opens when the log records something only the owner may
// settle, and it closes only on the owner's own recorded word: an answer, an approval or a
// confirmation. Nothing expires it into an answer, and no agent can close it; new facts that end
// the wait (a newer request, a new head, a clearance that no longer holds) supersede it, and the
// flight's end archives it.
//
// The kinds:
//
//   - question: a Pilot asked the owner (task.pilot_asked); the owner answers it with lucy answer
//     (task.pilot_answered).
//   - merge: a merge holds for the owner's approval (task.clearance with outcome holding, or
//     tower.MaxMergeErrors consecutive errored merges); the owner approves it with lucy approve
//     (task.approved).
//   - container: an operation on an org's container holds until the owner confirms the sessions it
//     stops (sandbox.requested, needing the owner); lucy sandbox confirm (sandbox.confirmed).
//   - takeover: a held class's evidence regressed when it was checked again at a dispatch, and the
//     class is suspended (takeover.suspended, D17): no new dispatch and no merge, while in-flight
//     work continues. The owner settles it by taking the class over again with lucy takeover
//     (takeover.taken) or by handing it back (takeover.handed_back).
package decision

import (
	"cmp"
	"fmt"
	"strings"
	"time"
)

// Kinds of decision.
const (
	KindQuestion  = "question"
	KindMerge     = "merge"
	KindContainer = "container"
	KindReopened  = "reopened" // lucy reopened an issue a flight's merge closed though the flight did not name it (LUCY-VAL-009)
	KindTakeover  = "takeover" // a held class was suspended: its evidence regressed (D17)
)

// Lifecycles, the spec's (RFC-0035 4.2): lucy uses open, answered, superseded and archived.
const (
	Open       = "open"
	Answered   = "answered"
	Superseded = "superseded"
	Archived   = "archived" // the flight it was about ended before the owner decided
)

// Row is a decision as the catalog's projection holds it.
type Row struct {
	Seq        int64 // the event that opened it; its id is DEC-<Seq>
	Kind       string
	Org        string
	Subject    string // the flight, or the container operation
	Ref        int64  // the policy decision a merge or container decision is about
	Summary    string
	Body       string // untrusted text where the opener carried some (a Pilot's question)
	Lifecycle  string
	AnsweredBy string
	AnsweredAt time.Time
	// AnsweredOption is the option the owner's word chose, when the kind has more than one way to
	// settle it (a takeover: retake or handback); empty otherwise.
	AnsweredOption string
	SupersededBy   int64
	Opened         time.Time
	Updated        time.Time
	// ProposalID, ProposedBy and Proposed are a supervisor's suggested answer to an open question:
	// a suggestion only, which never closes it (LUCY-RUN-010). ProposalTruncated is set when
	// Proposed was cut short, and so cannot be accepted as it is.
	ProposalID        string
	ProposedBy        string
	Proposed          string
	ProposalTruncated bool
	// Waiting is set on a merge decision no approval can clear (tower.ProofOnlyHold): why it
	// waits on lucy. Such a decision is not approvable.
	Waiting string
}

// Options are the ways to settle the decision.
func (r Row) Options() []Option {
	if r.Kind == KindMerge && r.Waiting != "" {
		return []Option{{ID: "refresh", Description: "no approval clears it; have lucy bring the pull request up to date or prove its head: lucy refresh " + r.Subject}}
	}
	return Options(r.Kind, r.Org, r.Subject)
}

// ID is the decision's id in the spec's form, DEC-NNNN.
func (r Row) ID() string { return fmt.Sprintf("DEC-%04d", r.Seq) }

// Scope is the spec's free-form scope: flight:<org>/<flight>, container:<org> or
// takeover:<org>/<class>.
func (r Row) Scope() string {
	if r.Kind == KindContainer {
		return "container:" + r.Org
	}
	if r.Kind == KindTakeover {
		return "takeover:" + r.Org + "/" + r.Subject
	}
	if r.Kind == KindReopened {
		flight, _, _ := strings.Cut(r.Subject, "#")
		return "flight:" + r.Org + "/" + flight
	}
	return "flight:" + r.Org + "/" + r.Subject
}

// Option is one way the owner may settle a decision.
type Option struct {
	ID          string `json:"id"`
	Description string `json:"description"`
}

// Options are the ways to settle a decision of kind k about subject: each names the owner's
// command that does it.
func Options(k, org, subject string) []Option {
	switch k {
	case KindQuestion:
		return []Option{{ID: "answer", Description: "answer the Pilot: lucy answer " + subject + " <answer>"}}
	case KindMerge:
		return []Option{{ID: "approve", Description: "approve the merge as the owner: lucy approve " + subject}}
	case KindReopened:
		return []Option{{ID: "ack", Description: "acknowledge the report as the owner: lucy decisions ack <id>; it changes nothing else"}}
	case KindTakeover:
		return []Option{{ID: "retake", Description: "take the class over again once its evidence holds, which checks it again: lucy takeover " + org + " " + subject + " --repo <runway>... --reason <text>"},
			{ID: "handback", Description: "hand the class back, which ends lucy's hold on it"}}
	default:
		return []Option{{ID: "confirm", Description: "confirm stopping the sessions it names: lucy sandbox confirm " + org + " " + subject + " <decision>, then ask again: lucy sandbox " + subject + " " + org}}
	}
}

// answeredOption is the option an answered decision of kind k was settled with.
func answeredOption(k string) string {
	return map[string]string{KindQuestion: "answer", KindMerge: "approve", KindContainer: "confirm", KindReopened: "ack", KindTakeover: "retake"}[k]
}

// Resource is a decision in the spec's Decision shape (decision.v1.schema.json).
type Resource struct {
	APIVersion string   `json:"apiVersion"`
	Kind       string   `json:"kind"`
	Metadata   Metadata `json:"metadata"`
	Spec       Spec     `json:"spec"`
	Status     Status   `json:"status"`
}

// Metadata is a Decision's metadata.
type Metadata struct {
	ID      string `json:"id"`
	Source  string `json:"source"`
	Scope   string `json:"scope"`
	Created string `json:"created"`
	Updated string `json:"updated"`
}

// Spec is a Decision's spec. lucy never auto-applies a decision, so every one is irreversible in
// the spec's sense: no override window lets it settle itself, and it has no fallback option.
type Spec struct {
	Summary    string   `json:"summary"`
	Body       string   `json:"body,omitempty"`
	Reversible bool     `json:"reversible"`
	Options    []Option `json:"options"`
	ContextRef string   `json:"contextRef,omitempty"`
}

// Status is a Decision's status.
type Status struct {
	Lifecycle        string  `json:"lifecycle"`
	AnsweredOptionID *string `json:"answeredOptionId"`
	AnsweredBy       *string `json:"answeredBy"`
	AnsweredAt       *string `json:"answeredAt"`
	SupersededBy     *string `json:"supersededBy"`
	Routing          Routing `json:"routing"`
}

// Routing says who may settle a decision: the owner, and never a model.
type Routing struct {
	AssignedActor  string `json:"assignedActor"`
	ActorRationale string `json:"actorRationale"`
	LLMEligible    bool   `json:"llmEligible"`
}

// Resource returns the decision in the spec's Decision shape.
func (r Row) Resource() Resource {
	src := "emergent-finding"
	if r.Kind == KindQuestion {
		src = "subagent-escalation"
	}
	ts := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	res := Resource{
		APIVersion: "ai-sdlc.io/v1alpha1",
		Kind:       "Decision",
		Metadata:   Metadata{ID: r.ID(), Source: src, Scope: r.Scope(), Created: ts(r.Opened), Updated: ts(r.Updated)},
		Spec:       Spec{Summary: r.Summary, Body: r.Body, Options: r.Options()},
		Status: Status{Lifecycle: r.Lifecycle, Routing: Routing{AssignedActor: "owner", LLMEligible: false,
			ActorRationale: "only the owner's own recorded word closes a decision"}},
	}
	if r.Ref > 0 {
		res.Spec.ContextRef = fmt.Sprintf("policy.decision:%d", r.Ref)
	}
	if r.Lifecycle == Answered {
		opt, by, at := cmp.Or(r.AnsweredOption, answeredOption(r.Kind)), r.AnsweredBy, ts(r.AnsweredAt)
		res.Status.AnsweredOptionID, res.Status.AnsweredBy, res.Status.AnsweredAt = &opt, &by, &at
	}
	if r.Lifecycle == Superseded && r.SupersededBy > 0 {
		id := fmt.Sprintf("DEC-%04d", r.SupersededBy)
		res.Status.SupersededBy = &id
	}
	return res
}

// ReopenedSubject is the subject of a reopened issue's decision: the flight and the issue.
func ReopenedSubject(flight string, issue int) string { return fmt.Sprintf("%s#%d", flight, issue) }

// ParseReopened reads a reopened decision's subject back into its flight and issue.
func ParseReopened(subject string) (flight string, issue int, ok bool) {
	flight, n, ok := strings.Cut(subject, "#")
	if !ok {
		return "", 0, false
	}
	_, err := fmt.Sscanf(n, "%d", &issue)
	return flight, issue, err == nil && issue > 0 && flight != ""
}
