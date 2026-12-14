package sandbox

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Activity says whether an org has work for its container and when it last had any: the runner
// broker (runner.Broker.OrgActivity). busy means a run of the org is queued or leased in its
// container; last is when a run of the org last did something or ended, zero when none has.
type Activity interface {
	OrgActivity(ctx context.Context, org string) (busy bool, last time.Time, err error)
}

// DefaultIdleAfter is how long an org's container may sit with no work before it is stopped.
const DefaultIdleAfter = 30 * time.Minute

// IdleResult is what an idle check of one org came to.
type IdleResult struct {
	Org     string    `json:"org"`
	Running bool      `json:"running"` // the provider reported the container running
	Busy    bool      `json:"busy"`    // a run of the org is queued or live in its container
	Last    time.Time `json:"last"`    // when the org last had work; zero when it never had any
	Idle    bool      `json:"idle"`    // running, not busy, and no work for at least the idle time
	// NotStartedByLucy: the container is running, but it is not one lucy started: lucy has no
	// successful `up` of it since its last successful `down`, or the provider says it started after
	// lucy's last `up` or `restart` finished (someone restarted it), or it does not say when it
	// started. It is left alone as unknown work.
	NotStartedByLucy bool    `json:"not_started_by_lucy,omitempty"`
	Stop             *Result `json:"stop,omitempty"`  // the guarded stop, when it was idle
	Error            string  `json:"error,omitempty"` // why this org could not be checked or stopped
}

// StopIdle stops org's container when it is running and has had no work for at least after
// (DefaultIdleAfter when zero), as of now: only orgs with active work keep a running container
// (LUCY-SBX-001, D3a). The stop is an ordinary guarded `down` asked for by the daemon: it is
// decided by the policy engine on the sessions live in the container, recorded before berth is
// asked, and holds the container while it runs, so a session that started since the check is
// never stopped without the owner's confirmation. Only a container lucy started is stopped: of
// the operations lucy ran on it that succeeded, the latest `up` or `down` must be an `up`, and the
// idle time counts from the later of that `up` and the org's last work. A failed operation does
// not change that, so a failed stop is tried again on the next check. A running container the
// provider says started after lucy's last successful `up` or `restart` was recorded as done was
// restarted by someone else, and one whose start the provider does not report cannot be shown to
// be lucy's: both are left alone like a container lucy did not start (it may hold work lucy does
// not know of). The two clocks are compared as they are, so a provider on another machine must
// keep time with lucy's. A stopped or busy container is left alone too, and nothing is recorded
// for any of these.
func (s *Sandbox) StopIdle(ctx context.Context, org string, act Activity, now time.Time, after time.Duration) (IdleResult, error) {
	res := IdleResult{Org: org}
	if act == nil {
		return res, errors.New("sandbox: StopIdle needs the orgs' activity")
	}
	if after <= 0 {
		after = DefaultIdleAfter
	}
	st, err := s.Status(ctx, org)
	if err != nil {
		return res, err
	}
	res.Running = st.Running
	if !st.Running {
		return res, nil
	}
	h, err := s.history(ctx, org)
	if err != nil {
		return res, err
	}
	if h.started.IsZero() || !startedBy(st, h) {
		res.NotStartedByLucy = true
		return res, nil
	}
	res.Busy, res.Last, err = act.OrgActivity(ctx, org)
	if err != nil {
		return res, fmt.Errorf("sandbox: reading %s's activity: %w", org, err)
	}
	needed := res.Last
	if h.lastStart.After(needed) {
		needed = h.lastStart
	}
	if res.Busy || now.Sub(needed) < after {
		return res, nil
	}
	res.Idle = true
	stop, err := s.Request(ctx, org, OpDown, Daemon("idle"))
	if err != nil {
		return res, err
	}
	res.Stop = &stop
	return res, nil
}

// startedBy reports whether the running container st is the one lucy's latest successful `up` or
// `restart` made: the provider reports when it started, and that is not after lucy recorded the
// operation as done. A start time it does not report, or that does not read, shows nothing.
func startedBy(st Status, h history) bool {
	at, err := time.Parse(time.RFC3339, st.StartedAt)
	return err == nil && !at.After(h.lastStart)
}

// StopIdleOrgs runs StopIdle for each of orgs, the orgs whose Sandbox binding lucy holds: it never
// looks at, or stops, an org it was not given. One org's failure does not stop the others; it is
// in that org's result and in the joined error.
func (s *Sandbox) StopIdleOrgs(ctx context.Context, orgs []string, act Activity, now time.Time, after time.Duration) ([]IdleResult, error) {
	out := make([]IdleResult, 0, len(orgs))
	var errs []error
	for _, org := range orgs {
		r, err := s.StopIdle(ctx, org, act, now, after)
		if err != nil {
			r.Error = capText(err.Error())
			errs = append(errs, fmt.Errorf("%s: %w", org, err))
		}
		out = append(out, r)
	}
	return out, errors.Join(errs...)
}
