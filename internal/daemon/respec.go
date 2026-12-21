package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/pipeline"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/tower"
)

// respec serves flights.respec (issue 290, docs/tech/respec.md): the owner re-specifies a flight in
// flight with the goal and acceptance its Flight resource states in the config the daemon runs on
// (the last applied reload). It records task.respecified under by, and only that: it is refused,
// naming each difference, when the resource's runway, class, closes, delivery, autonomy or shape is
// not the flight's, so the resource's only changes the flight takes are the goal and the acceptance,
// and no autonomy, posture or merge gate is loosened. A reload never does it by itself.
func (h *hostedTower) respec(ctx context.Context, p api.RespecParams, by string) (api.RespecResult, error) {
	h.reloadMu.Lock() // the set cannot be replaced between the checks and the record
	defer h.reloadMu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	cur, ok := h.tw.Spec(p.Flight)
	if !ok || cur.Org != p.Org {
		return api.RespecResult{}, api.FieldError(api.CodeInvalidParams, "flight", "no flight "+p.Org+"/"+p.Flight+"; lucy flights lists them")
	}
	var res *spec.Resource
	for i, r := range h.set.Results {
		if r.Resource != nil && r.Resource.APIVersion == spec.LucyAPIVersion && r.Resource.Kind == "Flight" &&
			r.Resource.Metadata.Namespace == p.Org && r.Resource.Metadata.Name == p.Flight && ready(r) {
			res = h.set.Results[i].Resource
		}
	}
	if res == nil {
		return api.RespecResult{}, api.FieldError(api.CodeInvalidParams, "flight", fmt.Sprintf(
			"no Ready Flight resource %s/%s is admitted in the config the daemon runs on; edit it, run lucy config reload and check lucy config", p.Org, p.Flight))
	}
	if diffs := h.respecDiffs(*res, cur); len(diffs) > 0 {
		return api.RespecResult{}, api.FieldError(api.CodeInvalidParams, "flight", fmt.Sprintf(
			"the Flight resource %s/%s differs from the flight in more than its goal and acceptance: %s; lucy respec changes only the goal and the acceptance, so put the file back or fly a new Flight",
			p.Org, p.Flight, strings.Join(diffs, "; ")))
	}
	goal, _ := res.Spec["goal"].(string)
	acceptance, _ := res.Spec["acceptance"].(string)
	st, changed, err := h.tw.Respecify(ctx, p.Flight, p.Org, goal, acceptance, by)
	switch {
	case errors.Is(err, tower.ErrNoFlight):
		return api.RespecResult{}, api.FieldError(api.CodeInvalidParams, "flight", "no flight "+p.Org+"/"+p.Flight+"; lucy flights lists them")
	case errors.Is(err, tower.ErrNotRespecifiable), errors.Is(err, tower.ErrBadRespec):
		return api.RespecResult{}, api.FieldError(api.CodeInvalidParams, "flight",
			strings.TrimPrefix(err.Error(), "tower: ")+"; lucy flights shows its state")
	case err != nil:
		return api.RespecResult{}, err
	}
	out := api.RespecResult{Flight: st.ID, Org: st.Org, State: string(st.State), Changed: changed, Goal: st.Goal, Acceptance: st.Acceptance}
	if changed {
		out.By = by
		h.log.Info("flight re-specified by the owner", "flight", p.Org+"/"+p.Flight, "by", by)
	}
	return out, nil
}

// respecDiffs says, one line each, what of Flight resource r the flight cur does not fly: everything
// the resource states except its goal and acceptance, which a re-specification replaces.
func (h *hostedTower) respecDiffs(r spec.Resource, cur tower.Spec) []string {
	str := func(k string) string { s, _ := r.Spec[k].(string); return s }
	var out []string
	diff := func(field, config, flies string) {
		if config != flies {
			out = append(out, fmt.Sprintf("%s is %q, the flight's is %q", field, config, flies))
		}
	}
	diff("runway", str("runway"), cur.Project)
	diff("class", str("class"), cur.Class)
	diff("delivery", str("delivery"), cur.Delivery)
	if c := closes(r.Spec["closes"]); !slices.Equal(c, cur.Closes) {
		out = append(out, fmt.Sprintf("closes is %v, the flight's is %v", c, cur.Closes))
	}
	posture, err := flightPosture(h.set, r)
	switch {
	case err != nil:
		out = append(out, "autonomy cannot be resolved: "+err.Error())
	case posture != cur.Posture:
		// A flight is never loosened in flight, and a tightening reload has applied already: a
		// difference is the file asking for another posture than the flight flies.
		out = append(out, fmt.Sprintf("autonomy is %q, the flight's is %q", posture, cur.Posture))
	}
	if cur.Pipeline != nil {
		shape := str("shape")
		if shape == "" {
			shape = pipeline.Ship
		}
		_, name, _ := strings.Cut(cur.Pipeline.Name, "/")
		diff("shape", shape, name)
	}
	return out
}
