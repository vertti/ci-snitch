package analyze

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/model"
)

func showFixture() (successful, all []model.RunDetail) {
	run := func(id int64, conclusion string, day int, test time.Duration) model.RunDetail {
		rd := overviewRun(1, conclusion, day,
			overviewJob{"build", time.Minute, 4 * time.Minute},
			overviewJob{"test (1)", 5 * time.Minute, test},
			overviewJob{"test (2)", 5 * time.Minute, test / 2},
		)
		rd.Run.ID = id
		return rd
	}
	successful = []model.RunDetail{
		run(10, "success", 0, 10*time.Minute),
		run(11, "success", 1, 6*time.Minute),
		run(12, "success", 2, 8*time.Minute),
		run(13, "success", 8, 20*time.Minute),
	}
	all = append([]model.RunDetail{run(14, "failure", 9, 2*time.Minute)}, successful...)
	return successful, all
}

func TestBuildWorkflowView_TypicalRunIsTheSuccessfulRunWithTheMedianWallClock(t *testing.T) {
	successful, all := showFixture()

	v := BuildWorkflowView(model.Workflow{ID: 1, Name: "CI", Path: ".github/workflows/ci.yml"}, successful, all, overviewStart, overviewEnd, nil)

	require.NotNil(t, v.TypicalRun)
	assert.Equal(t, int64(10), v.TypicalRun.RunID, "wall-clocks 11m, 13m, 15m and 25m: the upper of the middle two")
	assert.Equal(t, Duration(15*time.Minute), v.TypicalRun.WallClock)
	assert.Equal(t, []WaterfallJob{
		{Name: "build", Start: Duration(time.Minute), Duration: Duration(4 * time.Minute)},
		{Name: "test (1)", Start: Duration(5 * time.Minute), Duration: Duration(10 * time.Minute)},
		{Name: "test (2)", Start: Duration(5 * time.Minute), Duration: Duration(5 * time.Minute)},
	}, v.TypicalRun.Jobs, "offsets from the run's start, in start order")
}

func TestBuildWorkflowView_ListsTheWorkflowByJobGroup(t *testing.T) {
	successful, all := showFixture()

	v := BuildWorkflowView(model.Workflow{ID: 1, Name: "CI"}, successful, all, overviewStart, overviewEnd, nil)

	require.NotNil(t, v.Jobs)
	require.Len(t, v.Jobs.Rows, 2)
	assert.Equal(t, "test", v.Jobs.Rows[0].JobGroup, "matrix shards are one row")
	assert.Equal(t, "build", v.Jobs.Rows[1].JobGroup)
	assert.InDelta(t, 5*4.0/60/2, v.Jobs.Rows[1].RunnerHoursPerWeek, 0.001, "the failed run counts")
}

func TestBuildWorkflowView_WeeksRunFromSinceAndTheLastOneEndsWithTheWindow(t *testing.T) {
	successful, all := showFixture()
	until := overviewStart.AddDate(0, 0, 10)

	v := BuildWorkflowView(model.Workflow{ID: 1, Name: "CI"}, successful, all, overviewStart, until, nil)

	require.Len(t, v.Weeks, 2)
	first, last := v.Weeks[0], v.Weeks[1]
	assert.Equal(t, overviewStart, first.Start)
	assert.Equal(t, overviewStart.AddDate(0, 0, 7), first.End)
	assert.Equal(t, 3, first.Runs)
	assert.Equal(t, Duration(13*time.Minute), first.Typical)
	assert.InDelta(t, (3*4+10+5+6+3+8+4)/60.0, first.RunnerHours, 0.001)

	assert.Equal(t, overviewStart.AddDate(0, 0, 7), last.Start)
	assert.Equal(t, until, last.End)
	assert.Equal(t, 2, last.Runs, "the failed run counts as a run")
	assert.Equal(t, Duration(25*time.Minute), last.Typical, "only successful runs are timed")
}

