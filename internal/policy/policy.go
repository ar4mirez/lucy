// Package policy is lucy's policy engine: "LLM proposes, policy disposes" (adversarial review
// P0-2). Models and agents only request actions; deterministic Go rules decide every privileged
// one (LUCY-POL-001).
//
// The engine is pure and side-effect free: Evaluate reads only its arguments, never the clock,
// the filesystem, the network or any global state, and it returns the same Decision for the same
// input. The daemon gathers the facts a decision needs (the merge posture, check results, owner
// approvals, symlink-resolved paths) from trusted sources and records every decision as an event
// before anything acts on it (LUCY-POL-002, LUCY-POL-003).
//
// The rules (rules.go) are evaluated in a fixed order and the first one with an opinion decides.
// The default is to deny. A decision (a clearance) is cleared, denied or holding, and always names
// the rule that made it, a reason, and the rule set's version and SHA-256, so every decision can be traced to the
// exact rules that produced it (LUCY-POL-006). Any evaluation error, including a panic, is denied.
//
// Outside text never raises privileges (LUCY-POL-004): every input to a request carries the source
// it came from, the engine (not the requester) decides whether that source is trusted, and a
// privileged request whose inputs are all untrusted is denied. Approvals and confirmations are
// never read from inputs; they arrive only as Facts, from decision records made through the API.
package policy

import (
	"github.com/ar4mirez/lucy/internal/pathguard"
)

// Role is what an actor is in lucy's agent model (AGENTIC.md section 2), established by the
// daemon from the caller's authenticated identity, never claimed by the requester.
type Role string

// Roles.
const (
	RoleOwner      Role = "owner"      // the human who decides; not bound to one org
	RoleDaemon     Role = "daemon"     // lucy's own deterministic code (pool GC, cleanup)
	RoleSupervisor Role = "supervisor" // an org's supervisor session
	RoleWorker     Role = "worker"     // a ship worker in one worktree
	RoleResearcher Role = "researcher" // research only; ships nothing
	RoleReviewer   Role = "reviewer"   // an independent reviewer
	RoleGateway    Role = "gateway"    // an org's credential gateway process
)

// Kind is the action requested.
type Kind string

// Action kinds. Every kind except read and write is privileged. Only a ship Pilot in its own org's
// container is allowed exec (exec.own-container), and no rule allows fetch: the default deny refuses
// the rest; each is still decided and recorded.
const (
	KindRead           Kind = "read"            // read an org's objects
	KindWrite          Kind = "write"           // change files in a project worktree
	KindMerge          Kind = "merge"           // merge a pull request
	KindDelete         Kind = "delete"          // delete a filesystem path
	KindForcePush      Kind = "force_push"      // push a branch with --force
	KindBranchDelete   Kind = "branch_delete"   // delete a branch
	KindHistoryRewrite Kind = "history_rewrite" // rebase, amend or filter published history
	KindCredentialUse  Kind = "credential_use"  // #nosec G101 -- use a stored credential; this is the kind's name, not a credential
	KindExec           Kind = "exec"            // run a shell command in a project's worktree
	KindFixtureGit     Kind = "fixture_git"     // runner-mediated stage or commit in a host fixture checkout
	KindFetch          Kind = "fetch"           // fetch a URL or search the network
	KindContainer      Kind = "container"       // start, restart or stop an org's container: its resource is the operation
	KindPush           Kind = "push"            // push a run's commit to the run's own branch, as a fast-forward (LUCY-VAL-005)
	KindReopen         Kind = "reopen"          // reopen an issue a merge closed: its resource is the issue, such as #12 (LUCY-VAL-009)
	KindUpdateBranch   Kind = "update_branch"   // merge a pull request's base into its branch, at the head lucy observed: its resource is the pull request (D15)
	KindProve          Kind = "prove"           // sign lucy's proof of a validation run's commit, a holder flight's head, with no push: its resource is the commit (D15)
)

