package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/autonomy"
	"github.com/ar4mirez/lucy/internal/converge"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/pipeline"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/supervise"
	"github.com/ar4mirez/lucy/internal/takeover"
	"github.com/ar4mirez/lucy/internal/tower"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// The daemon hosts the Tower (m1 slice 7a): it flies the flights in its log and, only when started
// with --dispatch, dispatches the Ready Flights loaded from the config directory, starting their
// Pilots through the runner protocol; its Pilots' questions reach the owner through lucy questions
// and lucy answer. Fixture Flights finish at their local branch.

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

// hostedTower is the Tower the daemon runs. A Tower is not safe for concurrent use: every call
// holds mu, which the API's questions view holds too.
type hostedTower struct {
	tw        *tower.Tower
	mu        sync.Mutex
	log       *slog.Logger
	pipelines *pipeline.Catalog // each org's ship and research Pipelines (LUCY-SPEC-014)
	broker    *runner.Broker    // the runs, for their token use and cost
	store     *eventstore.Store
	worktrees *worktree.Source

	// set is the config the daemon runs on: the last load with no refused resource (or the
	// start's), guarded by mu. Reloads replace it (reload, under reloadMu).
	set *spec.Set
	// last is the last reload's outcome when it was not applied, guarded by mu.
	last     api.ReloadOutcome
	reloadMu sync.Mutex
	// supervision is the orgs that opt into supervision, by rules, models or both, in the config the
	// daemon runs on, guarded by mu, for status.get.
	supervision map[string]supervise.Config
	async       *asyncSupervisor
	// dispatching and gate are the daemon's dispatch switch and takeover gate (D17), which an
	// adoption passes like any dispatch. gate resolves the Ask's Remote itself.
	dispatching bool
	gate        func(ctx context.Context, a takeover.Ask) error
}

// asyncSupervisor asks the supervisor's rules in the Tower's step and its models off it: the Tower steps under mu, and a
// model call takes seconds. The Tower asks it once per question; it answers at once with no
// proposal, calls the model in the background, and hands what it proposes to Tower.Propose, which
// records it only while that same question is still open (LUCY-RUN-010).
type asyncSupervisor struct {
	ctx context.Context // the daemon's: its end stops every call
	sup *supervise.Supervisor
	h   *hostedTower
	wg  sync.WaitGroup
}

// ProposeAnswer implements tower.Supervisor.
func (a *asyncSupervisor) ProposeAnswer(ctx context.Context, e tower.Escalation) (tower.Proposal, bool, error) {
	// The rules are deterministic and call nothing: they decide in the step.
	p, out, err := a.sup.Rules(ctx, e)
	if err != nil || out != supervise.Unmatched {
		return p, out == supervise.Proposed, err
	}
	if !a.sup.ModelsFor(e.Org) {
		return tower.Proposal{}, false, nil
	}
	a.wg.Go(func() {
		p, ok, err := a.sup.AskModels(a.ctx, e)
		if err != nil {
			a.h.log.Warn("the supervisor could not propose an answer", "flight", e.Flight, "err", err)
		}
		if !ok || a.ctx.Err() != nil {
			return
		}
		a.h.mu.Lock()
		err = a.h.tw.Propose(a.ctx, e, p)
		a.h.mu.Unlock()
		if err != nil {
			a.h.log.Info("the supervisor's proposal was not recorded", "flight", e.Flight, "err", err)
		}
	})
	return tower.Proposal{}, false, nil
}

// wait waits for the supervisor's calls in flight, which end with the daemon's context.
func (h *hostedTower) waitSupervisor() {
	h.async.wg.Wait()
}

// admitsOrg reports whether the config the daemon runs on admits an Airspace for org: shadow mode
// records no other org's tasks.
func (h *hostedTower) admitsOrg(org string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.set.Admitted() {
		if r.APIVersion == spec.LucyAPIVersion && r.Kind == "Airspace" && r.Metadata.Name == org {
			return true
		}
	}
	return false
}

