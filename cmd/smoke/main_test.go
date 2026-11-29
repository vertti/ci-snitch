package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/model"
)

var smokeNow = time.Date(2026, 1, 31, 12, 0, 0, 0, time.UTC)

func runsByWorkflow(ranAt map[int64]time.Time) func(model.Workflow, time.Time) ([]model.WorkflowRun, error) {
	return func(wf model.Workflow, since time.Time) ([]model.WorkflowRun, error) {
		at, ok := ranAt[wf.ID]
		if !ok || at.Before(since) {
			return nil, nil
		}
		return []model.WorkflowRun{{ID: wf.ID, WorkflowID: wf.ID, CreatedAt: at}}, nil
	}
}

func TestPickTarget_SkipsAWorkflowWithoutRecentRuns(t *testing.T) {
	workflows := []model.Workflow{{ID: 1, Name: "Release"}, {ID: 2, Name: "CI"}}

	got, err := pickTarget(workflows, runsByWorkflow(map[int64]time.Time{2: smokeNow.Add(-time.Hour)}), smokeNow)

	require.NoError(t, err)
	assert.Equal(t, "CI", got.wf.Name)
	assert.Len(t, got.runs, 1)
	assert.Equal(t, smokeNow.AddDate(0, 0, -3), got.since)
}

func TestPickTarget_LooksBackThirtyDaysWhenNothingRanInThree(t *testing.T) {
	workflows := []model.Workflow{{ID: 1, Name: "CI"}}

	got, err := pickTarget(workflows, runsByWorkflow(map[int64]time.Time{1: smokeNow.AddDate(0, 0, -10)}), smokeNow)

	require.NoError(t, err)
	assert.Len(t, got.runs, 1)
	assert.Equal(t, smokeNow.AddDate(0, 0, -30), got.since)
}

func TestPickTarget_FailsWhenNoWorkflowHasARun(t *testing.T) {
	workflows := []model.Workflow{{ID: 1, Name: "CI"}}

	_, err := pickTarget(workflows, runsByWorkflow(nil), smokeNow)

	require.ErrorContains(t, err, "nothing was exercised")
}

func TestPickTarget_FailsWhenTheRepoHasNoWorkflows(t *testing.T) {
	_, err := pickTarget(nil, runsByWorkflow(nil), smokeNow)

	require.ErrorContains(t, err, "nothing was exercised")
}
