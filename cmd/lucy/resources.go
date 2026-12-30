package main

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/resourcepolicy"
)

func resourceScope(org, project string) string {
	if project == "" {
		return org
	}
	return org + "/" + project
}

func resourceWindow(w resourcepolicy.Window) string {
	limit := "unlimited"
	if w.Limit > 0 {
		limit = fmt.Sprint(w.Limit)
	}
	forecast := ""
	if w.ProjectedToRunOut {
		forecast = fmt.Sprintf(", runway %s", time.Duration(w.RunwaySeconds)*time.Second)
	}
	return fmt.Sprintf("%d / %s tokens, resets %s%s", w.Used, limit, w.ResetsAt.Format(time.RFC3339), forecast)
}

func writeResources(out io.Writer, r *resourcepolicy.Snapshot) {
	if r == nil {
		return
	}
	fmt.Fprintf(out, "machine_leased: %d\nmachine_concurrency: %d\n", r.MachineLeased, r.MachineConcurrency)
	fmt.Fprintf(out, "resource_scopes[%d]{scope,leased,queued,org_concurrency,project_concurrency,hard_stop,pace_concurrency,defer_non_urgent}:\n", len(r.Scopes))
	for _, s := range r.Scopes {
		fmt.Fprintf(out, "  %s,%d,%d,%d,%d,%s,%d,%t\n", csv(resourceScope(s.Org, s.Project)), s.Leased, s.Queued,
			s.OrgConcurrency, s.Limits.Concurrency, s.HardStop, s.PacedConcurrency, s.DeferNonUrgent)
	}
	fmt.Fprintf(out, "token_windows[%d]{scope,window,used,limit,reset,runway_seconds,projected_to_run_out}:\n", 2*len(r.Scopes))
	for _, s := range r.Scopes {
		for _, entry := range []struct {
			name string
			w    resourcepolicy.Window
		}{{"daily", s.Usage.Daily}, {"weekly", s.Usage.Weekly}} {
			fmt.Fprintf(out, "  %s,%s,%d,%d,%s,%d,%t\n", csv(resourceScope(s.Org, s.Project)), entry.name, entry.w.Used,
				entry.w.Limit, entry.w.ResetsAt.Format(time.RFC3339), entry.w.RunwaySeconds, entry.w.ProjectedToRunOut)
		}
	}
	fmt.Fprintf(out, "session_limits[%d]{scope,turns,context_tokens,wall_seconds,handoffs,handoff_seconds}:\n", len(r.Scopes))
	for _, s := range r.Scopes {
		l := s.Limits
		fmt.Fprintf(out, "  %s,%d,%d,%d,%d,%d\n", csv(resourceScope(s.Org, s.Project)), l.MaxTurns, l.MaxContextTokens,
			l.MaxWallSeconds, l.MaxHandoffs, l.Session().HandoffSeconds)
	}
	var classRows []string
	for _, s := range r.Scopes {
		for _, class := range slices.Sorted(maps.Keys(s.Limits.ChecksByClass)) {
			classRows = append(classRows, fmt.Sprintf("  %s,%s,%s\n", csv(resourceScope(s.Org, s.Project)), csv(class), s.Limits.ChecksByClass[class]))
		}
	}
	if len(classRows) > 0 {
		fmt.Fprintf(out, "class_checks[%d]{scope,class,level}:\n", len(classRows))
		fmt.Fprint(out, strings.Join(classRows, ""))
	}
	fmt.Fprintf(out, "resource_decisions[%d]{scope,run,reason,action}:\n", len(r.Decisions))
	for _, d := range r.Decisions {
		fmt.Fprintf(out, "  %s,%s,%s,%s\n", csv(resourceScope(d.Org, d.Project)), untrusted(d.Run),
			d.Reason, csv(d.Summary()))
	}
}

func (p *tuiPaneText) resources(row int) {
	r := p.m.snap.status.Resources
	switch {
	case row == 0:
		p.field("machine", fmt.Sprintf("%d leases, ceiling %d", r.MachineLeased, r.MachineConcurrency))
		for _, usage := range p.m.snap.status.RoutingUsage {
			p.field(untrusted(resourceScope(usage.Org, usage.Runway)+" "+cmp.Or(usage.Class, "unknown")),
				fmt.Sprintf("%s · %s tokens per PR · %d PRs · %d with unknown usage",
					untrusted(usage.Setting.String()), routingAverage(usage), usage.PullRequests, usage.Unknown))
		}
	case row <= len(r.Scopes):
		s := r.Scopes[row-1]
		p.add(untrusted(resourceScope(s.Org, s.Project)))
		p.field("queue", fmt.Sprintf("%d leased, %d queued", s.Leased, s.Queued))
		p.field("slots", fmt.Sprintf("org %d, project %d", s.OrgConcurrency, s.Limits.Concurrency))
		p.field("daily", resourceWindow(s.Usage.Daily))
		p.field("weekly", resourceWindow(s.Usage.Weekly))
		p.field("stop", untrusted(s.HardStop))
		if s.DeferNonUrgent {
			p.add("Projected to run out before reset. Deferring non-urgent work.")
		}
		if s.PacedConcurrency > 0 {
			p.field("pacing", fmt.Sprintf("%d concurrent", s.PacedConcurrency))
		}
		l := s.Limits
		p.field("session", fmt.Sprintf("%d turns, %d context tokens, %ds wall, %ds handoff, %d handoffs in a row",
			l.MaxTurns, l.MaxContextTokens, l.MaxWallSeconds, l.Session().HandoffSeconds, l.MaxHandoffs))
		for _, class := range slices.Sorted(maps.Keys(l.ChecksByClass)) {
			p.field("checks", untrusted(class+" "+l.ChecksByClass[class]))
		}
		p.add("A zero limit is unlimited.")
	default:
		d := r.Decisions[row-len(r.Scopes)-1]
		p.field("scope", untrusted(resourceScope(d.Org, d.Project)))
		p.field("run", untrusted(d.Run))
		p.field("decision", untrusted(d.Summary()))
	}
}

func routingAverage(u resourcepolicy.RoutingUsage) string {
	if u.Average == nil {
		return "unknown"
	}
	return fmt.Sprintf("%.1f", *u.Average)
}

func writeRoutingUsage(out io.Writer, usage []resourcepolicy.RoutingUsage) {
	if len(usage) == 0 {
		return
	}
	fmt.Fprintf(out, "pilot_tokens_per_merged_pr[%d]{runway,class,setting,pull_requests,known_usage,unknown_usage,average}:\n", len(usage))
	for _, r := range usage {
		fmt.Fprintf(out, "  %s,%s,%s,%d,%d,%d,%s\n", csv(resourceScope(r.Org, r.Runway)), csv(cmp.Or(r.Class, "unknown")),
			csv(r.Setting.String()), r.PullRequests, r.PullRequests-r.Unknown, r.Unknown, routingAverage(r))
	}
}
