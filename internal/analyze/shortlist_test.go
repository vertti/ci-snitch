package analyze

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shortlistResult is two weeks of 100 runner hours a week: a step that takes
// 30 of them and got slower, a workflow last on pushes, failed and cancelled
// runs, and two job regressions, one costing over 1% of runner time.
func shortlistResult() *AnalysisResult {
	end := overviewStart.AddDate(0, 0, 14)
	regression := func(typ, job, step string, gained time.Duration, runs int) Finding {
		return Finding{Type: typ, Detail: ChangePointDetail{
			WorkflowName: "CI", JobName: job, StepName: step, Category: CategoryRegression, Direction: DirectionSlowdown,
			PriorLevel: Duration(time.Minute), CurrentLevel: Duration(time.Minute + gained), PostChangeRuns: runs,
			Date: end.AddDate(0, 0, -7), CommitSHA: "abc123", CommitBranch: "main",
		}}
	}
	return &AnalysisResult{
		Meta: ResultMeta{TimeRange: [2]time.Time{overviewStart, end}},
		Findings: []Finding{
			regression(TypeStepChangepoint, "test", "Run tests", 2*time.Minute, 100),
			regression(TypeChangepoint, "build", "", time.Minute, 100),
			regression(TypeChangepoint, "lint", "", time.Second, 100),
		},
		StepTotals: []StepTotal{
			{Name: "Run tests", Total: Duration(60 * time.Hour), PctOfJobTime: 30},
			{Name: "Checkout", Total: Duration(2 * time.Hour), PctOfJobTime: 1},
		},
		PushWait: &PushWait{Pushes: 200, Last: []PushWaitLast{{Workflow: "CI", Pushes: 150, PctOfPushes: 75, Lead: Duration(2 * time.Minute), workflowID: 1}}},
		Overview: &Overview{
			Weeks: 2, RunnerHoursPerWeek: 100,
			Rows:      []OverviewRow{{Workflow: "CI", RunnerHoursPerWeek: 80}, {Workflow: "Deploy", RunnerHoursPerWeek: 20}},
			Cancelled: OverviewShare{RunnerHoursPerWeek: 4},
			until:     end,
			workflows: []workflowHours{
				{id: 1, workflow: "CI", hoursPerWeek: 80, failedPerWeek: 0.5},
				{id: 2, workflow: "Deploy", hoursPerWeek: 20, failedPerWeek: 6},
			},
		},
	}
}

func TestShortlist_RanksWhatCostsRunnerTimeNow(t *testing.T) {
	rows := BuildShortlist(shortlistResult())

	require.Len(t, rows, 6)
	assert.Equal(t, ShortlistRow{Kind: ShortlistLastToFinish, Workflow: "CI", RunnerHoursPerWeek: 80, WaitingHoursPerWeek: 2.5}, rows[0],
		"150 of 200 pushes in two weeks wait up to two minutes for CI: 2.5 hours a week")
	assert.Equal(t, ShortlistStep, rows[1].Kind)
	assert.Equal(t, "Run tests", rows[1].Step)
	assert.InDelta(t, 30, rows[1].RunnerHoursPerWeek, 0.001)
	require.NotNil(t, rows[1].SlowerSince)
	assert.Equal(t, "abc123", rows[1].SlowerSince.CommitSHA)
	assert.Equal(t, ShortlistFailedRuns, rows[2].Kind)
	assert.Equal(t, "Deploy", rows[2].Workflow)
	assert.Equal(t, ShortlistCancelledRuns, rows[3].Kind)
	assert.Equal(t, ShortlistRegression, rows[4].Kind)
	assert.Equal(t, "build", rows[4].Job)
	assert.InDelta(t, 1.67, rows[4].RunnerHoursPerWeek, 0.01, "a minute more on each of 100 runs in the last week")
	assert.Equal(t, ShortlistStep, rows[5].Kind)
	assert.Equal(t, "Checkout", rows[5].Step)
}

func TestShortlist_LeavesOutWhatCostsUnderOnePercent(t *testing.T) {
	for _, row := range BuildShortlist(shortlistResult()) {
		assert.NotEqual(t, "lint", row.Job)
		if row.Kind == ShortlistFailedRuns {
			assert.Equal(t, "Deploy", row.Workflow, "CI spends half an hour a week in failed runs")
		}
	}
}

func TestShortlist_IsEmptyWithoutAnOverview(t *testing.T) {
	assert.Nil(t, BuildShortlist(&AnalysisResult{}))
}

func lastToFinish(t *testing.T, rows []ShortlistRow) ShortlistRow {
	t.Helper()
	for _, row := range rows {
		if row.Kind == ShortlistLastToFinish {
			return row
		}
	}
	require.Fail(t, "no last_to_finish row")
	return ShortlistRow{}
}

func TestShortlist_TheLastToFinishCountsItsWholeWorkflowThoughTheOverviewFoldedIt(t *testing.T) {
	result := shortlistResult()
	result.Overview.Rows = []OverviewRow{{Workflow: "Deploy", RunnerHoursPerWeek: 20}}

	assert.InDelta(t, 80, lastToFinish(t, BuildShortlist(result)).RunnerHoursPerWeek, 0.001)
}

func TestShortlist_TheLastToFinishCountsOnlyItsOwnWorkflowWhenTwoShareAName(t *testing.T) {
	result := shortlistResult()
	result.Overview.workflows[1].workflow = "CI"
	result.Overview.workflows = append(result.Overview.workflows, workflowHours{id: 3, workflow: "CI", hoursPerWeek: 50})

	assert.InDelta(t, 80, lastToFinish(t, BuildShortlist(result)).RunnerHoursPerWeek, 0.001)
}

func TestShortlist_ARegressionCostsPerWeekUpToTheEndOfTheScanNotItsNewestRun(t *testing.T) {
	result := shortlistResult()
	result.Meta.TimeRange[1] = result.Meta.TimeRange[1].AddDate(0, 0, -6)

	for _, row := range BuildShortlist(result) {
		if row.Kind == ShortlistRegression {
			assert.InDelta(t, 1.67, row.RunnerHoursPerWeek, 0.01)
		}
	}
}
