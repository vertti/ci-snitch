package analyze

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/model"
)

var overviewStart = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

type overviewJob struct {
	name               string
	startsAfter, lasts time.Duration
}

// overviewRun is a run created on the given day whose jobs are timed from its start.
func overviewRun(workflowID int64, conclusion string, day int, jobs ...overviewJob) model.RunDetail {
	created := overviewStart.AddDate(0, 0, day)
	rd := model.RunDetail{Run: model.WorkflowRun{WorkflowID: workflowID, Conclusion: conclusion, CreatedAt: created, StartedAt: created, UpdatedAt: created}}
	for _, j := range jobs {
		job := model.Job{Name: j.name, Conclusion: conclusion, StartedAt: created.Add(j.startsAfter), CompletedAt: created.Add(j.startsAfter + j.lasts)}
		rd.Jobs = append(rd.Jobs, job)
		if job.CompletedAt.After(rd.Run.UpdatedAt) {
			rd.Run.UpdatedAt = job.CompletedAt
		}
	}
	return rd
}

// Two weeks of runs: CI holds 14 of 20.1 job hours, Deploy 6, Tiny 0.1.
func overviewFixture() (successful, all []model.RunDetail, names map[int64]string) {
	ciJobs := []overviewJob{
		{"build (linux)", 0, 2 * time.Hour},
		{"build (mac)", 0, 2 * time.Hour},
		{"call / test", 2 * time.Hour, time.Hour},
		{"call / lint", 2 * time.Hour, time.Hour},
	}
	successful = []model.RunDetail{
		overviewRun(1, "success", 0, ciJobs...),
		overviewRun(1, "success", 7, ciJobs...),
		overviewRun(2, "success", 1, overviewJob{"deploy", 0, 2 * time.Hour}),
		overviewRun(2, "success", 13, overviewJob{"deploy", 0, 4 * time.Hour}),
		overviewRun(3, "success", 2, overviewJob{"ping", 0, 6 * time.Minute}),
	}
	all = append([]model.RunDetail{
		overviewRun(1, "failure", 3, overviewJob{"build (linux)", 0, time.Hour}),
		overviewRun(1, "cancelled", 4, overviewJob{"build (mac)", 0, time.Hour}),
		overviewRun(1, "skipped", 5),
	}, successful...)
	return successful, all, map[int64]string{1: "CI", 2: "Deploy", 3: "Tiny"}
}

var overviewEnd = overviewStart.AddDate(0, 0, 14)

func TestBuildOverview_RanksByJobTimeAndSplitsTheWorkflowHoldingOverHalf(t *testing.T) {
	successful, all, names := overviewFixture()

	o := BuildOverview(successful, all, names, overviewStart, overviewEnd)

	require.NotNil(t, o)
	assert.InDelta(t, 2.0, o.Weeks, 0.001)
	assert.InDelta(t, 10.05, o.RunnerHoursPerWeek, 0.001)
	require.Len(t, o.Rows, 3)

	build, deploy, call := o.Rows[0], o.Rows[1], o.Rows[2]
	assert.Equal(t, "CI", build.Workflow)
	assert.Equal(t, "build", build.JobGroup, "matrix values are dropped")
	assert.InDelta(t, 5.0, build.RunnerHoursPerWeek, 0.001, "failed and cancelled runs count")
	assert.InDelta(t, 2.0, build.RunsPerWeek, 0.001)
	assert.InDelta(t, 100*10/20.1, build.PctOfJobTime, 0.001)
	assert.Equal(t, Duration(2*time.Hour), build.Typical, "from the first job start to the last job end of the group, successful runs only")

	assert.Equal(t, "Deploy", deploy.Workflow)
	assert.Empty(t, deploy.JobGroup)
	assert.InDelta(t, 3.0, deploy.RunnerHoursPerWeek, 0.001)
	assert.InDelta(t, 1.0, deploy.RunsPerWeek, 0.001)
	assert.Equal(t, Duration(3*time.Hour), deploy.Typical)
	assert.Equal(t, Duration(3*time.Hour+54*time.Minute), deploy.Slow)

	assert.Equal(t, "call", call.JobGroup, "the calling job of a reusable workflow")
	assert.InDelta(t, 2.0, call.RunnerHoursPerWeek, 0.001)
	assert.Equal(t, Duration(time.Hour), call.Typical)
}