func TestBuildJobView_ListsTheShardsSideBySide(t *testing.T) {
	successful, all := showFixture()

	v := BuildJobView(model.Workflow{ID: 1, Name: "CI"}, "test", successful, all, overviewStart, overviewEnd, nil)

	assert.Equal(t, "job", v.Kind)
	require.Len(t, v.Shards, 2)
	one, two := v.Shards[0], v.Shards[1]
	assert.Equal(t, "test (1)", one.Name)
	assert.Equal(t, 5, one.Runs, "the failed run counts")
	assert.Equal(t, Duration(9*time.Minute), one.Typical, "6, 8, 10 and 20 minutes in successful runs")
	assert.InDelta(t, 46.0/60/2, one.RunnerHoursPerWeek, 0.001)
	assert.Equal(t, "test (2)", two.Name)
	assert.Equal(t, Duration(4*time.Minute+30*time.Second), two.Typical)
}

func TestBuildJobView_WeeksTimeTheJobFromItsFirstShardToItsLast(t *testing.T) {
	successful, all := showFixture()

	v := BuildJobView(model.Workflow{ID: 1, Name: "CI"}, "test", successful, all, overviewStart, overviewEnd, nil)

	require.Len(t, v.Weeks, 2)
	assert.Equal(t, 3, v.Weeks[0].Runs)
	assert.Equal(t, Duration(8*time.Minute), v.Weeks[0].Typical, "spans of 10, 6 and 8 minutes")
	assert.InDelta(t, (15+9+12)/60.0, v.Weeks[0].RunnerHours, 0.001, "both shards' time")
	assert.Equal(t, 2, v.Weeks[1].Runs)
}

func TestBuildJobView_StepsAddUpOverTheShards(t *testing.T) {
	step := func(name string, from, to time.Duration) model.Step {
		return model.Step{Name: name, StartedAt: overviewStart.Add(from), CompletedAt: overviewStart.Add(to)}
	}
	run := func(id int64, day int, test time.Duration) model.RunDetail {
		rd := overviewRun(1, "success", day,
			overviewJob{"test (1)", 0, time.Minute + 2*test},
			overviewJob{"test (2)", 0, time.Minute + test},
		)
		rd.Run.ID = id
		rd.Jobs[0].Steps = []model.Step{step("checkout", 0, time.Minute), step("run", time.Minute, time.Minute+2*test)}
		rd.Jobs[1].Steps = []model.Step{step("checkout", 0, time.Minute), step("run", time.Minute, time.Minute+test)}
		return rd
	}
	details := []model.RunDetail{run(1, 0, 2*time.Minute), run(2, 1, time.Minute)}

	v := BuildJobView(model.Workflow{ID: 1, Name: "CI"}, "test", details, details, overviewStart, overviewEnd, nil)

	require.Len(t, v.Steps, 2)
	assert.Equal(t, StepRow{Name: "run", Runs: 4, Typical: Duration(2 * time.Minute), Slow: Duration(4 * time.Minute), PctOfJobTime: 100 * 9.0 / 13}, roundSlow(v.Steps[0]))
	assert.Equal(t, "checkout", v.Steps[1].Name)
}

func roundSlow(r StepRow) StepRow {
	r.Slow = Duration(r.Slow.Round(time.Minute))
	return r
}

func TestBuildJobView_AStepUnderASecondCountsAndASkippedOneDoesNot(t *testing.T) {
	rd := overviewRun(1, "success", 0, overviewJob{"test", 0, time.Minute})
	at := rd.Jobs[0].StartedAt
	rd.Jobs[0].Steps = []model.Step{
		{Name: "echo", Conclusion: "success", StartedAt: at, CompletedAt: at},
		{Name: "deploy", Conclusion: "skipped", StartedAt: at, CompletedAt: at},
	}
	details := []model.RunDetail{rd}

	v := BuildJobView(model.Workflow{ID: 1, Name: "CI"}, "test", details, details, overviewStart, overviewEnd, nil)

	require.Len(t, v.Steps, 1)
	assert.Equal(t, "echo", v.Steps[0].Name)
	assert.Equal(t, 1, v.Steps[0].Runs)
}

