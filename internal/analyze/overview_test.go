package analyze

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/model"
)

var overviewStart = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

func overviewJob(name string, startsAfter, lasts time.Duration) model.Job {
	return model.Job{Name: name, StartedAt: overviewStart.Add(startsAfter), CompletedAt: overviewStart.Add(startsAfter + lasts)}
}

func overviewRun(workflowID int64, conclusion string, day int, wallClock time.Duration, jobs ...model.Job) model.RunDetail {
	created := overviewStart.AddDate(0, 0, day)
	return model.RunDetail{
		Run: model.WorkflowRun{
			WorkflowID: workflowID, Conclusion: conclusion,
			CreatedAt: created, StartedAt: created, UpdatedAt: created.Add(wallClock),
		},
		Jobs: jobs,
	}
}

// Two weeks of runs: CI holds 14 of 20.1 job hours, Deploy 6, Tiny 0.1.
func overviewFixture() (successful, all []model.RunDetail, names map[int64]string) {
	ciJobs := func() []model.Job {
		return []model.Job{
			overviewJob("build (linux)", 0, 2*time.Hour),
			overviewJob("build (mac)", 0, 2*time.Hour),
			overviewJob("call / test", 2*time.Hour, time.Hour),
			overviewJob("call / lint", 2*time.Hour, time.Hour),
		}
	}
	successful = []model.RunDetail{
		overviewRun(1, "success", 0, 3*time.Hour, ciJobs()...),
		overviewRun(1, "success", 7, 3*time.Hour, ciJobs()...),
		overviewRun(2, "success", 1, 2*time.Hour, overviewJob("deploy", 0, 3*time.Hour)),
		overviewRun(2, "success", 14, 4*time.Hour, overviewJob("deploy", 0, 3*time.Hour)),
		overviewRun(3, "success", 2, 6*time.Minute, overviewJob("ping", 0, 6*time.Minute)),
	}
	all = append([]model.RunDetail{
		overviewRun(1, "failure", 3, time.Hour, overviewJob("build (linux)", 0, time.Hour)),
		overviewRun(1, "cancelled", 4, time.Hour, overviewJob("build (mac)", 0, time.Hour)),
		overviewRun(1, "skipped", 5, 0),
	}, successful...)
	return successful, all, map[int64]string{1: "CI", 2: "Deploy", 3: "Tiny"}
}

func TestBuildOverview_RanksByJobTimeAndSplitsTheWorkflowHoldingOverHalf(t *testing.T) {
	successful, all, names := overviewFixture()

	o := BuildOverview(successful, all, names, overviewStart)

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

	o := BuildOverview(successful, all, names, overviewStart)

	require.NotNil(t, o.Other)
	assert.Equal(t, 1, o.Other.Rows)
	assert.InDelta(t, 0.05, o.Other.RunnerHoursPerWeek, 0.001)
	assert.InDelta(t, 0.5, o.Failed.RunnerHoursPerWeek, 0.001)
	assert.InDelta(t, 100*1/20.1, o.Failed.PctOfJobTime, 0.001)
	assert.InDelta(t, 0.5, o.Cancelled.RunnerHoursPerWeek, 0.001)
}

func TestBuildOverview_NothingWithoutJobTime(t *testing.T) {
	assert.Nil(t, BuildOverview(nil, []model.RunDetail{overviewRun(1, "skipped", 0, 0)}, nil, overviewStart))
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
