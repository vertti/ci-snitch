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
				if typical, ok := typicalIn[push.workflowID]; ok {
					saved += push.savedBy(time.Duration(cut*float64(typical)), ranIn)
				}
			}
			waiting := saved.Hours() / weeks
			row.WaitingHoursPerWeek = &waiting
		}
		rows = append(rows, row)
	}
	return rows
}

// savedBy is how much earlier the push would end if each run the subject ran
// in, every run when ranIn is nil, ended by cut earlier: the workflow ends
// with its latest run, and the push no earlier than the next workflow.
func (p *lastPush) savedBy(cut time.Duration, ranIn func(run int64) bool) time.Duration {
	var end, cutEnd time.Time
	for _, r := range p.runs {
		at := r.at
		end = latest(end, at)
		if ranIn == nil || ranIn(r.run) {
			at = at.Add(-cut)
		}
		cutEnd = latest(cutEnd, at)
	}
	return end.Sub(latest(cutEnd, p.next))
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// PushWaitOf measures pull-request pushes as a scan does: from the window's
// runs, and the runs before it to leave out the pushes that started earlier.
func PushWaitOf(lead, all []model.RunDetail, since time.Time, defaultBranch string, workflowNames map[int64]string) *PushWait {
	return pushWait(&AnalysisContext{
		AllDetails: all, Lead: Lead{AllDetails: lead, Since: since},
		DefaultBranch: defaultBranch, WorkflowNames: workflowNames,
	})
}