func TestJobBase(t *testing.T) {
	for name, want := range map[string]string{
		"test (1)":                "test",
		"(linux)":                 "(linux)",
		"caller / test (linux)":   "caller / test",
		"caller (linux) / build":  "caller / build",
		"caller (linux) / (unit)": "caller / (unit)",
	} {
		assert.Equal(t, want, JobBase(name), name)
	}
}

func TestBuildJobView_AJobThatStartedCountsWhateverItsTimestamps(t *testing.T) {
	timed := overviewRun(1, "success", 0, overviewJob{"build", 0, time.Minute})
	instant := overviewRun(1, "success", 1, overviewJob{"build", 0, 0})
	unfinished := overviewRun(1, "success", 2, overviewJob{"build", 0, time.Minute})
	unfinished.Jobs[0].CompletedAt = time.Time{}
	for _, rd := range []*model.RunDetail{&timed, &instant, &unfinished} {
		at := rd.Jobs[0].StartedAt
		rd.Jobs[0].Steps = []model.Step{{Name: "echo", Conclusion: "success", StartedAt: at, CompletedAt: at}}
	}
	details := []model.RunDetail{timed, instant, unfinished}

	v := BuildJobView(model.Workflow{ID: 1, Name: "CI"}, "build", details, details, overviewStart, overviewEnd, nil)

	require.Len(t, v.Shards, 1)
	assert.Equal(t, 3, v.Shards[0].Runs)
	assert.Equal(t, 3, v.Weeks[0].Runs)
	require.Len(t, v.Steps, 1)
	assert.Equal(t, 3, v.Steps[0].Runs)
	assert.Equal(t, Duration(30*time.Second), v.Shards[0].Typical, "timed over the runs whose job has both timestamps: 0 and 1 minute")
}

func TestJobBase_ASlashInsideMatrixValuesIsNotACallerBoundary(t *testing.T) {
	assert.Equal(t, "test", JobBase("test (linux / amd64)"))
	assert.Equal(t, "caller / test", JobBase("caller (a / b) / test (linux / arm64)"))
}

func TestBuildJobView_AStepShareCountsOnlyTheStepsOfTimedJobs(t *testing.T) {
	timedRun := overviewRun(1, "success", 0, overviewJob{"build", 0, time.Minute})
	untimedRun := overviewRun(1, "success", 1, overviewJob{"build", 0, 10 * time.Minute})
	untimedRun.Jobs[0].CompletedAt = time.Time{}
	for _, rd := range []*model.RunDetail{&timedRun, &untimedRun} {
		j := &rd.Jobs[0]
		end := j.StartedAt.Add(time.Minute)
		if rd == &untimedRun {
			end = j.StartedAt.Add(10 * time.Minute)
		}
		j.Steps = []model.Step{{Name: "work", Conclusion: "success", StartedAt: j.StartedAt, CompletedAt: end}}
	}
	details := []model.RunDetail{timedRun, untimedRun}

	v := BuildJobView(model.Workflow{ID: 1, Name: "CI"}, "build", details, details, overviewStart, overviewEnd, nil)

	require.Len(t, v.Steps, 1)
	assert.Equal(t, 2, v.Steps[0].Runs)
	assert.InDelta(t, 100, v.Steps[0].PctOfJobTime, 0.001)
}

func TestBuildJobView_AJobWithoutAStartCountsWhenAStepOfItStarted(t *testing.T) {
	rd := overviewRun(1, "success", 0, overviewJob{"build", 0, time.Minute})
	j := &rd.Jobs[0]
	j.Steps = []model.Step{{Name: "checkout", Conclusion: "success", StartedAt: j.StartedAt, CompletedAt: j.CompletedAt}}
	j.StartedAt, j.CompletedAt = time.Time{}, time.Time{}
	details := []model.RunDetail{rd}

	v := BuildJobView(model.Workflow{ID: 1, Name: "CI"}, "build", details, details, overviewStart, overviewEnd, nil)

	require.Len(t, v.Shards, 1)
	assert.Equal(t, 1, v.Shards[0].Runs)
	require.Len(t, v.Steps, 1)
	assert.Equal(t, 1, v.Steps[0].Runs)
}