// Source is where an input to a request came from. It is set by lucy where the text enters the
// system (an adapter, the API), never by the model that read it.
type Source string

// Sources. trust.go says which are trusted.
const (
	SourceOwner       Source = "owner"        // the owner's own words, through the API
	SourceConfig      Source = "config"       // the owner's spec resources on disk
	SourceDaemon      Source = "daemon"       // lucy's own deterministic code
	SourceTask        Source = "task"         // a task record made through the API
	SourceAgent       Source = "agent"        // a model's own output
	SourceToolOutput  Source = "tool_output"  // output of a tool or command an agent ran
	SourceRepoContent Source = "repo_content" // files in a repository
	SourceIssue       Source = "issue"        // an issue's title or body
	SourcePRBody      Source = "pr_body"      // a pull request's title or body
	SourcePRComment   Source = "pr_comment"   // a pull request or review comment
	SourceWeb         Source = "web"          // a fetched web page
	SourceEmail       Source = "email"        // an email
)

// Actor is who requests an action.
type Actor struct {
	ID   string `json:"id"`            // the actor's name in the event log
	Role Role   `json:"role"`          // set by the daemon from the authenticated caller
	Org  string `json:"org,omitempty"` // the actor's org; empty for the owner and the daemon
}

// Target is what an action is on.
type Target struct {
	Org      string `json:"org"`                // the org the object belongs to
	Project  string `json:"project,omitempty"`  // the project (repository), when there is one
	Resource string `json:"resource,omitempty"` // a PR ("pr/12"), a path, a branch or a credential name
}

// Input is one thing a request is based on: its source and a reference to it (an event, a URL, a
// comment id). It never carries the text itself.
type Input struct {
	Source Source `json:"source"`
	Ref    string `json:"ref,omitempty"`
}

// Request is one action an actor asks for, with the provenance of every input behind it.
type Request struct {
	Actor  Actor   `json:"actor"`
	Kind   Kind    `json:"kind"`
	Target Target  `json:"target"`
	Inputs []Input `json:"inputs,omitempty"`
}

// Posture is a project's merge posture (LUCY-POL-005, AGENTIC.md section 4).
type Posture string

// Postures. The empty posture is the default, owner.
const (
	PostureOwner  Posture = "owner"  // merges only on the owner's explicit word
	PostureGreen  Posture = "green"  // green PRs merge, except anything on the fixed list
	PostureClient Posture = "client" // merges only after the client confirms and the owner relays it
)

// CheckState summarizes a pull request's required checks, read from the forge's API.
type CheckState string

// Check states. The empty state means unknown, which never merges.
const (
	ChecksGreen   CheckState = "green"
	ChecksRed     CheckState = "red"
	ChecksPending CheckState = "pending"
)

// Exception is a category on the fixed list that always needs the owner (AGENTIC.md section 4).
type Exception string

// Fixed-list categories.
const (
	ExceptionDestructive   Exception = "destructive"
	ExceptionIrreversible  Exception = "irreversible"
	ExceptionSecurity      Exception = "security"
	ExceptionProduction    Exception = "production"
	ExceptionBilling       Exception = "billing"
	ExceptionCredentials   Exception = "credentials"
	ExceptionDataMigration Exception = "data_migration"
	ExceptionCrossOrg      Exception = "cross_org"
	ExceptionJudgement     Exception = "judgement"
)

// ApprovalBy says whose decision an approval records.
type ApprovalBy string

// Approval kinds.
const (
	ByOwner          ApprovalBy = "owner"            // the owner approved this action
	ByClientViaOwner ApprovalBy = "client_via_owner" // the owner relayed the client's confirmation
)

