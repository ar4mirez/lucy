package takeover

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ar4mirez/lucy/internal/bench"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/shadow"
	"github.com/ar4mirez/lucy/internal/tower"
)

// The shapes of a class: only a ship class is taken over (D17).
const (
	ShapeShip     = "ship"
	ShapeResearch = "research"
	ShapeHold     = "hold"
)

// The checks a takeover makes. A refusal names each one that fails.
const (
	CheckHost           = "host"            // no run is live on the host, whose Pilot could make the call
	CheckOrg            = "org"             // the org has an admitted Airspace
	CheckShape          = "shape"           // the class is a ship class
	CheckHeld           = "held"            // lucy does not hold the class already
	CheckShadow         = "shadow"          // the shadow class is not blocked
	CheckBench          = "bench"           // the bench gate is open, on at least one case
	CheckSandbox        = "sandbox"         // the org has a Sandbox binding that opens
	CheckRunway         = "runway"          // the org configures the Runway
	CheckRepository     = "repository"      // the Runway names a repository, whose remote resolves
	CheckPosture        = "posture"         // the takeover's posture is not looser than the Runway's
	CheckRequiredChecks = "required_checks" // the Runway's forge reports required checks
)

// Refusal is one reason a takeover is refused.
type Refusal struct {
	Check  string // one of the Check constants
	Runway string // the Runway it is about, for a check of one Runway
	Why    string // in lucy's words
}

// Request asks for a takeover.
type Request struct {
	Org, Class string
	Shape      string   // ShapeShip, ShapeResearch or ShapeHold
	Posture    string   // the ceiling: owner, green or client
	Runways    []string // the Runways it covers, by name
	Reason     string   // the owner's
}

// RunwayConfig is a Runway as the daemon's config has it now.
type RunwayConfig struct {
	Repository string // owner/name; empty when the Runway names none (a local fixture, say)
	Remote     string // the repository's remote, resolved
	RemoteErr  error  // why the remote does not resolve
	Branch     string // the branch changes land on
	Posture    string // the posture the Runway sets; empty when it sets none
	PostureErr error  // why the Runway's posture cannot be read
}

// Sources is where a takeover reads its evidence. The shadow report and the bench gate are read
// from Store's projections; the rest is the daemon's.
type Sources struct {
	Store *eventstore.Store
	// Known says whether the org has an admitted Airspace.
	Known func(org string) bool
	// Runway is org's Runway name as configured now, and false when there is none.
	Runway func(org, name string) (RunwayConfig, bool)
	// Sandbox is org's Sandbox binding that opens, and false when it has none.
	Sandbox func(org string) (SandboxEvidence, bool)
	// RequiredChecks reads, from the forge, the checks it requires on rw's branch. It only reads.
	RequiredChecks func(ctx context.Context, org string, rw Runway) ([]string, error)
	// HostRuns are the runs live on the host, of any org. A Pilot there runs as the daemon's uid,
	// which the socket grants every scope, so no takeover is taken while one is live. Nil reads none.
	HostRuns func(ctx context.Context) ([]string, error)
}