func TestBuildOverview_FoldsSmallRowsAndTotalsCancelledAndFailedRuns(t *testing.T) {
	successful, all, names := overviewFixture()

	o := BuildOverview(successful, all, names, overviewStart, overviewEnd)

	require.NotNil(t, o.Other)
	assert.Equal(t, 1, o.Other.Rows)
	assert.InDelta(t, 0.05, o.Other.RunnerHoursPerWeek, 0.001)
	assert.InDelta(t, 0.5, o.Failed.RunnerHoursPerWeek, 0.001)
	assert.InDelta(t, 100*1/20.1, o.Failed.PctOfJobTime, 0.001)
	assert.InDelta(t, 0.5, o.Cancelled.RunnerHoursPerWeek, 0.001)
}

func TestBuildOverview_NothingWithoutJobTime(t *testing.T) {
	assert.Nil(t, BuildOverview(nil, []model.RunDetail{overviewRun(1, "skipped", 0)}, nil, overviewStart, overviewEnd))
}

func TestBuildOverview_JobNamedOnlyByItsMatrixValueKeepsItsTime(t *testing.T) {
	all := []model.RunDetail{overviewRun(1, "success", 0, overviewJob{"(linux)", 0, time.Hour}, overviewJob{"lint", 0, time.Hour})}

	o := BuildOverview(all, all, map[int64]string{1: "CI"}, overviewStart, overviewStart.AddDate(0, 0, 7))

	require.Len(t, o.Rows, 2)
	assert.ElementsMatch(t, []string{"(linux)", "lint"}, []string{o.Rows[0].JobGroup, o.Rows[1].JobGroup})
	assert.InDelta(t, 100.0, o.Rows[0].PctOfJobTime+o.Rows[1].PctOfJobTime, 0.001)
	assert.InDelta(t, 2.0, o.RunnerHoursPerWeek, 0.001)
}

func TestBuildOverview_RatesAreOverTheWholeWindowNotUpToTheNewestRun(t *testing.T) {
	all := []model.RunDetail{
		overviewRun(1, "success", 0, overviewJob{"build", 0, time.Hour}),
		overviewRun(1, "success", 1, overviewJob{"build", 0, time.Hour}),
	}

	quietMonth := BuildOverview(all, all, nil, overviewStart, overviewStart.AddDate(0, 0, 30))
	assert.InDelta(t, 2.0*7/30, quietMonth.RunnerHoursPerWeek, 0.001)
	assert.InDelta(t, 2.0*7/30, quietMonth.Rows[0].RunsPerWeek, 0.001)

	sixHours := BuildOverview(all[:1], all[:1], nil, overviewStart, overviewStart.Add(6*time.Hour))
	assert.InDelta(t, 28.0, sixHours.RunnerHoursPerWeek, 0.001, "one job hour in six hours")
}

func TestBuildOverview_TypicalEndsWhenTheLastJobDoesNotWhenTheRunWasLastUpdated(t *testing.T) {
	ci := overviewRun(1, "success", 0, overviewJob{"build", 0, 10 * time.Minute})
	ci.Run.UpdatedAt = ci.Run.StartedAt.AddDate(0, 0, 2)
	all := []model.RunDetail{ci, overviewRun(2, "success", 6, overviewJob{"deploy", 0, 10 * time.Minute})}

	o := BuildOverview(all, all, map[int64]string{1: "CI", 2: "Deploy"}, overviewStart, overviewStart.AddDate(0, 0, 7))

	require.Len(t, o.Rows, 2)
	assert.Equal(t, Duration(10*time.Minute), o.Rows[0].Typical)
	assert.Equal(t, Duration(10*time.Minute), o.Rows[1].Typical)
}

