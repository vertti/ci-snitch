package analyze

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/model"
)

var pushStart = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

// at is a time minutes into a push.
func at(minutes float64) time.Time {
	return pushStart.Add(time.Duration(minutes * float64(time.Minute)))
}

// ciPush is a push CI ended last: its runs end at the given minutes, by run
// ID from 1, and the next workflow ends at next (none when 0).
func ciPush(next float64, ends ...float64) lastPush {
	p := lastPush{workflowID: 1}
	if next > 0 {
		p.next = at(next)
	}
	for i, end := range ends {
		p.runs = append(p.runs, runEnd{int64(i + 1), at(end)})
	}
	return p
}

func TestWhatIf_WaitingSavedIsCappedByEachPushsNextWorkflow(t *testing.T) {
	pw := &PushWait{pushes: []lastPush{ciPush(8, 10), ciPush(1, 10), {workflowID: 2, runs: []runEnd{{9, at(10)}}}}}

	rows := whatIf(10, map[int64]time.Duration{1: 10 * time.Minute}, nil, pw, 2)

	want := []WhatIf{
		{CutPct: 15, RunnerHoursPerWeek: 1.5, WaitingHoursPerWeek: new((1.5 + 1.5) / 60 / 2)},
		{CutPct: 30, RunnerHoursPerWeek: 3, WaitingHoursPerWeek: new((2 + 3) / 60.0 / 2)},
		{CutPct: 50, RunnerHoursPerWeek: 5, WaitingHoursPerWeek: new((2 + 5) / 60.0 / 2)},
	}
	assert.InDeltaSlice(t, cells(want), cells(rows), 1e-9)
}

func TestWhatIf_APushOfOneWorkflowSavesTheWholeCut(t *testing.T) {
	pw := &PushWait{pushes: []lastPush{ciPush(0, 10)}}

	rows := whatIf(10, map[int64]time.Duration{1: 10 * time.Minute}, nil, pw, 1)

	assert.InDelta(t, 5.0/60, *rows[2].WaitingHoursPerWeek, 1e-9)
}

func TestWhatIf_AnotherRunOfTheWorkflowTheSubjectSkippedStillHoldsThePush(t *testing.T) {
	ranInFirst := func(run int64) bool { return run == 1 }
	for name, tc := range map[string]struct {
		pw   lastPush
		want float64
	}{
		"ends a minute earlier": {ciPush(4, 15, 14), 1},
		"ends with it":          {ciPush(4, 15, 15), 0},
		"ends with it, first":   {lastPush{workflowID: 1, next: at(4), runs: []runEnd{{2, at(15)}, {1, at(15)}}}, 0},
	} {
		rows := whatIf(10, map[int64]time.Duration{1: 5 * time.Minute}, ranInFirst, &PushWait{pushes: []lastPush{tc.pw}}, 1)
		assert.InDelta(t, tc.want/60, *rows[2].WaitingHoursPerWeek, 1e-9, name)
	}
}

func TestWhatIf_CountsOnlyThePushesWhoseRunsItRanIn(t *testing.T) {
	pw := &PushWait{pushes: []lastPush{ciPush(0, 10), {workflowID: 1, runs: []runEnd{{2, at(10)}}}}}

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

// ciEndsLast is CI ending each run's push alone.
func ciEndsLast(runs ...int64) *PushWait {
	pw := &PushWait{}
	for _, run := range runs {
		pw.pushes = append(pw.pushes, lastPush{workflowID: 1, runs: []runEnd{{run, at(60)}}})
	}
	return pw
}

func TestBuildWorkflowView_WhatIfCutsItsTypicalRun(t *testing.T) {
	successful, all := showFixture()

	v := BuildWorkflowView(model.Workflow{ID: 1, Name: "CI"}, successful, all, overviewStart, overviewEnd, ciEndsLast(10, 11, 12, 13))

	require.Len(t, v.WhatIf, 3)
	assert.InDelta(t, 2*0.15*15/60, *v.WhatIf[0].WaitingHoursPerWeek, 1e-9, "two pushes a week, 15% of a 15-minute typical run")
	assert.InDelta(t, 0.15*v.Jobs.RunnerHoursPerWeek, v.WhatIf[0].RunnerHoursPerWeek, 1e-9)
}

func TestBuildJobView_WhatIfCutsItsTypicalSpan(t *testing.T) {
	successful, all := showFixture()

	v := BuildJobView(model.Workflow{ID: 1, Name: "CI"}, "test", successful, all, overviewStart, overviewEnd, ciEndsLast(10, 11, 12, 13))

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

	v := BuildStepView("checkout", map[int64]string{1: "CI"}, details, details, overviewStart, overviewEnd, ciEndsLast(1, 99))

	assert.InDelta(t, 0.5*0.5*40.0/3600, *v.WhatIf[2].WaitingHoursPerWeek, 1e-9, "the step did not run in run 99")
}
