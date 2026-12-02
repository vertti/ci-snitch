package analyze

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/model"
)

var pushBase = time.Date(2026, 5, 4, 9, 0, 0, 0, time.UTC)

// pushRun is a first-attempt pull-request run of commit sha on the branch
// "feature", created and ended the given times after pushBase.
func pushRun(workflowID int64, sha string, created, ended time.Duration) model.RunDetail {
	return model.RunDetail{
		Run: model.WorkflowRun{
			ID: int64(created/time.Second)*10 + workflowID, WorkflowID: workflowID, Event: "pull_request", HeadBranch: "feature", HeadSHA: sha,
			Status: "completed", Conclusion: conclusionSuccess, RunAttempt: 1,
			CreatedAt: pushBase.Add(created), StartedAt: pushBase.Add(created), UpdatedAt: pushBase.Add(ended),
		},
		Jobs: []model.Job{{Name: "build", StartedAt: pushBase.Add(created), CompletedAt: pushBase.Add(ended)}},
	}
}

func pushWaitOf(runs ...model.RunDetail) *PushWait {
	return pushWait(&AnalysisContext{AllDetails: runs, WorkflowNames: map[int64]string{1: "CI", 2: "Lint"}, DefaultBranch: "main"})
}

func TestPushWait_IsTheTimeFromAPushToTheEndOfItsLastRun(t *testing.T) {
	var runs []model.RunDetail
	for i, sha := range []string{"a", "b", "c"} {
		at := time.Duration(i) * time.Hour
		ci := 5*time.Minute + time.Duration(i)*time.Minute
		runs = append(runs,
			pushRun(1, sha, at, at+ci),
			pushRun(2, sha, at+10*time.Second, at+2*time.Minute))
	}

	wait := pushWaitOf(runs...)

	require.NotNil(t, wait)
	assert.Equal(t, 3, wait.Pushes)
	assert.Equal(t, Duration(6*time.Minute), wait.P50)
	assert.Equal(t, Duration(6*time.Minute+48*time.Second), wait.P90)
	assert.Equal(t, []PushWaitLast{{Workflow: "CI", Pushes: 3, PctOfPushes: 100, Lead: Duration(4 * time.Minute), workflowID: 1}}, wait.Last)
}

func TestPushWait_RunsThatStartMoreThanTwoMinutesAfterThePushAreNotPartOfIt(t *testing.T) {
	wait := pushWaitOf(
		pushRun(1, "a", 0, 5*time.Minute),
		pushRun(2, "a", 2*time.Minute, 4*time.Minute),
		pushRun(2, "a", 30*time.Minute, 50*time.Minute),
	)

	require.NotNil(t, wait)
	assert.Equal(t, 1, wait.Pushes)
	assert.Equal(t, Duration(5*time.Minute), wait.P50)
}

func TestPushWait_CountsOnlyPushesOffTheDefaultBranchThatRanToTheEnd(t *testing.T) {
	onMain := pushRun(1, "m", 0, 9*time.Minute)
	onMain.Run.Event, onMain.Run.HeadBranch = "push", "main"
	scheduled := pushRun(1, "s", time.Hour, time.Hour+9*time.Minute)
	scheduled.Run.Event = "schedule"
	superseded := pushRun(1, "x", 2*time.Hour, 2*time.Hour+time.Minute)
	superseded.Run.Conclusion = "cancelled"
	skipped := pushRun(2, "k", 3*time.Hour, 3*time.Hour)
	skipped.Run.Conclusion = conclusionSkipped
	rerun := pushRun(2, "k", 3*time.Hour+time.Second, 5*time.Hour)
	rerun.Run.RunAttempt = 2
	branchPush := pushRun(1, "k", 3*time.Hour, 3*time.Hour+7*time.Minute)
	branchPush.Run.Event = "push"

	wait := pushWaitOf(onMain, scheduled, superseded, skipped, rerun, branchPush)

	require.NotNil(t, wait)
	assert.Equal(t, 1, wait.Pushes)
	assert.Equal(t, Duration(7*time.Minute), wait.P50)
	assert.Equal(t, []PushWaitLast{{Workflow: "CI", Pushes: 1, PctOfPushes: 100, workflowID: 1}}, wait.Last)
}

