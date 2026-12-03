package analyze

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/model"
)

func TestWhatIf_WaitingSavedIsCappedByTheLeadOnThePushesItEndsLast(t *testing.T) {
	pw := &PushWait{Pushes: 20, Last: []PushWaitLast{
		{Workflow: "CI", Pushes: 14, Lead: Duration(2 * time.Minute), workflowID: 1},
		{Workflow: "Docs", Pushes: 6, Lead: Duration(time.Hour), workflowID: 2},
	}}

	rows := whatIf(10, map[int64]time.Duration{1: 10 * time.Minute}, pw, 2)

	want := []WhatIf{
		{CutPct: 15, RunnerHoursPerWeek: 1.5, WaitingHoursPerWeek: 7 * 1.5 / 60},
		{CutPct: 30, RunnerHoursPerWeek: 3, WaitingHoursPerWeek: 7 * 2.0 / 60},
		{CutPct: 50, RunnerHoursPerWeek: 5, WaitingHoursPerWeek: 7 * 2.0 / 60},
	}
	assert.InDeltaSlice(t, cells(want), cells(rows), 1e-9)
}

func TestWhatIf_SavesNoWaitingWhereItNeverEndsLast(t *testing.T) {
	pw := &PushWait{Pushes: 6, Last: []PushWaitLast{{Workflow: "Docs", Pushes: 6, Lead: Duration(time.Hour), workflowID: 2}}}

	rows := whatIf(10, map[int64]time.Duration{1: 10 * time.Minute}, pw, 2)

	assert.Zero(t, rows[2].WaitingHoursPerWeek)
	assert.InDelta(t, 5, rows[2].RunnerHoursPerWeek, 1e-9)
}

func cells(rows []WhatIf) []float64 {
	var out []float64
	for _, r := range rows {
		out = append(out, float64(r.CutPct), r.RunnerHoursPerWeek, r.WaitingHoursPerWeek)
	}
	return out
}

func ciEndsLast(pushes int, lead time.Duration) *PushWait {
	return &PushWait{Pushes: pushes, Last: []PushWaitLast{{Workflow: "CI", Pushes: pushes, Lead: Duration(lead), workflowID: 1}}}
}

func TestBuildWorkflowView_WhatIfCutsItsTypicalRun(t *testing.T) {
	successful, all := showFixture()

	v := BuildWorkflowView(model.Workflow{ID: 1, Name: "CI"}, successful, all, overviewStart, overviewEnd, ciEndsLast(4, time.Hour))

	require.Len(t, v.WhatIf, 3)
	assert.InDelta(t, 2*0.15*15/60, v.WhatIf[0].WaitingHoursPerWeek, 1e-9, "two pushes a week, 15% of a 15-minute typical run")
	assert.InDelta(t, 0.15*v.Jobs.RunnerHoursPerWeek, v.WhatIf[0].RunnerHoursPerWeek, 1e-9)
}

func TestBuildJobView_WhatIfCutsItsTypicalSpan(t *testing.T) {
	successful, all := showFixture()

	v := BuildJobView(model.Workflow{ID: 1, Name: "CI"}, "test", successful, all, overviewStart, overviewEnd, ciEndsLast(4, time.Hour))

	require.Len(t, v.WhatIf, 3)
	assert.InDelta(t, 2*0.5*9/60, v.WhatIf[2].WaitingHoursPerWeek, 1e-9, "spans of 6, 8, 10 and 20 minutes")
	assert.InDelta(t, 0.5*(15+9+12+30+3)/60/2, v.WhatIf[2].RunnerHoursPerWeek, 1e-9)
}

func TestBuildStepView_WhatIfCutsItsLongestTypicalInEachWorkflow(t *testing.T) {
	s := time.Second
	details := []model.RunDetail{
		checkoutRun(1, "success", 0, map[string]time.Duration{"build": 40 * s, "lint": 20 * s}),
	}
	details[0].Run.ID = 1

	v := BuildStepView("checkout", map[int64]string{1: "CI"}, details, details, overviewStart, overviewEnd, ciEndsLast(4, time.Hour))

	assert.InDelta(t, 2*0.5*40.0/3600, v.WhatIf[2].WaitingHoursPerWeek, 1e-9)
}
