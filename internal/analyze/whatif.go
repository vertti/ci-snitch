package analyze

import (
	"time"

	"github.com/vertti/ci-snitch/internal/model"
)

// WhatIf is what cutting a workflow's, job's or step's time by CutPct
// percent saves per week. Runner hours scale with the cut. Waiting is at
// most what pull-request pushes would wait less: on the pushes where a
// workflow it runs in ends last, the cut of its typical time there, up to
// that workflow's lead over the next one.
type WhatIf struct {
	CutPct              int     `json:"cut_pct"`
	RunnerHoursPerWeek  float64 `json:"runner_hours_per_week"`
	WaitingHoursPerWeek float64 `json:"waiting_hours_per_week"`
}

var whatIfCuts = []int{15, 30, 50}

// whatIf prices the cuts of a subject that costs runnerHoursPerWeek and
// takes typicalIn[w] in each workflow w it runs in, over a window of weeks.
func whatIf(runnerHoursPerWeek float64, typicalIn map[int64]time.Duration, pw *PushWait, weeks float64) []WhatIf {
	rows := make([]WhatIf, 0, len(whatIfCuts))
	for _, pct := range whatIfCuts {
		cut := float64(pct) / 100
		row := WhatIf{CutPct: pct, RunnerHoursPerWeek: cut * runnerHoursPerWeek}
		if pw != nil && weeks > 0 {
			for _, last := range pw.Last {
				typical, ok := typicalIn[last.workflowID]
				if !ok {
					continue
				}
				saved := min(time.Duration(cut*float64(typical)), time.Duration(last.Lead))
				row.WaitingHoursPerWeek += float64(last.Pushes) / weeks * saved.Hours()
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// PushWaitOf measures pull-request pushes as a scan does: from the window's
// runs, and the runs before it to leave out the pushes that started earlier.
func PushWaitOf(lead, all []model.RunDetail, since time.Time, defaultBranch string, workflowNames map[int64]string) *PushWait {
	return pushWait(&AnalysisContext{
		AllDetails: all, Lead: Lead{AllDetails: lead, Since: since},
		DefaultBranch: defaultBranch, WorkflowNames: workflowNames,
	})
}