func TestPushWait_APushWithARunThatNeverGotAJobDoesNotCount(t *testing.T) {
	neverApproved := pushRun(2, "a", time.Second, 3*time.Hour)
	neverApproved.Run.Conclusion, neverApproved.Jobs = "failure", nil
	alone := pushRun(1, "b", time.Hour, 4*time.Hour)
	alone.Run.Conclusion, alone.Jobs = "action_required", nil

	wait := pushWaitOf(
		pushRun(1, "a", 0, 5*time.Minute), neverApproved,
		alone,
		pushRun(1, "c", 2*time.Hour, 2*time.Hour+8*time.Minute),
	)

	require.NotNil(t, wait)
	assert.Equal(t, 1, wait.Pushes)
	assert.Equal(t, Duration(8*time.Minute), wait.P50)
}

func TestPushWait_IsLeftOutWithoutADefaultBranchOrAPush(t *testing.T) {
	run := pushRun(1, "a", 0, 5*time.Minute)

	assert.Nil(t, pushWait(&AnalysisContext{AllDetails: []model.RunDetail{run}}))
	assert.Nil(t, pushWaitOf())
}

func TestEngine_ReportsPushWaitWhenTheDefaultBranchIsKnown(t *testing.T) {
	runs := []model.RunDetail{pushRun(1, "a", 0, 5*time.Minute)}
	engine := NewEngine()

	unknown := engine.Run(t.Context(), runs, runs, nil, nil)
	assert.Nil(t, unknown.PushWait)

	engine.DefaultBranch = "main"
	known := engine.Run(t.Context(), runs, runs, nil, nil)
	require.NotNil(t, known.PushWait)
	assert.Equal(t, 1, known.PushWait.Pushes)
}

func TestPushWait_EndsWhenTheLastJobEndsNotWhenTheRunWasLastUpdated(t *testing.T) {
	lint := pushRun(2, "a", 10*time.Second, 2*time.Minute)
	lint.Run.UpdatedAt = pushBase.Add(24 * time.Hour)

	wait := pushWaitOf(pushRun(1, "a", 0, 5*time.Minute), lint)

	require.NotNil(t, wait)
	assert.Equal(t, Duration(5*time.Minute), wait.P50)
	assert.Equal(t, []PushWaitLast{{Workflow: "CI", Pushes: 1, PctOfPushes: 100, Lead: Duration(3 * time.Minute), workflowID: 1}}, wait.Last)
}

func TestPushWait_APushThatStartedBeforeTheWindowDoesNotCount(t *testing.T) {
	since := pushBase.Add(time.Minute)
	before := pushRun(1, "a", 50*time.Second, 20*time.Minute)
	after := pushRun(2, "a", 70*time.Second, 5*time.Minute)
	inside := pushRun(1, "b", time.Hour, time.Hour+6*time.Minute)

	wait := pushWait(&AnalysisContext{
		AllDetails: []model.RunDetail{after, inside}, WorkflowNames: map[int64]string{1: "CI", 2: "Lint"}, DefaultBranch: "main",
		Lead: Lead{AllDetails: []model.RunDetail{before}, Since: since},
	})

	require.NotNil(t, wait)
	assert.Equal(t, 1, wait.Pushes)
	assert.Equal(t, Duration(6*time.Minute), wait.P50)
}

func TestPushWait_WorkflowsThatShareANameAreCountedApart(t *testing.T) {
	ac := &AnalysisContext{
		AllDetails: []model.RunDetail{
			pushRun(1, "a", 0, 5*time.Minute), pushRun(2, "a", 0, 2*time.Minute),
			pushRun(1, "b", time.Hour, time.Hour+2*time.Minute), pushRun(2, "b", time.Hour, time.Hour+6*time.Minute),
		},
		WorkflowNames: map[int64]string{1: "CI", 2: "CI"}, DefaultBranch: "main",
	}

	wait := pushWait(ac)

	require.NotNil(t, wait)
	assert.ElementsMatch(t, []PushWaitLast{
		{Workflow: "CI", Pushes: 1, PctOfPushes: 50, Lead: Duration(3 * time.Minute), workflowID: 1},
		{Workflow: "CI", Pushes: 1, PctOfPushes: 50, Lead: Duration(4 * time.Minute), workflowID: 2},
	}, wait.Last)
}

func TestPushWait_APushWithARunWhoseJobsWereNotAllReadDoesNotCount(t *testing.T) {
	truncated := pushRun(2, "a", 10*time.Second, 2*time.Minute)
	truncated.Truncated = true

	wait := pushWaitOf(pushRun(1, "a", 0, 5*time.Minute), truncated, pushRun(1, "b", time.Hour, time.Hour+8*time.Minute))

	require.NotNil(t, wait)
	assert.Equal(t, 1, wait.Pushes)
	assert.Equal(t, Duration(8*time.Minute), wait.P50)
}