// Approval is a decision record made through the API that approves one exact action under the
// facts the approver saw. It binds to the action's digest, so an approval for one action can never
// be used for another, and to the digest of the bound facts, so it lapses when they change (a new
// push to the pull request, a path that now resolves elsewhere).
type Approval struct {
	Decision     string     `json:"decision"`      // the decision record's id
	By           ApprovalBy `json:"by"`            // whose decision it records
	ActionSHA256 string     `json:"action_sha256"` // ActionDigest of the approved request
	FactsSHA256  string     `json:"facts_sha256"`  // FactsDigest of the facts the approver saw
}

// Facts are what the daemon knows about a request, gathered from trusted sources: config, the
// forge's authenticated API, lucy's own records and the filesystem. A requester never supplies
// them. A missing fact is the safe value: unknown checks never merge, no roots delete nothing.
type Facts struct {
	Posture            Posture    `json:"posture,omitempty"`
	Checks             CheckState `json:"checks,omitempty"`
	RequiredUnreported bool       `json:"required_unreported,omitempty"` // a required check has not reported
	UnintendedClosing  bool       `json:"unintended_closing,omitempty"`  // the PR closes issues the task did not intend
	// ClosingIssues names the issues at stake (LUCY-VAL-009): for a merge, those the pull request
	// would close that its flight does not name; for a reopen, those the flight's merge closed that
	// it did not name, which the daemon may reopen.
	ClosingIssues   []string         `json:"closing_issues,omitempty"`
	Exceptions      []Exception      `json:"exceptions,omitempty"`       // fixed-list categories the change touches
	HeadSHA         string           `json:"head_sha,omitempty"`         // the pull request's head commit
	BaseRef         string           `json:"base_ref,omitempty"`         // the pull request's base branch
	BaseSHA         string           `json:"base_sha,omitempty"`         // the base branch's commit
	CredentialScope string           `json:"credential_scope,omitempty"` // the scope the credential grants
	DefaultBranch   string           `json:"default_branch,omitempty"`   // the project's default branch
	Home            string           `json:"home,omitempty"`             // the user's resolved home directory
	Roots           []pathguard.Root `json:"roots,omitempty"`            // resolved roots this request may delete in
	ResolvedPath    string           `json:"resolved_path,omitempty"`    // the delete target after symlink resolution
	SessionsKnown   bool             `json:"sessions_known,omitempty"`   // the daemon listed the org container's live sessions
	LiveSessions    []string         `json:"live_sessions,omitempty"`    // the runs live in the org's container, sorted
	BlockedPaths    []string         `json:"blocked_paths,omitempty"`    // the actor role's AgentRole blockedPaths globs (LUCY-SPEC-015)
	WorkRoot        string           `json:"work_root,omitempty"`        // the checkout blocked paths are relative to
	FixtureGit      bool             `json:"fixture_git,omitempty"`      // the runner holds a ready host fixture checkout
	Research        bool             `json:"research,omitempty"`         // the run is a research flight's, which delivers a report (LUCY-SPEC-012)
	Adopted         bool             `json:"adopted,omitempty"`          // the pull request is a holder flight's: a bot's, adopted by the owner (D15)
	Validation      bool             `json:"validation,omitempty"`       // the run is a validation-only run of a holder flight's head: it never pushes (D15)
	// PlacedOrg is the org whose container the daemon proved the run's Pilot placed in under its
	// current lease, from the Sandbox provider's signed placement token (D16); "" for a run on the
	// host, or not yet proven, which runs no shell command.
	PlacedOrg string     `json:"placed_org,omitempty"`
	Ship      bool       `json:"ship,omitempty"` // the run is a ship flight's: it delivers a pull request
	Approvals []Approval `json:"approvals,omitempty"`
	// Takeover is the takeover gate's answer for a merge (D17), named GateTakeover: whether the
	// takeover record lets the flight's class merge on its Runway's remote under its posture. A merge
	// whose facts lack it never merges.
	Takeover *Gate `json:"takeover,omitempty"`
	// Gates are the gates the daemon checked itself on the exact commit: a push is cleared only when
	// every push gate passed (LUCY-VAL-005), a merge only when every merge gate did (LUCY-VAL-007).
	Gates []Gate `json:"gates,omitempty"`
}

