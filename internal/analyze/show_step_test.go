package analyze

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/model"
)

// checkoutRun is a run of workflowID whose jobs each run one step named
// "checkout" for the given time, after a minute of other work.
func checkoutRun(workflowID int64, conclusion string, day int, checkouts map[string]time.Duration) model.RunDetail {
	var jobs []overviewJob
	for name, d := range checkouts {
		jobs = append(jobs, overviewJob{name, 0, time.Minute + d})
	}
	rd := overviewRun(workflowID, conclusion, day, jobs...)
	for k := range rd.Jobs {
		j := &rd.Jobs[k]
		j.Steps = []model.Step{{Name: "checkout", Conclusion: conclusion, StartedAt: j.StartedAt.Add(time.Minute), CompletedAt: j.CompletedAt}}
	}
	return rd
}

func TestBuildStepView_ListsEveryJobTheStepRunsIn(t *testing.T) {
	s := time.Second
	successful := []model.RunDetail{
		checkoutRun(1, "success", 0, map[string]time.Duration{"test (1)": 10 * s, "test (2)": 10 * s, "build": 4 * s}),
		checkoutRun(1, "success", 1, map[string]time.Duration{"test (1)": 10 * s, "test (2)": 30 * s, "build": 4 * s}),
		checkoutRun(2, "success", 2, map[string]time.Duration{"lint": 2 * s}),
	}
	all := append([]model.RunDetail{checkoutRun(1, "failure", 3, map[string]time.Duration{"build": 60 * s})}, successful...)
	for i := range all {
		all[i].Run.ID = int64(i + 1)
	}

	v := BuildStepView("checkout", map[int64]string{1: "CI", 2: "Lint"}, successful, all, overviewStart, overviewEnd, nil)

	assert.Equal(t, "step", v.Kind)
	require.Len(t, v.Jobs, 3)
	build, test, lint := v.Jobs[0], v.Jobs[1], v.Jobs[2]
	test.Slow = Duration(test.Slow.Round(time.Second))
	assert.Equal(t, StepJobRow{
		WorkflowID: 1, Workflow: "CI", Job: "test", Runs: 4, Typical: Duration(10 * s), Slow: Duration(27 * s),
		PctOverTwiceTypical: 25, RunnerHoursPerWeek: 60.0 / 3600 / 2,
	}, test, "shards are one job; 30s is over twice the typical 10s")
	assert.Equal(t, "build", build.Job)
	assert.Equal(t, 3, build.Runs, "the failed run counts")
	assert.Equal(t, Duration(4*s), build.Typical, "timed in successful runs")
	assert.InDelta(t, 68.0/3600/2, build.RunnerHoursPerWeek, 1e-9)
	assert.Equal(t, "Lint", lint.Workflow)

	assert.Equal(t, 4, v.Runs, "runs the step executed in")
	assert.Equal(t, 8, v.Total.Runs, "executions")
	assert.Equal(t, Duration(10*s), v.Total.Typical)
	assert.InDelta(t, 130.0/3600/2, v.Total.RunnerHoursPerWeek, 1e-9)
}

func TestBuildStepView_RowsOfWorkflowsThatShareANameKeepTheirOrder(t *testing.T) {
	s := time.Second
	details := []model.RunDetail{
		checkoutRun(1, "success", 0, map[string]time.Duration{"build": 60 * s}),
		checkoutRun(2, "success", 1, map[string]time.Duration{"build": 30 * s}),
		checkoutRun(2, "success", 2, map[string]time.Duration{"build": 30 * s}),
	}
	for i := range details {
		details[i].Run.ID = int64(i + 1)
	}

	for range 50 {
		v := BuildStepView("checkout", map[int64]string{1: "CI", 2: "CI"}, details, details, overviewStart, overviewEnd, nil)
		require.Len(t, v.Jobs, 2)
		require.Equal(t, int64(1), v.Jobs[0].WorkflowID)
	}
}
