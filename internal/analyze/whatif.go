package analyze

import (
	"time"

	"github.com/vertti/ci-snitch/internal/model"
)

// WhatIf is what cutting a workflow's, job's or step's time by CutPct
// percent saves per week. Runner hours scale with the cut. Waiting is at
// most what pull-request pushes would wait less: on each push whose last run
// it ran in, the cut of its typical time in that workflow, up to the push's
// lead of that run over the next workflow to end. It is nil when the pushes
// could not be measured.
type WhatIf struct {
	CutPct              int      `json:"cut_pct"`
	RunnerHoursPerWeek  float64  `json:"runner_hours_per_week"`
	WaitingHoursPerWeek *float64 `json:"waiting_hours_per_week"`
}

var whatIfCuts = []int{15, 30, 50}

// whatIf prices the cuts of a subject that costs runnerHoursPerWeek, takes
// typicalIn[w] in each workflow w it runs in, and ran in the runs ranIn
// reports, every run when it is nil, over a window of weeks.
func whatIf(runnerHoursPerWeek float64, typicalIn map[int64]time.Duration, ranIn func(run int64) bool, pw *PushWait, weeks float64) []WhatIf {
	rows := make([]WhatIf, 0, len(whatIfCuts))
	for _, pct := range whatIfCuts {
		cut := float64(pct) / 100
		row := WhatIf{CutPct: pct, RunnerHoursPerWeek: cut * runnerHoursPerWeek}
		if pw != nil && weeks > 0 {
			var saved time.Duration
			for _, push := range pw.pushes {
				typical, ok := typicalIn[push.workflowID]
				if !ok || (ranIn != nil && !ranIn(push.run)) {
					continue
				}
				s := time.Duration(cut * float64(typical))
				if !push.alone {
					s = min(s, push.lead)
				}
				saved += s
			}
			waiting := saved.Hours() / weeks
			row.WaitingHoursPerWeek = &waiting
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