// Take checks every piece of a takeover's evidence and, when none fails, records it (Taken) as
// actor. When any fails it records nothing and returns every refusal, in a fixed order: never
// only the first.
func Take(ctx context.Context, src Sources, actor string, req Request) (Record, []Refusal, error) {
	var refused []Refusal
	refuse := func(check, runway, why string, args ...any) {
		refused = append(refused, Refusal{Check: check, Runway: runway, Why: fmt.Sprintf(why, args...)})
	}
	if src.HostRuns != nil {
		live, err := src.HostRuns(ctx)
		if err != nil {
			return Record{}, nil, err
		}
		if len(live) > 0 {
			refuse(CheckHost, "", "runs are live on the host (%s), and a host Pilot runs as the daemon's user and could make this call: take a class over only while no host run is live",
				strings.Join(live[:min(len(live), 5)], ", "))
		}
	}
	if src.Known == nil || !src.Known(req.Org) {
		refuse(CheckOrg, "", "the daemon's config has no admitted Airspace for the org")
	}
	switch req.Shape {
	case ShapeShip:
	case ShapeResearch:
		refuse(CheckShape, "", "the shape is research, not ship: a research class is not taken over, since the benchmark measures validation and a research flight pushes nothing; its gate is designed later")
	case ShapeHold:
		refuse(CheckShape, "", "the shape is hold, not ship: a holder class (bot pull requests) is not taken over, since the shadow replay does not compare holder flights faithfully; its gate is designed later")
	default:
		refuse(CheckShape, "", "the shape %q is not ship", req.Shape)
	}
	prev, had, err := Get(ctx, src.Store, req.Org, req.Class)
	if err != nil {
		return Record{}, nil, err
	}
	if had && prev.State == HandedBack && !prev.HandbackComplete {
		refuse(CheckHeld, "", "the class is still being handed back; finish the handback before taking the class again")
	}
	if had && prev.State == Held {
		refuse(CheckHeld, "", "lucy holds the class already, taken at %s by %s", prev.TakenAt.Format("2006-01-02T15:04:05Z"), prev.TakenBy)
	}
	ev := Evidence{}
	sh, blocked, err := shadowEvidence(ctx, src.Store, req.Org, req.Class)
	switch {
	case errors.Is(err, errNoShadow):
		refuse(CheckShadow, "", "the shadow class is blocked: shadow mode holds no task of the class; import the existing supervisor's tasks of it")
	case err != nil:
		return Record{}, nil, err
	case blocked:
		refuse(CheckShadow, "", "the shadow class is blocked: %d looser, %d not replayed, %d whose replay failed", sh.Looser, sh.NotReplayed, sh.Failed)
	}
	ev.Shadow = sh
	be, why, err := benchEvidence(ctx, src.Store, req.Org, req.Class)
	switch {
	case errors.Is(err, bench.ErrNoCases):
		refuse(CheckBench, "", "the bench gate has no cases: the benchmark holds no case of the class")
	case err != nil:
		return Record{}, nil, err
	case !be.Open:
		refuse(CheckBench, "", "the bench gate is shut: %s", why)
	}
	ev.Bench = be
	if sb, ok := sandbox(src, req.Org); ok {
		ev.Sandbox = sb
	} else {
		refuse(CheckSandbox, "", "the org has no Sandbox binding that opens, so no run's placement in its container can be proven")
	}
	var runways []Runway
	for _, name := range req.Runways {
		var cfg RunwayConfig
		ok := false
		if src.Runway != nil {
			cfg, ok = src.Runway(req.Org, name)
		}
		if !ok {
			refuse(CheckRunway, name, "the org has no Runway %s", name)
			continue
		}
		rw := Runway{Name: name, Repository: cfg.Repository, Remote: cfg.Remote, Branch: cfg.Branch, Posture: cfg.Posture}
		named := cfg.Repository != "" && cfg.RemoteErr == nil
		switch {
		case cfg.Repository == "":
			refuse(CheckRepository, name, "the Runway names no repository: a local fixture is never taken over")
		case cfg.RemoteErr != nil:
			refuse(CheckRepository, name, "the Runway's remote does not resolve: %v", cfg.RemoteErr)
		}
		switch {
		case cfg.PostureErr != nil:
			refuse(CheckPosture, name, "the Runway's posture cannot be read: %v", cfg.PostureErr)
		case cfg.Posture != "" && tower.Stricter(policy.Posture(cfg.Posture), policy.Posture(req.Posture)):
			refuse(CheckPosture, name, "the posture %s is looser than the Runway's %s", req.Posture, cfg.Posture)
		}
		if named {
			checks, err := requiredChecks(ctx, src, req.Org, rw)
			switch {
			case err != nil:
				refuse(CheckRequiredChecks, name, "the Runway's forge reports no required checks on %s: %v", rw.Branch, err)
			case len(checks) == 0:
				refuse(CheckRequiredChecks, name, "the Runway's forge reports no required checks on %s", rw.Branch)
			}
			rw.RequiredChecks = checks
		}
		runways = append(runways, rw)
	}
	if len(refused) > 0 {
		return Record{}, refused, nil
	}
	t := Taken{Org: req.Org, Class: req.Class, Shape: req.Shape, Posture: req.Posture, Runways: runways, Evidence: ev, Reason: req.Reason}
	err = src.Store.Update(ctx, func(tx *eventstore.Tx) error {
		now, ok, err := Get(ctx, tx, req.Org, req.Class)
		if err != nil {
			return err
		}
		if ok != had || ok && now.ChangedSeq != prev.ChangedSeq {
			return ErrChanged
		}
		_, err = tx.Append(ctx, Stream(req.Org, req.Class), eventstore.AnyVersion, actor, t)
		return err
	})
	if err != nil {
		return Record{}, nil, err
	}
	rec, _, err := Get(ctx, src.Store, req.Org, req.Class)
	return rec, nil, err
}

var errNoShadow = errors.New("takeover: no shadow task of the class")

// shadowEvidence is org's class in the shadow report and whether the report blocks its takeover,
// or errNoShadow when it has no task.
func shadowEvidence(ctx context.Context, q shadow.Querier, org, class string) (ShadowEvidence, bool, error) {
	classes, _, err := shadow.Report(ctx, q, org)
	if err != nil {
		return ShadowEvidence{}, false, err
	}
	i := slices.IndexFunc(classes, func(c shadow.ClassReport) bool { return c.Class == class })
	if i < 0 {
		return ShadowEvidence{}, false, errNoShadow
	}
	c := classes[i]
	return ShadowEvidence{Tasks: c.Tasks, Matching: c.Counts[shadow.Matching], Stricter: c.Counts[shadow.Stricter],
		Different: c.Counts[shadow.Different], Looser: c.Counts[shadow.Looser], NotReplayed: c.NotReplayed, Failed: c.Failed,
		Verdict: c.Verdict}, c.Blocked, nil
}

// benchEvidence is org's class under its takeover gate, why the gate is shut when it is, or
// bench.ErrNoCases.
func benchEvidence(ctx context.Context, q bench.Querier, org, class string) (BenchEvidence, string, error) {
	cr, g, open, why, err := bench.Judged(ctx, q, org, class)
	if err != nil && !errors.Is(err, bench.ErrNoCases) {
		return BenchEvidence{}, "", err
	}
	return BenchEvidence{Cases: cr.Cases, Blocking: cr.Blocking, Caught: cr.Caught, CaughtPercent: g.CaughtPercent,
		MinCaught: g.MinCaught, Open: open}, why, err
}

func sandbox(src Sources, org string) (SandboxEvidence, bool) {
	if src.Sandbox == nil {
		return SandboxEvidence{}, false
	}
	return src.Sandbox(org)
}

// requiredChecks is what the Runway's forge requires, each once, sorted.
func requiredChecks(ctx context.Context, src Sources, org string, rw Runway) ([]string, error) {
	if src.RequiredChecks == nil {
		return nil, errors.New("this daemon reads no forge")
	}
	checks, err := src.RequiredChecks(ctx, org, rw)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, c := range checks {
		if c = strings.TrimSpace(c); c != "" && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return out, nil
}

// Get reads through the store or a transaction.
var _ Querier = (*eventstore.Tx)(nil)
