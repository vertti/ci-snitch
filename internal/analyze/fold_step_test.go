package analyze

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/model"
)

func stepRegression(workflow, job, stepName string, day float64, gained time.Duration) Finding {
	date := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(day * 24 * float64(time.Hour)))
	return Finding{Type: TypeStepChangepoint, Detail: ChangePointDetail{
		WorkflowName: workflow, JobName: job, StepName: stepName, Date: date,
		BeforeMean: Duration(20 * time.Second), AfterMean: Duration(20*time.Second + gained), Category: CategoryRegression,
	}}
}

func foldedDetails(t *testing.T, findings ...Finding) []ChangePointDetail {
	t.Helper()
	var details []ChangePointDetail
	for _, f := range foldSameStep(findings) {
		d, ok := f.Detail.(ChangePointDetail)
		require.True(t, ok)
		details = append(details, d)
	}
	return details
}

func TestFoldSameStep_OneStepSlowerInThreeJobsWithinTwoDaysIsOneFindingCarriedByTheLargest(t *testing.T) {
	folded := foldedDetails(t,
		stepRegression("CI", "lint", "Install dependencies", 0, 30*time.Second),
		stepRegression("CI", "test", "Install dependencies", 0.5, 70*time.Second),
		stepRegression("Release", "build", "Install dependencies", 2, 20*time.Second),
	)

	require.Len(t, folded, 1)
	assert.Equal(t, "test", folded[0].JobName)
	assert.Equal(t, []JobRef{{"CI", "lint"}, {"Release", "build"}}, folded[0].OtherJobs)
}

func TestFoldSameStep_ShiftsMoreThanTwoDaysAfterTheFirstStayTheirOwnFinding(t *testing.T) {
	folded := foldedDetails(t,
		stepRegression("CI", "lint", "Install dependencies", 0, 30*time.Second),
		stepRegression("CI", "test", "Install dependencies", 1.5, 70*time.Second),
		stepRegression("CI", "build", "Install dependencies", 2.5, 20*time.Second),
	)

	require.Len(t, folded, 2)
	assert.Equal(t, "test", folded[0].JobName)
	assert.Equal(t, []JobRef{{"CI", "lint"}}, folded[0].OtherJobs)
	assert.Equal(t, "build", folded[1].JobName)
	assert.Empty(t, folded[1].OtherJobs)
}

func TestFoldSameStep_DifferentStepsOnTheSameDayStayApart(t *testing.T) {
	folded := foldedDetails(t,
		stepRegression("CI", "lint", "Install dependencies", 0, 30*time.Second),
		stepRegression("CI", "lint", "Run linter", 0, 70*time.Second),
	)

	require.Len(t, folded, 2)
	assert.Empty(t, folded[0].OtherJobs)
	assert.Empty(t, folded[1].OtherJobs)
}

func TestStepChangePoints_AStepThatGotSlowerInTwoJobsAtOnceIsOneFinding(t *testing.T) {
	var all []model.RunDetail
	for i := range 60 {
		install := 13
		if i >= 30 {
			install = 98
		}
		run := runWithSteps(i, "success", step("Install dependencies", install, "success"))
		test := run.Jobs[0]
		test.Name = "test"
		test.Steps = []model.Step{step("Install dependencies", install+20, "success")}
		test.Steps[0].StartedAt = run.Jobs[0].StartedAt
		test.Steps[0].CompletedAt = test.Steps[0].StartedAt.Add(time.Duration(install+20) * time.Second)
		test.CompletedAt = test.Steps[0].CompletedAt
		run.Jobs = append(run.Jobs, test)
		all = append(all, run)
	}

	result := NewEngine(DefaultAnalyzers()...).Run(context.Background(), all, all, nil, map[int64]string{500: "CI"})

	var found []ChangePointDetail
	for _, f := range result.Findings {
		if d, ok := f.Detail.(ChangePointDetail); ok && f.Type == TypeStepChangepoint {
			found = append(found, d)
		}
	}
	require.Len(t, found, 1)
	assert.Equal(t, "Install dependencies", found[0].StepName)
	assert.Len(t, found[0].OtherJobs, 1)
}