// supervisorUsage is each opted-in org's supervisor tokens today against its daily budget, and
// whether its models are asked: the daemon was started with --supervise and the org names them.
func (h *hostedTower) supervisorUsage(ctx context.Context, store *eventstore.Store, armed bool) ([]api.SupervisorUsage, error) {
	h.mu.Lock()
	orgs := make([]supervise.Config, 0, len(h.supervision))
	for _, c := range h.supervision {
		orgs = append(orgs, c)
	}
	h.mu.Unlock()
	slices.SortFunc(orgs, func(a, b supervise.Config) int { return strings.Compare(a.Org, b.Org) })
	day := supervise.Day(time.Now())
	out := make([]api.SupervisorUsage, 0, len(orgs))
	for _, c := range orgs {
		used, err := supervise.Used(ctx, store, c.Org, day)
		if err != nil {
			return nil, err
		}
		out = append(out, api.SupervisorUsage{Org: c.Org, Armed: armed && c.UsesModels(), Day: day, Tokens: used, DailyTokens: c.DailyTokens,
			Route: c.Route})
	}
	return out, nil
}

// ErrTakeoverGate refuses to dispatch, check out, push, prove or merge a Flight on a real
// repository, or to call its forge, unless the takeover record lets its class through (D17): a
// local fixture, whose remote is a file:// URL or absolute path under lucy's data directory or
// the system temp directory, passes as it always has; a real remote passes only for a class lucy
// holds on that Runway, at the remote recorded when it was taken. Container placement is a further
// precondition, not the key.
var ErrTakeoverGate = errors.New("daemon: the takeover gate is closed")

// ConditionDispatched is the condition the daemon adds to every admitted Ready Flight it loads:
// whether the hosted Tower flies it, and if not, why.
const ConditionDispatched = "Dispatched"

// Reasons a Dispatched condition gives.
const (
	ReasonDispatched       = "Dispatched"
	ReasonInFlight         = "InFlight"
	ReasonDispatchDisabled = "DispatchDisabled"
	ReasonTakeoverGate     = "TakeoverGate"
	ReasonNameInUse        = "NameInUse"
	ReasonFinished         = "Finished"
	ReasonDispatchFailed   = "DispatchFailed"
	ReasonPipelineInvalid  = "PipelineInvalid" // the org's Pipeline of the Flight's shape is invalid; the built-in one never stands in
	// ReasonAutonomyInvalid: the Flight's posture cannot be set: its Runway names an AutonomyPolicy or
	// level lucy cannot fly, or the Flight's autonomy would loosen its Runway's (LUCY-POL-005).
	ReasonAutonomyInvalid = "AutonomyInvalid"
	// ReasonWorktreePoolInvalid: the org's WorktreePool cannot be accepted (LUCY-SPEC-017); lucy's
	// own pool defaults never stand in for it.
	ReasonWorktreePoolInvalid = "WorktreePoolInvalid"
)

// fixtureGate refuses remote unless it is a local fixture: a file:// URL or an absolute path that,
// with symlinks resolved, is under lucy's data directory or the system temp directory. A real
// remote is the takeover record's to let through (takeoverGates); host placement stays for
// fixtures only (D16).
func fixtureGate(remote string) error {
	_, err := fixturePath(remote)
	return err
}

// fixturePath returns the checked local path itself, so Git never receives the URL spelling or
// a symlink from the Runway.
func fixturePath(remote string) (string, error) {
	p := remote
	if strings.HasPrefix(remote, "file://") {
		u, err := url.Parse(remote)
		if err == nil && u.Host == "" && u.User == nil && !u.ForceQuery && u.RawQuery == "" && u.Fragment == "" {
			p = u.Path
		}
	}
	if !filepath.IsAbs(p) || strings.Contains(p, "::") {
		return "", fmt.Errorf("%w: the remote %q is not a local fixture", ErrTakeoverGate, remote)
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil || !filepath.IsAbs(real) || strings.Contains(real, "::") {
		return "", fmt.Errorf("%w: the remote %q is not a local fixture", ErrTakeoverGate, remote)
	}
	roots := []string{os.TempDir()}
	if data, err := eventstore.DataDir(); err == nil {
		roots = append(roots, data)
	}
	for _, root := range roots {
		r, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		if rel, err := filepath.Rel(r, real); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return real, nil
		}
	}
	return "", fmt.Errorf("%w: the remote %q is not under lucy's data directory or the system temp directory", ErrTakeoverGate, remote)
}