// Gate is one push gate's result, as the daemon found it.
type Gate struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Why    string `json:"why,omitempty"` // when it failed: why, in lucy's words
}

// The push gates, in the order the daemon checks them.
const (
	GateChecksConfigured = "checks-configured" // the Runway has a lucy-check binding
	GateTreeExact        = "tree-exact"        // the work tree the checks ran on is exactly the commit's tree
	GateChecksPassed     = "checks-passed"     // every hard stage passed on that tree, recorded by a runner
	GateTreeCovered      = "tree-covered"      // no dirty submodule, unregistered nested repository or unstaged gitlink
	GateBlockedPaths     = "blocked-paths"     // the final diff touches no path the role blocks
	GateOwnBranch        = "own-branch"        // the target is the run's own branch, never the base or default branch
	GateFastForward      = "fast-forward"      // the commit descends from the run's base, so the push is a fast-forward
	GateTakeover         = "takeover-gate"     // the takeover gate allows the flight's class on the Runway's remote (D17)
	GateScansConfigured  = "scans-configured"  // the Runway's checks hold a SAST and a dependency scan stage (LUCY-SEC-008)
	GateReviewPassed     = "review-passed"     // a review the daemon recorded of the exact commit found no blocker (LUCY-VAL-003)
	GateProofSignable    = "proof-signable"    // the org's gateway can sign the push's proof with a key not revoked (LUCY-VAL-007)
	GatePublicText       = "public-text"       // the commit messages and the pull request's title and body pass the public-text lint (LUCY-VAL-011)
	GateProofVerified    = "proof-verified"    // merge: lucy's proof of the exact head verifies with a key the org recorded and did not revoke (LUCY-VAL-007)
)

// MergeGates lists every gate a merge needs besides its checks and posture (LUCY-VAL-007): the proof
// of the pull request's exact head, and no blocked path in the diff it proves.
var MergeGates = []string{GateProofVerified, GateBlockedPaths}

// PushGates lists every push gate a cleared push needs.
var PushGates = []string{GateChecksConfigured, GateScansConfigured, GateTreeExact, GateChecksPassed, GateTreeCovered,
	GateBlockedPaths, GatePublicText, GateReviewPassed, GateOwnBranch, GateFastForward, GateTakeover, GateProofSignable}

// ProveGates are the push gates a validation run's proof of a holder flight's head needs (D15):
// every gate about the commit itself. The run's own branch, a fast-forward and the public-text lint
// do not apply: nothing is pushed, and the commits and their messages are the bot's, not lucy's.
var ProveGates = []string{GateChecksConfigured, GateScansConfigured, GateTreeExact, GateChecksPassed, GateTreeCovered,
	GateBlockedPaths, GateReviewPassed, GateTakeover, GateProofSignable}

// Outcome is what a decision says.
type Outcome string

// Outcomes.
const (
	Cleared Outcome = "cleared" // the action may go ahead
	Denied  Outcome = "denied"  // the action must not happen
	Holding Outcome = "holding" // waiting on the owner: cleared only once the owner approves this exact action
)

// Decision is the engine's answer.
type Decision struct {
	Outcome        Outcome  `json:"outcome"`
	Rule           string   `json:"rule"`   // the rule that decided
	Reason         string   `json:"reason"` // why, in one line; {owner} stands for the owner, rendered with the display title
	RuleSetVersion int      `json:"ruleset_version"`
	RuleSetSHA256  string   `json:"ruleset_sha256"`
	ActionSHA256   string   `json:"action_sha256"`            // ActionDigest(request)
	FactsSHA256    string   `json:"facts_sha256"`             // FactsDigest(request kind, facts)
	Tainted        bool     `json:"tainted"`                  // some input came from an untrusted source
	ApprovalsUsed  []string `json:"approvals_used,omitempty"` // the approval decisions a clearance rested on, in the order the rules used them
}