func TestBuildOverview_TypicalIgnoresRunsThatDidNotSucceed(t *testing.T) {
	all := []model.RunDetail{
		overviewRun(1, "success", 0, overviewJob{"build", 0, time.Hour}),
		overviewRun(1, "failure", 1, overviewJob{"build", 0, time.Minute}),
		overviewRun(1, "failure", 2, overviewJob{"build", 0, time.Minute}),
		overviewRun(2, "success", 3, overviewJob{"deploy", 0, 2 * time.Hour}),
	}

	withFailures := BuildOverview(all, all, map[int64]string{1: "CI", 2: "Deploy"}, overviewStart, overviewStart.AddDate(0, 0, 7))

	require.Len(t, withFailures.Rows, 2)
	assert.Equal(t, "CI", withFailures.Rows[1].Workflow)
	assert.Equal(t, Duration(time.Hour), withFailures.Rows[1].Typical)
}

func TestBuildOverview_CountsARunWhoseJobsHaveNoTimestamps(t *testing.T) {
	untimed := overviewRun(1, "success", 1, overviewJob{"build", 0, time.Hour})
	untimed.Jobs[0].CompletedAt = time.Time{}
	skippedJob := overviewRun(1, "success", 2, overviewJob{"build", 0, time.Hour})
	skippedJob.Jobs[0].Conclusion, skippedJob.Jobs[0].StartedAt, skippedJob.Jobs[0].CompletedAt = "skipped", time.Time{}, time.Time{}
	all := []model.RunDetail{
		overviewRun(1, "success", 0, overviewJob{"build", 0, time.Hour}),
		untimed,
		skippedJob,
		overviewRun(2, "success", 3, overviewJob{"deploy", 0, time.Hour}),
	}

	byWorkflow := BuildOverview(all, all, map[int64]string{1: "CI", 2: "Deploy"}, overviewStart, overviewStart.AddDate(0, 0, 7))
	require.Len(t, byWorkflow.Rows, 2)
	assert.InDelta(t, 3.0, byWorkflow.Rows[0].RunsPerWeek, 0.001, "three CI runs executed; one has no job time")

	byGroup := BuildOverview(all[:3], all[:3], map[int64]string{1: "CI"}, overviewStart, overviewStart.AddDate(0, 0, 7))
	require.Len(t, byGroup.Rows, 1)
	assert.Equal(t, "build", byGroup.Rows[0].JobGroup)
	assert.InDelta(t, 2.0, byGroup.Rows[0].RunsPerWeek, 0.001, "the group ran in two runs; in the third its job was skipped")
}

func TestJobGroup(t *testing.T) {
	for name, want := range map[string]string{
		"build":                  "build",
		"build (linux, 20)":      "build",
		"call / test":            "call",
		"call (eu) / test (1/4)": "call",
		"deploy / plan / apply":  "deploy",
	} {
		assert.Equal(t, want, jobGroup(name), name)
	}
}

func TestBuildOverview_CountsOnlyRunsCreatedInsideTheWindow(t *testing.T) {
	end := overviewStart.AddDate(0, 0, 7)
	late := overviewRun(1, "failure", 7, overviewJob{"build", 0, time.Hour})
	late.Run.CreatedAt = end.Add(time.Second)
	early := overviewRun(1, "success", 0, overviewJob{"build", 0, 3 * time.Hour})
	early.Run.CreatedAt = overviewStart.Add(-time.Second)
	all := []model.RunDetail{early, overviewRun(1, "success", 0, overviewJob{"build", 0, time.Hour}), late}

	o := BuildOverview(all, all, nil, overviewStart, end)

	require.Len(t, o.Rows, 1)
	assert.InDelta(t, 1.0, o.Rows[0].RunsPerWeek, 0.001)
	assert.InDelta(t, 1.0, o.RunnerHoursPerWeek, 0.001)
	assert.Zero(t, o.Failed.RunnerHoursPerWeek)
	assert.Equal(t, Duration(time.Hour), o.Rows[0].Typical)
}

