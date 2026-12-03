package analyze

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/model"
)

func TestWhatIf_WaitingSavedIsCappedByEachPushsLead(t *testing.T) {
	pw := &PushWait{pushes: []lastPush{
		{workflowID: 1, run: 1, lead: 2 * time.Minute},
		{workflowID: 1, run: 2, lead: 10 * time.Minute},
		{workflowID: 2, run: 3, lead: time.Hour},
	}}

	rows := whatIf(10, map[int64]time.Duration{1: 10 * time.Minute}, nil, pw, 2)

	want := []WhatIf{
		{CutPct: 15, RunnerHoursPerWeek: 1.5, WaitingHoursPerWeek: new(2 * 1.5 / 60 / 2)},
		{CutPct: 30, RunnerHoursPerWeek: 3, WaitingHoursPerWeek: new((2 + 3) / 60.0 / 2)},
		{CutPct: 50, RunnerHoursPerWeek: 5, WaitingHoursPerWeek: new((2 + 5) / 60.0 / 2)},
	}
	assert.InDeltaSlice(t, cells(want), cells(rows), 1e-9)
}

func TestWhatIf_APushOfOneWorkflowSavesTheWholeCut(t *testing.T) {
	pw := &PushWait{pushes: []lastPush{{workflowID: 1, run: 1, alone: true}}}

	rows := whatIf(10, map[int64]time.Duration{1: 10 * time.Minute}, nil, pw, 1)

	assert.InDelta(t, 5.0/60, *rows[2].WaitingHoursPerWeek, 1e-9)
}

func TestWhatIf_CountsOnlyThePushesWhoseLastRunItRanIn(t *testing.T) {
	pw := &PushWait{pushes: []lastPush{
		{workflowID: 1, run: 1, lead: time.Hour},
		{workflowID: 1, run: 2, lead: time.Hour},
	}}

	rows := whatIf(10, map[int64]time.Duration{1: 10 * time.Minute}, func(run int64) bool { return run == 2 }, pw, 1)

	assert.InDelta(t, 5.0/60, *rows[2].WaitingHoursPerWeek, 1e-9)
}

func TestWhatIf_WaitingIsUnknownWithoutPushes(t *testing.T) {
	rows := whatIf(10, map[int64]time.Duration{1: 10 * time.Minute}, nil, nil, 2)

	assert.Nil(t, rows[0].WaitingHoursPerWeek)
	assert.InDelta(t, 1.5, rows[0].RunnerHoursPerWeek, 1e-9)
}

func cells(rows []WhatIf) []float64 {
	var out []float64
	for _, r := range rows {
		out = append(out, float64(r.CutPct), r.RunnerHoursPerWeek, *r.WaitingHoursPerWeek)
	}
	return out
}

// ciEndsLast is CI ending last on the pushes of the runs, by lead.
func ciEndsLast(lead time.Duration, runs ...int64) *PushWait {
	pw := &PushWait{}
	for _, run := range runs {
		pw.pushes = append(pw.pushes, lastPush{workflowID: 1, run: run, lead: lead})
	}
	return pw
}

func TestBuildWorkflowView_WhatIfCutsItsTypicalRun(t *testing.T) {
	successful, all := showFixture()

	v := BuildWorkflowView(model.Workflow{ID: 1, Name: "CI"}, successful, all, overviewStart, overviewEnd, ciEndsLast(time.Hour, 10, 11, 12, 13))

	require.Len(t, v.WhatIf, 3)
	assert.InDelta(t, 2*0.15*15/60, *v.WhatIf[0].WaitingHoursPerWeek, 1e-9, "two pushes a week, 15% of a 15-minute typical run")
	assert.InDelta(t, 0.15*v.Jobs.RunnerHoursPerWeek, v.WhatIf[0].RunnerHoursPerWeek, 1e-9)
}

func TestBuildJobView_WhatIfCutsItsTypicalSpan(t *testing.T) {
	successful, all := showFixture()

	v := BuildJobView(model.Workflow{ID: 1, Name: "CI"}, "test", successful, all, overviewStart, overviewEnd, ciEndsLast(time.Hour, 10, 11, 12, 13))

	require.Len(t, v.WhatIf, 3)
	assert.InDelta(t, 2*0.5*9/60, *v.WhatIf[2].WaitingHoursPerWeek, 1e-9, "spans of 6, 8, 10 and 20 minutes")
	assert.InDelta(t, 0.5*(15+9+12+30+3)/60/2, v.WhatIf[2].RunnerHoursPerWeek, 1e-9)
}

func TestBuildStepView_WhatIfCutsItsLongestTypicalInEachWorkflow(t *testing.T) {
	s := time.Second
	details := []model.RunDetail{
		checkoutRun(1, "success", 0, map[string]time.Duration{"build": 40 * s, "lint": 20 * s}),
	}
	details[0].Run.ID = 1

	v := BuildStepView("checkout", map[int64]string{1: "CI"}, details, details, overviewStart, overviewEnd, ciEndsLast(time.Hour, 1, 99))

	assert.InDelta(t, 0.5*0.5*40.0/3600, *v.WhatIf[2].WaitingHoursPerWeek, 1e-9, "the step did not run in run 99")
}
