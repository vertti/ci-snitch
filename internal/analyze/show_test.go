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

	v := BuildWorkflowView(model.Workflow{ID: 1, Name: "CI", Path: ".github/workflows/ci.yml"}, successful, all, overviewStart, overviewEnd)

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

	v := BuildWorkflowView(model.Workflow{ID: 1, Name: "CI"}, successful, all, overviewStart, overviewEnd)

	require.NotNil(t, v.Jobs)
	require.Len(t, v.Jobs.Rows, 2)
	assert.Equal(t, "test", v.Jobs.Rows[0].JobGroup, "matrix shards are one row")
	assert.Equal(t, "build", v.Jobs.Rows[1].JobGroup)
	assert.InDelta(t, 5*4.0/60/2, v.Jobs.Rows[1].RunnerHoursPerWeek, 0.001, "the failed run counts")
}

func TestBuildWorkflowView_WeeksRunFromSinceAndTheLastOneEndsWithTheWindow(t *testing.T) {
	successful, all := showFixture()
	until := overviewStart.AddDate(0, 0, 10)

	v := BuildWorkflowView(model.Workflow{ID: 1, Name: "CI"}, successful, all, overviewStart, until)

	require.Len(t, v.Weeks, 2)
	first, last := v.Weeks[0], v.Weeks[1]
	assert.Equal(t, overviewStart, first.Start)
	assert.Equal(t, 7, first.Days)
	assert.Equal(t, 3, first.Runs)
	assert.Equal(t, Duration(13*time.Minute), first.Typical)
	assert.InDelta(t, (3*4+10+5+6+3+8+4)/60.0, first.RunnerHours, 0.001)

	assert.Equal(t, overviewStart.AddDate(0, 0, 7), last.Start)
	assert.Equal(t, 3, last.Days)
	assert.Equal(t, 2, last.Runs, "the failed run counts as a run")
	assert.Equal(t, Duration(25*time.Minute), last.Typical, "only successful runs are timed")
}

func TestBuildWorkflowView_ALastWeekOfHoursCountsAsADay(t *testing.T) {
	successful, all := showFixture()

	v := BuildWorkflowView(model.Workflow{ID: 1, Name: "CI"}, successful, all, overviewStart, overviewStart.AddDate(0, 0, 7).Add(3*time.Hour))

	require.Len(t, v.Weeks, 2)
	assert.Equal(t, 1, v.Weeks[1].Days)
}