// startTower opens the Tower on the daemon's store and broker, rebuilding every flight from the
// log. When dispatch is on, it dispatches every Ready Flight the set holds that it does not fly
// yet and that gate lets through; either way it adds each Ready Flight's Dispatched condition to
// set, which the daemon then records.
func startTower(ctx context.Context, store *eventstore.Store, broker *runner.Broker, set *spec.Set, pipelines *pipeline.Catalog, poll time.Duration, log *slog.Logger,
	dispatch bool, gate func(ctx context.Context, a takeover.Ask) error, sup *supervise.Supervisor, proofs tower.Proofs, forge tower.Forge,
	worktrees *worktree.Source, takeovers tower.Takeover) (*hostedTower, error) {
	cfg := tower.Config{Store: store, Runtime: runner.Runtime{Broker: broker}, Forge: forge, Proofs: proofs, Takeover: takeovers,
		Clock: wallClock{}, PollInterval: poll,
		Refusal: forgeRefusal, RepositoryOf: worktrees.RepositoryOf}
	async := &asyncSupervisor{ctx: ctx, sup: sup}
	cfg.Supervisor = async
	tw, err := tower.New(ctx, cfg)
	if err != nil {
		return nil, err
	}
	h := &hostedTower{tw: tw, log: log, pipelines: pipelines, set: set, broker: broker, supervision: supervise.Configs(set.Admitted()),
		async: async, dispatching: dispatch, gate: gate, store: store, worktrees: worktrees}
	async.h = h
	if err := h.recoverHandbacks(ctx); err != nil {
		return nil, err
	}
	h.dispatch(ctx, set, dispatch, gate)
	h.tighten(ctx, set)
	return h, nil
}

