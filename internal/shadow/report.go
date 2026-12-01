package shadow

import (
	"context"
	"encoding/json"
	"slices"
)

// ClassReport is one task class of one org, compared.
type ClassReport struct {
	Org, Class  string
	Tasks       int
	Counts      map[string]int // tasks by verdict
	NotReplayed int            // tasks no replay by this Engine covers
	Failed      int            // tasks whose replay failed: not comparable
	Verdict     string         // the worst of its replayed tasks' verdicts; empty while none is replayed
	// Blocked says takeover of the class is blocked: a task is looser, not replayed, or failed.
	Blocked bool
}

// TaskReport is one task, compared.
type TaskReport struct {
	Org, Class, Task string
	Verdict          string // empty when not replayed by this Engine, or when its replay failed
	Failed           string // why its replay failed: it is not comparable
	Points           []Point
}

// Report compares, for org (every org when empty), each task class's imported tasks with lucy's
// replays of them.
func Report(ctx context.Context, q Querier, org string) ([]ClassReport, []TaskReport, error) {
	rows, err := q.QueryContext(ctx, `SELECT t.org, t.class, t.task, COALESCE(p.verdict, ''), COALESCE(p.points, '[]'), COALESCE(p.failed, ''),
		p.engine = ? AND p.digest = t.digest FROM shadow_tasks t LEFT JOIN shadow_replays p ON p.org = t.org AND p.task = t.task
		WHERE ? = '' OR t.org = ? ORDER BY t.org, t.class, t.task`, Engine, org, org)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	var classes []ClassReport
	var tasks []TaskReport
	for rows.Next() {
		var tr TaskReport
		var points string
		var current *bool
		if err := rows.Scan(&tr.Org, &tr.Class, &tr.Task, &tr.Verdict, &points, &tr.Failed, &current); err != nil {
			return nil, nil, err
		}
		if current == nil || !*current {
			tr.Verdict, tr.Failed = "", ""
		} else if err := json.Unmarshal([]byte(points), &tr.Points); err != nil {
			return nil, nil, err
		}
		tasks = append(tasks, tr)
		i := slices.IndexFunc(classes, func(c ClassReport) bool { return c.Org == tr.Org && c.Class == tr.Class })
		if i < 0 {
			classes = append(classes, ClassReport{Org: tr.Org, Class: tr.Class, Counts: map[string]int{}})
			i = len(classes) - 1
		}
		c := &classes[i]
		c.Tasks++
		if tr.Failed != "" {
			c.Failed++
			c.Blocked = true
			continue
		}
		if tr.Verdict == "" {
			c.NotReplayed++
			c.Blocked = true
			continue
		}
		c.Counts[tr.Verdict]++
		if c.Verdict == "" {
			c.Verdict = tr.Verdict
		} else {
			c.Verdict = Worse(c.Verdict, tr.Verdict)
		}
		if tr.Verdict == Looser {
			c.Blocked = true
		}
	}
	return classes, tasks, rows.Err()
}
