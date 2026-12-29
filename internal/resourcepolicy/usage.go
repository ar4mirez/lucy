package resourcepolicy

import (
	"context"
	"database/sql"
	"time"
)

// Window is a token allowance in a UTC calendar window.
type Window struct {
	Used              int64     `json:"used"`
	Limit             int64     `json:"limit"`
	ResetsAt          time.Time `json:"resets_at"`
	RunwaySeconds     int64     `json:"runway_seconds"`
	ProjectedToRunOut bool      `json:"projected_to_run_out"`
}

// Usage is the org's recorded usage against a set of effective allowances.
type Usage struct {
	Daily  Window `json:"daily"`
	Weekly Window `json:"weekly"`
}

// ReadUsage adds the worker's existing usage events to the existing org-day model totals.
// The latter include the supervisor, review and docs calls. A review outcome describes those
// charges and a gateway completion describes their transport. The worker's events are read
// through events_usage_window, which indexes the event log's usage records and nothing else.
func ReadUsage(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, org string, now time.Time) (daily, weekly int64, err error) {
	day, week := starts(now)
	dayKey, weekKey := day.Format(time.DateOnly), week.Format(time.DateOnly)
	err = db.QueryRowContext(ctx, `
		WITH charges AS (
			SELECT occurred_at,
				coalesce(json_extract(payload, '$.tokens.input'), 0) +
				coalesce(json_extract(payload, '$.tokens.output'), 0) +
				coalesce(json_extract(payload, '$.tokens.cache_read'), 0) +
				coalesce(json_extract(payload, '$.tokens.cache_write'), 0) AS tokens
			FROM events INDEXED BY events_usage_window
			WHERE type = 'run.event' AND json_extract(payload, '$.kind') = 'usage'
				AND occurred_at >= ? AND occurred_at <= ? AND stream >= ? AND stream < ?
		)
		SELECT coalesce(sum(CASE WHEN occurred_at >= ? THEN tokens ELSE 0 END), 0)
				+ coalesce((SELECT tokens FROM supervisor_usage WHERE org = ? AND day = ?), 0),
			coalesce(sum(tokens), 0)
				+ coalesce((SELECT sum(tokens) FROM supervisor_usage WHERE org = ? AND day BETWEEN ? AND ?), 0)
		FROM charges`,
		week.UnixNano(), now.UnixNano(), "run/"+org+"/", "run/"+org+"0", day.UnixNano(), org, dayKey, org, weekKey, dayKey).
		Scan(&daily, &weekly)
	return
}

func starts(now time.Time) (day, week time.Time) {
	now = now.UTC()
	day = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	week = day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
	return day, week
}

// Project computes runway at the measured average rate in the window.
func Project(now time.Time, daily, weekly int64, limits Settings) Usage {
	day, week := starts(now)
	return Usage{
		Daily:  projectWindow(now, day, day.AddDate(0, 0, 1), daily, limits.DailyTokens),
		Weekly: projectWindow(now, week, week.AddDate(0, 0, 7), weekly, limits.WeeklyTokens),
	}
}

func projectWindow(now, start, end time.Time, used, limit int64) Window {
	w := Window{Used: used, Limit: limit, ResetsAt: end}
	if limit == 0 || used == 0 {
		return w
	}
	if used >= limit {
		w.ProjectedToRunOut = true
		return w
	}
	// At the boundary measurement begins with the first second. Cap before converting to
	// an integer, since estimates much longer than the allowance's window are equivalent.
	seconds := max(now.Sub(start).Seconds(), 1) * float64(limit-used) / float64(used)
	w.RunwaySeconds = int64(min(seconds, end.Sub(start).Seconds()))
	w.ProjectedToRunOut = seconds < end.Sub(now).Seconds()
	return w
}

// StopReason reports the hard allowance that currently blocks dispatch.
func (u Usage) StopReason() string {
	if u.Daily.Limit > 0 && u.Daily.Used >= u.Daily.Limit {
		return "daily_budget"
	}
	if u.Weekly.Limit > 0 && u.Weekly.Used >= u.Weekly.Limit {
		return "weekly_budget"
	}
	return ""
}

// Pacing reports the applicable actions in order. Model routing has no eligible class.
func (u Usage) Pacing(now time.Time, percent int) (deferNonUrgent, reduceConcurrency bool) {
	if u.StopReason() != "" {
		return false, false
	}
	for _, w := range []Window{u.Daily, u.Weekly} {
		if w.ProjectedToRunOut {
			deferNonUrgent = true
			reduceConcurrency = reduceConcurrency ||
				float64(w.RunwaySeconds) < w.ResetsAt.Sub(now).Seconds()*float64(prefer(percent, 50))/100
		}
	}
	return
}