func TestBuildOverview_WorkflowsWithOneNameAndEqualHoursKeepTheirOrder(t *testing.T) {
	all := []model.RunDetail{
		overviewRun(1, "success", 0, overviewJob{"build", 0, time.Hour}),
		overviewRun(2, "success", 1, overviewJob{"build", 0, 30 * time.Minute}),
		overviewRun(2, "success", 2, overviewJob{"build", 0, 30 * time.Minute}),
	}
	names := map[int64]string{1: "CI", 2: "CI"}

	for range 50 {
		o := BuildOverview(all, all, names, overviewStart, overviewStart.AddDate(0, 0, 7))
		require.Len(t, o.Rows, 2)
		require.InDelta(t, 1.0, o.Rows[0].RunsPerWeek, 0.001, "the workflow with the lower id comes first")
	}
}

func TestBuildOverview_WholeWorkflowRowsCarryTheirOwnQueueTime(t *testing.T) {
	waited := func(workflowID int64, day int, wait, lasts time.Duration) model.RunDetail {
		return overviewRun(workflowID, "success", day, overviewJob{"build", wait, lasts})
	}
	all := []model.RunDetail{
		waited(1, 0, 2*time.Minute, 20*time.Minute),
		waited(1, 1, 2*time.Minute, 20*time.Minute),
		waited(2, 2, 5*time.Minute, 10*time.Minute),
		waited(2, 3, 5*time.Minute, 10*time.Minute),
		waited(2, 4, 5*time.Minute, 10*time.Minute),
		waited(2, 5, 5*time.Minute, 10*time.Minute),
		waited(3, 6, 0, 30*time.Minute),
	}
	rerun := waited(1, 6, 3*time.Hour, time.Minute)
	rerun.Run.RunAttempt = 2
	all = append(all, rerun)

	o := BuildOverview(all, all, map[int64]string{1: "CI", 2: "CI", 3: "Docs"}, overviewStart, overviewStart.AddDate(0, 0, 7))

	require.Len(t, o.Rows, 3, "no workflow holds over half, so none is split")
	require.NotNil(t, o.Rows[0].Queue)
	require.NotNil(t, o.Rows[1].Queue)
	assert.Equal(t, Duration(2*time.Minute), o.Rows[0].Queue.Median, "workflow 1; its re-run does not count, created_at stays at the first attempt")
	assert.Equal(t, Duration(5*time.Minute), o.Rows[1].Queue.Median, "workflow 2, which shares its name")
}

func TestBuildOverview_JobGroupRowsCarryNoQueueTime(t *testing.T) {
	successful, all, names := overviewFixture()

	o := BuildOverview(successful, all, names, overviewStart, overviewEnd)

	for _, row := range o.Rows {
		if row.JobGroup != "" {
			assert.Nil(t, row.Queue, row.JobGroup)
		}
	}
}

func TestBuildOverview_ARunThatNeverGotAJobIsNotARun(t *testing.T) {
	end := overviewStart.AddDate(0, 0, 7)
	all := []model.RunDetail{
		overviewRun(1, "success", 0, overviewJob{"build", 0, time.Hour}),
		overviewRun(1, "failure", 1),
		overviewRun(1, "action_required", 2),
		overviewRun(2, "success", 0, overviewJob{"deploy", 0, time.Hour}),
	}

	o := BuildOverview(all, all, map[int64]string{1: "CI", 2: "Deploy"}, overviewStart, end)

	require.Len(t, o.Rows, 2)
	for _, row := range o.Rows {
		assert.Empty(t, row.JobGroup, "neither workflow holds over half of the job time")
		assert.InDelta(t, 1.0, row.RunsPerWeek, 0.001, row.Workflow)
	}
}

func TestBuildOverview_KeepsEachWorkflowsTimeInFailedRunsForTheShortlist(t *testing.T) {
	successful, all, names := overviewFixture()

	o := BuildOverview(successful, all, names, overviewStart, overviewEnd)

	require.Len(t, o.workflows, 3)
	assert.Equal(t, workflowHours{id: 1, workflow: "CI", hoursPerWeek: 7, failedPerWeek: 0.5}, o.workflows[0])
	assert.Equal(t, overviewEnd, o.until)
}