// dispatch decides, for every admitted Flight whose Ready condition is True, whether the Tower
// flies it, and records why as its Dispatched condition, whether or not dispatch is on. A Flight
// that is not Ready is never dispatched (LUCY-SPEC-012). Without dispatch on, none is. A Flight the Tower flies already, by
// its name, in its namespace and runway, was dispatched by an earlier start, unless it is
// finished; one whose name a flight of another org or runway holds is not dispatched.
func (h *hostedTower) dispatch(ctx context.Context, set *spec.Set, enabled bool, gate func(ctx context.Context, a takeover.Ask) error) {
	pools := worktree.PoolErrors(set.Results)
	bases := map[string]string{}
	fixtures := map[string]bool{}
	for _, r := range set.Admitted() {
		if r.APIVersion == spec.LucyAPIVersion && r.Kind == "Runway" {
			b, _ := r.Spec["defaultBranch"].(string)
			key := r.Metadata.Namespace + "/" + r.Metadata.Name
			bases[key] = b
			_, fixtures[key] = r.Spec["fixtureRemote"]
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, res := range set.Results {
		r := res.Resource
		if r == nil || r.APIVersion != spec.LucyAPIVersion || r.Kind != "Flight" || !ready(res) {
			continue
		}
		mark := func(status spec.ConditionStatus, reason, message string) {
			set.Results[i].Conditions = append(set.Results[i].Conditions,
				spec.Condition{Type: ConditionDispatched, Status: status, Reason: reason, Message: message})
		}
		str := func(k string) string { s, _ := r.Spec[k].(string); return s }
		org, project := r.Metadata.Namespace, str("runway")
		class := h.configuredFlightClass(r)
		if class != "" {
			rec, _, err := takeover.Get(ctx, h.store, org, class)
			switch {
			case err != nil:
				h.log.Warn("flight not dispatched: the takeover record could not be read", "flight", r.ID(), "err", err)
				mark(spec.False, ReasonTakeoverGate, "the takeover record could not be read")
				continue
			case rec.State == takeover.HandedBack:
				h.markHandedBack(&set.Results[i])
				continue
			}
		}
		if f, ok := h.tw.Flight(r.Metadata.Name); ok {
			if f.Org != org || f.Project != project {
				h.log.Warn("flight not dispatched: its name is in use", "flight", r.ID(), "in_use_by", f.Org+"/"+f.ID, "runway", f.Project, "state", f.State)
				mark(spec.False, ReasonNameInUse, fmt.Sprintf("the name is in use by flight %s of org %s, runway %s (%s); give the Flight a new name", f.ID, f.Org, f.Project, f.State))
				continue
			}
			if f.State.Final() {
				h.log.Warn("flight not dispatched: a finished flight has its name", "flight", r.ID(), "state", f.State)
				mark(spec.False, ReasonFinished, fmt.Sprintf("flight %s is %s; a new Flight needs a new name", f.ID, f.State))
				continue
			}
			// A flight in flight goes on through its checkout, push and proof while its class is held
			// or suspended (D17).
			if err := gate(ctx, takeover.Ask{Org: org, Runway: project, Class: f.Class, Stage: takeover.StageCheckout}); err != nil {
				h.log.Warn("flight in the log refused at the takeover gate", "flight", r.ID(), "err", err)
				mark(spec.False, ReasonTakeoverGate, err.Error())
				continue
			}
			mark(spec.True, ReasonInFlight, "the Tower is flying it from its log")
			continue
		}
		if !enabled {
			mark(spec.False, ReasonDispatchDisabled, "the daemon dispatches no Flight unless it is started with --dispatch")
			continue
		}
		s := tower.Spec{ID: r.Metadata.Name, Org: org, Project: project, Goal: str("goal"),
			Base: bases[org+"/"+project], Delivery: str("delivery"), Fixture: fixtures[org+"/"+project],
			Posture: policy.Posture(str("autonomy")), Acceptance: str("acceptance"), Closes: closes(r.Spec["closes"]), Class: str("class")}
		shape := str("shape")
		if shape == "" {
			shape = pipeline.Ship
		}
		posture, err := flightPosture(set, *r)
		if err != nil {
			h.log.Warn("flight not dispatched: its posture cannot be set", "flight", r.ID(), "err", err)
			mark(spec.False, ReasonAutonomyInvalid, err.Error())
			continue
		}
		s.Posture = posture
		// A new dispatch: on a real repository only in a class lucy holds, whose evidence is
		// checked again (D17), with a shape and posture its takeover allows.
		if err := gate(ctx, takeover.Ask{Org: org, Runway: project, Class: s.Class, Stage: takeover.StageDispatch,
			Shape: shape, Posture: posture}); err != nil {
			h.log.Warn("flight not dispatched", "flight", r.ID(), "err", err)
			mark(spec.False, ReasonTakeoverGate, err.Error())
			continue
		}
		if err := pools[org]; err != nil {
			h.log.Warn("flight not dispatched: its org's WorktreePool is invalid", "flight", r.ID(), "err", err)
			mark(spec.False, ReasonWorktreePoolInvalid, err.Error())
			continue
		}
		p, err := h.pipelines.For(org, shape)
		if errors.Is(err, pipeline.ErrNoPipeline) {
			mark(spec.False, ReasonDispatchFailed, fmt.Sprintf("no %s Pipeline", shape))
			continue
		}
		if err != nil {
			h.log.Warn("flight not dispatched: its Pipeline is invalid", "flight", r.ID(), "err", err)
			mark(spec.False, ReasonPipelineInvalid, err.Error())
			continue
		}
		s.Pipeline = towerPipeline(p)
		if err := h.tw.Dispatch(ctx, s); err != nil {
			h.log.Warn("flight not dispatched", "flight", r.ID(), "err", err)
			mark(spec.False, ReasonDispatchFailed, err.Error())
			continue
		}
		h.log.Info("flight dispatched", "flight", r.ID())
		mark(spec.True, ReasonDispatched, "the Tower flies it")
	}
}

// Adopt adopts pull request pr of Runway org/runway as a holder flight, by the owner's word only
// (D15): the Tower dispatches it, with no Pilot, under the Runway's own posture, base and ship
// Pipeline, when its author is one of the Runway's bots (spec.bots). Like any dispatch it needs the
// daemon started with --dispatch and passes the takeover gate. The flight's id is
// adopt-<org>-<runway>-<pr>. class is its task class (D17), empty for none, which the caller has
// checked.
func (h *hostedTower) Adopt(ctx context.Context, org, runway string, pr int, class string) (tower.Status, error) {
	if !h.dispatching {
		return tower.Status{}, api.NewError(api.CodeUnavailable, "this daemon dispatches no flight: start it with --dispatch to adopt a pull request")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	policies := map[string]spec.Resource{}
	var rw *spec.Resource
	for _, r := range h.set.Admitted() {
		switch {
		case r.APIVersion == spec.CoreAPIVersion && r.Kind == "AutonomyPolicy":
			policies[r.Metadata.Namespace+"/"+r.Metadata.Name] = r
		case r.APIVersion == spec.LucyAPIVersion && r.Kind == "Runway" && r.Metadata.Namespace == org && r.Metadata.Name == runway:
			rw = &r
		}
	}
	if rw == nil {
		return tower.Status{}, api.NewError(api.CodeInvalidParams, fmt.Sprintf("no Runway %s/%s is admitted; lucy config shows the Runways", org, runway))
	}
	if _, fixture := rw.Spec["fixtureRemote"]; fixture {
		return tower.Status{}, api.NewError(api.CodeInvalidParams, "a fixture Runway delivers a local branch and has no pull requests")
	}
	var bots []string
	if list, ok := rw.Spec["bots"].([]any); ok {
		for _, b := range list {
			if s, ok := b.(string); ok && s != "" {
				bots = append(bots, s)
			}
		}
	}
	if len(bots) == 0 {
		return tower.Status{}, api.NewError(api.CodeInvalidParams, fmt.Sprintf("Runway %s/%s allows no bot's pull request: name the authors under its spec's bots", org, runway))
	}
	posture, sets, err := autonomy.RunwayPosture(*rw, policies)
	if err != nil {
		return tower.Status{}, api.NewError(api.CodeInvalidParams, err.Error())
	}
	if !sets {
		return tower.Status{}, api.NewError(api.CodeInvalidParams, fmt.Sprintf("Runway %s/%s states no autonomy posture, which a holder flight is flown under", org, runway))
	}
	if h.gate != nil {
		if err := h.gate(ctx, takeover.Ask{Org: org, Runway: runway, Class: class, Stage: takeover.StageDispatch,
			Shape: takeover.ShapeHold, Posture: posture}); err != nil {
			return tower.Status{}, api.NewError(api.CodeInvalidParams, err.Error())
		}
	}
	p, err := h.pipelines.For(org, pipeline.Ship)
	if err != nil {
		return tower.Status{}, api.NewError(api.CodeInvalidParams, "the org's ship Pipeline: "+err.Error())
	}
	base, _ := rw.Spec["defaultBranch"].(string)
	id := fmt.Sprintf("adopt-%s-%s-%d", org, runway, pr)
	err = h.tw.Adopt(ctx, tower.Spec{ID: id, Org: org, Project: runway, Base: base, Posture: posture, Pipeline: towerPipeline(p), Class: class}, pr, bots)
	if errors.Is(err, tower.ErrNotAdoptable) {
		return tower.Status{}, api.NewError(api.CodeInvalidParams, err.Error())
	}
	if err != nil {
		return tower.Status{}, err
	}
	h.log.Info("pull request adopted", "flight", id, "org", org, "runway", runway, "pr", pr)
	st, _ := h.tw.Flight(id)
	return st, nil
}

func ready(res spec.Result) bool {
	for _, c := range res.Conditions {
		if c.Type == spec.ConditionReady {
			return c.Status == spec.True
		}
	}
	return false
}

// run runs the Tower's converge loop until ctx ends (LUCY-SPEC-008): it steps every flight when the
// log changes (a Pilot's heartbeat, an answer, an approval), at least every poll interval while a
// flight is active (to watch what the log does not carry: the forge, a Pilot's silence). A flight
// whose step fails backs off on its own (tower.FlightError), so it never delays the others; only a
// failure of the loop itself backs off the whole Tower.
func (h *hostedTower) run(ctx context.Context, store *eventstore.Store, poll time.Duration) {
	converge.Run(ctx, towerLoop{h}, store, converge.Options{Resync: max(poll, converge.DefaultResync),
		MinInterval: min(poll, converge.DefaultMinInterval), Log: h.log})
}

// towerLoop is the Tower's converge loop body. A Tower step is level-triggered: each flight acts on
// the state it rebuilt from the log and what the runtime and forge report now, and records only
// what changed.
type towerLoop struct{ h *hostedTower }

func (towerLoop) Name() string { return "tower" }

func (l towerLoop) Reconcile(ctx context.Context) (time.Time, error) {
	err := l.h.step(ctx)
	l.h.mu.Lock()
	next, active := l.h.tw.NextWake()
	l.h.mu.Unlock()
	if !active {
		next = time.Time{}
	}
	return next, err
}

// step steps the Tower once. It logs each flight's failed step, which backs off that flight alone,
// and returns only errors that are not one flight's. Permanent forge refusals do not count as
// step failures (Config.Refusal).
func (h *hostedTower) step(ctx context.Context) error {
	h.reloadMu.Lock()
	defer h.reloadMu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.recoverHandbacks(ctx); err != nil {
		return err
	}
	err := h.tw.Step(ctx)
	if err == nil || ctx.Err() != nil {
		return nil
	}
	errs := []error{err}
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		errs = j.Unwrap()
	}
	var kept []error
	for _, e := range errs {
		var fe *tower.FlightError
		if errors.As(e, &fe) {
			h.log.Warn("flight step failed; retrying it after a backoff", "flight", fe.Flight, "err", fe.Err, "failures", fe.Failures, "backoff", fe.Backoff)
			continue
		}
		kept = append(kept, e)
	}
	return errors.Join(kept...)
}

// towerPipeline is what the Tower takes from a Pipeline: how many lost Pilots it replaces, whether
// every merge needs the owner, and what an approval timeout does. None approves a merge.
func towerPipeline(p pipeline.Policy) *tower.Pipeline {
	out := &tower.Pipeline{Name: p.Namespace + "/" + p.Name, MaxRestarts: p.Pilot.MaxRetries,
		ApprovalRequired: p.Merge.Required, ApprovalTimeout: p.Merge.Timeout}
	switch p.Merge.OnTimeout {
	case pipeline.OnTimeoutAbort:
		out.OnTimeout = tower.OnTimeoutAbort
	}
	return out
}

// flights lists the admitted Flights of set, sorted by org and name, with their Ready and
// Dispatched conditions and the Tower's state of each flight it flies under the Flight's name and
// org (LUCY-SPEC-017).
func (h *hostedTower) flights() []api.FlightInfo {
	var usage map[string]runner.FlightUsage
	if h.broker != nil {
		var err error
		if usage, err = h.broker.FlightsUsage(context.Background()); err != nil {
			h.log.Warn("could not read the flights' token use", "err", err)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	set := h.set
	cond := func(res spec.Result, typ string) api.ConditionInfo {
		c, ok := res.Condition(typ)
		if !ok {
			return api.ConditionInfo{}
		}
		return api.ConditionInfo{Type: c.Type, Status: string(c.Status), Reason: c.Reason, Message: c.Message, LastTransitionTime: c.LastTransitionTime}
	}
	var out []api.FlightInfo
	for _, res := range set.Results {
		r := res.Resource
		if r == nil || r.APIVersion != spec.LucyAPIVersion || r.Kind != "Flight" {
			continue
		}
		str := func(k string) string { s, _ := r.Spec[k].(string); return s }
		f := api.FlightInfo{Org: r.Metadata.Namespace, Name: r.Metadata.Name, Goal: str("goal"), Acceptance: str("acceptance"), Shape: str("shape"),
			Runway: str("runway"), Ready: cond(res, spec.ConditionReady), Dispatched: cond(res, ConditionDispatched),
			Warnings: resourcepolicy.RiskWarnings(r.Metadata.Labels)}
		if f.Shape == "" {
			f.Shape = pipeline.Ship
		}
		if st, ok := h.tw.Flight(r.Metadata.Name); ok && st.Org == f.Org && st.Project == f.Runway {
			f.Autonomy, f.State, f.Reason, f.StepError, f.RetryAt = string(st.Posture), string(st.State), st.Reason, st.StepError, st.RetryAt.UTC()
			f.Report, f.Class, f.Waiting = st.Report, st.Class, st.Waiting
			// What the flight flies on, which an edit of its file changes only through lucy respec.
			f.Goal, f.Acceptance, f.RespecBy, f.RespecAt = st.Goal, st.Acceptance, st.RespecifiedBy, st.RespecifiedAt.UTC()
			if st.RespecifiedAt.IsZero() {
				f.RespecAt = time.Time{}
			}
		} else {
			f.Class = str("class")
			if p, err := flightPosture(set, *r); err == nil {
				f.Autonomy = string(p)
			}
		}
		if u, ok := usage[f.Org+"/"+f.Name]; ok {
			f.Runs, f.CostMicros = u.Runs, u.CostMicros
			if u.LatestRun != "" {
				f.LatestRun, f.RunState, f.Routing = f.Org+"/"+u.LatestRun, string(u.LatestState), u.Routing
			}
			f.Tokens = api.Tokens{Input: u.Tokens.Input, Output: u.Tokens.Output, CacheRead: u.Tokens.CacheRead, CacheWrite: u.Tokens.CacheWrite}
		}
		out = append(out, f)
	}
	// A holder flight has no Flight resource: lucy flights adopt dispatched it (D15).
	for _, st := range h.tw.Flights() {
		if st.Adopted == nil {
			continue
		}
		f := api.FlightInfo{Org: st.Org, Name: st.ID, Goal: "hold pull request #" + strconv.Itoa(st.Adopted.PR), Shape: "hold", Runway: st.Project,
			Autonomy: string(st.Posture), State: string(st.State), Reason: st.Reason, StepError: st.StepError, RetryAt: st.RetryAt.UTC(),
			Adopted:    st.Adopted.PR,
			Class:      st.Class,
			Ready:      api.ConditionInfo{Type: spec.ConditionReady, Status: string(spec.True), Reason: "Adopted", Message: "adopted by the owner: the pull request is its delivery"},
			Dispatched: api.ConditionInfo{Type: ConditionDispatched, Status: string(spec.True), Reason: ReasonDispatched, Message: "the Tower flies it"}}
		if st.Reason == tower.GroundHandback {
			f.Dispatched = api.ConditionInfo{Type: ConditionDispatched, Status: string(spec.False), Reason: ReasonTakeoverGate, Message: takeover.HandbackWhy}
		}
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b api.FlightInfo) int { return cmp.Or(cmp.Compare(a.Org, b.Org), cmp.Compare(a.Name, b.Name)) })
	return out
}

// flightPosture is the posture Flight f is flown under: its Runway's, from the AutonomyPolicy level
// the Runway names (or clientConfirms), tightened by the Flight's own autonomy, which may never
// loosen it; or the Flight's own when its Runway sets none (LUCY-POL-005).
func flightPosture(set *spec.Set, f spec.Resource) (policy.Posture, error) {
	runwayName, _ := f.Spec["runway"].(string)
	own, _ := f.Spec["autonomy"].(string)
	policies := map[string]spec.Resource{}
	var runway *spec.Resource
	for _, r := range set.Admitted() {
		switch {
		case r.APIVersion == spec.CoreAPIVersion && r.Kind == "AutonomyPolicy":
			policies[r.Metadata.Namespace+"/"+r.Metadata.Name] = r
		case r.APIVersion == spec.LucyAPIVersion && r.Kind == "Runway" && r.Metadata.Namespace == f.Metadata.Namespace && r.Metadata.Name == runwayName:
			runway = &r
		}
	}
	if runway == nil {
		return policy.Posture(own), nil // readiness refuses a Flight without its Runway
	}
	rp, sets, err := autonomy.RunwayPosture(*runway, policies)
	if err != nil {
		return "", err
	}
	return autonomy.Effective(rp, sets, policy.Posture(own))
}

// tighten moves every flight in flight to a stricter posture when the config now asks for one
// (LUCY-POL-005): its Runway's AutonomyPolicy level was demoted, or its Flight's own autonomy
// tightened. A flight whose posture can no longer be resolved from the config moves to owner: its
// Runway is gone or refused, its Runway's AutonomyPolicy can no longer be read, or neither its
// Runway nor its Flight states a posture any more. A flight is never loosened in flight: a
// promotion applies only to flights dispatched after it.
func (h *hostedTower) tighten(ctx context.Context, set *spec.Set) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	policies := map[string]spec.Resource{}
	runways := map[string]spec.Resource{}
	flights := map[string]spec.Resource{}
	for _, r := range set.Admitted() {
		id := r.Metadata.Namespace + "/" + r.Metadata.Name
		switch {
		case r.APIVersion == spec.CoreAPIVersion && r.Kind == "AutonomyPolicy":
			policies[id] = r
		case r.APIVersion == spec.LucyAPIVersion && r.Kind == "Runway":
			runways[id] = r
		case r.APIVersion == spec.LucyAPIVersion && r.Kind == "Flight":
			flights[id] = r
		}
	}
	for _, st := range h.tw.Flights() {
		if st.State.Final() {
			continue
		}
		var own policy.Posture
		if f, ok := flights[st.Org+"/"+st.ID]; ok {
			s, _ := f.Spec["autonomy"].(string)
			own = policy.Posture(s)
		}
		to, why := policy.Posture(""), ""
		if rw, ok := runways[st.Org+"/"+st.Project]; !ok {
			to, why = policy.PostureOwner, fmt.Sprintf("its Runway %s/%s can no longer be read", st.Org, st.Project)
		} else {
			rp, sets, err := autonomy.RunwayPosture(rw, policies)
			switch {
			case err != nil:
				to, why = policy.PostureOwner, "its Runway's autonomy can no longer be read: "+err.Error()
			case sets:
				to, why = rp, fmt.Sprintf("its Runway %s/%s now sets %s", st.Org, st.Project, rp)
			case own == "":
				to, why = policy.PostureOwner, fmt.Sprintf("nothing states its posture any more: its Runway %s/%s sets none and its Flight none", st.Org, st.Project)
			}
		}
		if tower.Stricter(own, to) {
			to, why = own, "its Flight's autonomy is now "+string(own)
		}
		if to == "" {
			continue
		}
		done, err := h.tw.Tighten(ctx, st.ID, to, why)
		switch {
		case err != nil:
			h.log.Warn("could not tighten a flight's posture", "flight", st.Org+"/"+st.ID, "to", to, "err", err)
		case done:
			n++
			h.log.Info("flight's posture tightened", "flight", st.Org+"/"+st.ID, "to", to, "why", why)
		}
	}
	return n
}

// reload loads the config directory again and re-runs admission, without a restart
// (LUCY-POL-005). A load with no refused resource replaces the config the daemon runs on: its
// statuses are recorded, its Ready Flights dispatched (with dispatch on) and its flights in flight
// tightened. A load with refused resources changes nothing but the strictening rules: flights in
// flight still move to their Runways' stricter postures, and to owner where a Runway or its
// AutonomyPolicy became invalid or vanished; the last good config stays for everything else. A
// loosening is never applied to a flight in flight. A directory that cannot be read, or no longer
// exists, fails the reload: the last good config stays whole.
func (h *hostedTower) reload(ctx context.Context, store *eventstore.Store, dir string, enabled bool, gate func(ctx context.Context, a takeover.Ask) error,
	refresh func(set spec.Set) error) (api.ReloadResult, error) {
	h.reloadMu.Lock()
	defer h.reloadMu.Unlock()
	return h.reloadLocked(ctx, store, dir, enabled, gate, refresh)
}

// reloadLocked is reload, under reloadMu, which the caller holds.
func (h *hostedTower) reloadLocked(ctx context.Context, store *eventstore.Store, dir string, enabled bool, gate func(ctx context.Context, a takeover.Ask) error,
	refresh func(set spec.Set) error) (api.ReloadResult, error) {
	next, dir, err := readResources(dir)
	if err != nil {
		return h.reloadFailed(ctx, store, dir, err)
	}
	if next.Invalid() > 0 {
		out := api.ReloadResult{Tightened: h.tighten(ctx, &next)}
		for _, r := range next.Results {
			if !r.Valid() {
				c, _ := r.Condition(spec.ConditionValid)
				out.Refused = append(out.Refused, fmt.Sprintf("%s: %s: %s", r.Source, c.Reason, c.Message))
			}
		}
		h.setLastReload(api.ReloadOutcome{Outcome: "refused", Refused: len(out.Refused), At: reloadTime()})
		h.log.Warn("config reload refused: the last good config stays, but for the strictening rules",
			"refused", len(out.Refused), "tightened", out.Tightened)
		return out, nil
	}
	if err := refresh(next); err != nil {
		return api.ReloadResult{}, err
	}
	h.dispatch(ctx, &next, enabled, gate)
	out := api.ReloadResult{Applied: true, Tightened: h.tighten(ctx, &next)}
	h.mu.Lock()
	h.set = &next
	h.last = api.ReloadOutcome{}
	h.mu.Unlock()
	if err := recordResources(ctx, store, next, h.log); err != nil {
		return out, err
	}
	return out, nil
}

// maxReloadReason caps the reason a failed reload records.
const maxReloadReason = 512

// reloadFailed records a reload that could not read the config directory, missing or not: nothing
// is known about the new config, so the last good one stays whole, with no flight tightened and no
// resource recorded as removed.
func (h *hostedTower) reloadFailed(ctx context.Context, store *eventstore.Store, dir string, cause error) (api.ReloadResult, error) {
	reason := cause.Error()
	if len(reason) > maxReloadReason {
		reason = strings.ToValidUTF8(reason[:maxReloadReason], "")
	}
	h.setLastReload(api.ReloadOutcome{Outcome: "failed", Reason: reason, At: reloadTime()})
	h.log.Warn("config reload failed: the last good config stays whole", "dir", dir, "err", cause)
	if _, err := store.Append(ctx, DaemonStream, eventstore.AnyVersion, "daemon", ConfigReloadFailed{Dir: dir, Reason: reason}); err != nil {
		return api.ReloadResult{}, fmt.Errorf("daemon: record the failed reload: %w", err)
	}
	return api.ReloadResult{Failed: reason}, nil
}

func (h *hostedTower) setLastReload(o api.ReloadOutcome) {
	h.mu.Lock()
	h.last = o
	h.mu.Unlock()
}

// lastReloadOutcome is the last reload's outcome when it was not applied; zero when it was, or
// when the daemon has not reloaded.
func (h *hostedTower) lastReloadOutcome() api.ReloadOutcome {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.last
}

func reloadTime() string { return time.Now().UTC().Format(time.RFC3339) }

// closes reads a Flight's spec.closes: the issue numbers, as the schema admitted them.
func closes(v any) []int {
	list, _ := v.([]any)
	var out []int
	for _, e := range list {
		if n, ok := e.(json.Number); ok {
			if i, err := n.Int64(); err == nil && i > 0 && i < 1e9 {
				out = append(out, int(i))
			}
		}
	}
	return out
}
