package analyze

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/model"
)

func step(name string, seconds int, conclusion string) model.Step {
	return model.Step{Name: name, Conclusion: conclusion, CompletedAt: time.Time{}.Add(time.Duration(seconds) * time.Second)}
}

// runWithSteps lays the steps end to end in one "build" job of run i; each
// step's CompletedAt carries its length in until then.
func runWithSteps(i int, conclusion string, steps ...model.Step) model.RunDetail {
	start := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Hour)
	at := start
	for s := range steps {
		length := steps[s].CompletedAt.Sub(time.Time{}) + time.Duration(i%3)*time.Second
		steps[s].StartedAt, steps[s].CompletedAt = at, at.Add(length)
		at = at.Add(length)
	}
	return model.RunDetail{
		Run: model.WorkflowRun{
			ID: int64(5000 + i), WorkflowID: 500, Status: "completed", Conclusion: conclusion,
			HeadSHA: "abc12345", CreatedAt: start, StartedAt: start, UpdatedAt: at,
		},
		Jobs: []model.Job{{Name: "build", Conclusion: conclusion, StartedAt: start, CompletedAt: at, Steps: steps}},
	}
}

func successfulOnly(all []model.RunDetail) []model.RunDetail {
	var details []model.RunDetail
	for i := range all {
		if all[i].Run.Conclusion == "success" {
			details = append(details, all[i])
		}
	}
	return details
}

func foundStepRegressions(t *testing.T, all []model.RunDetail) []ChangePointDetail {
	t.Helper()
	result := NewEngine(DefaultAnalyzers()...).Run(context.Background(), successfulOnly(all), all, nil, map[int64]string{500: "CI"})
	var found []ChangePointDetail
	for _, f := range result.Findings {
		if f.Type != TypeStepChangepoint {
			continue
		}
		d, ok := f.Detail.(ChangePointDetail)
		require.True(t, ok)
		found = append(found, d)
	}
	return found
}

func TestStepChangePoints_FindAStepThatGotSlowerAndStayedSlower(t *testing.T) {
	var all []model.RunDetail
	for i := range 60 {
		upload := 13
		if i >= 30 {
			upload = 98
		}
		all = append(all, runWithSteps(i, "success", step("Checkout", 5, "success"), step("Upload logs", upload, "success")))
	}

	found := foundStepRegressions(t, all)

	require.Len(t, found, 1)
	assert.Equal(t, "CI", found[0].WorkflowName)
	assert.Equal(t, "build", found[0].JobName)
	assert.Equal(t, "Upload logs", found[0].StepName)
	assert.Equal(t, CategoryRegression, found[0].Category)
	assert.InDelta(t, 14, time.Duration(found[0].BeforeMean).Seconds(), 1)
	assert.InDelta(t, 99, time.Duration(found[0].AfterMean).Seconds(), 1)
}

func TestStepChangePoints_SeeAStepThatOnlyRunsInFailedJobs(t *testing.T) {
	var all []model.RunDetail
	for i := range 80 {
		if i%2 == 0 {
			all = append(all, runWithSteps(i, "success", step("Run tests", 60, "success")))
			continue
		}
		save := 2
		if i >= 40 {
			save = 175
		}
		all = append(all, runWithSteps(i, "failure", step("Run tests", 60, "failure"), step("Save test results", save, "success")))
	}

	found := foundStepRegressions(t, all)

	require.Len(t, found, 1)
	assert.Equal(t, "Save test results", found[0].StepName)
}

func TestStepChangePoints_IgnoreRunsWhereTheStepItselfFailed(t *testing.T) {
	var all []model.RunDetail
	for i := range 60 {
		if i < 40 {
			all = append(all, runWithSteps(i, "success", step("Run tests", 60, "success")))
			continue
		}
		all = append(all, runWithSteps(i, "failure", step("Run tests", 600, "failure")))
	}

	assert.Empty(t, foundStepRegressions(t, all))
}

func TestStepChangePoints_ReportOnlyRegressions(t *testing.T) {
	var faster, undone []model.RunDetail
	for i := range 60 {
		upload := 98
		if i >= 30 {
			upload = 13
		}
		faster = append(faster, runWithSteps(i, "success", step("Upload logs", upload, "success")))

		upload = 13
		if i >= 20 && i < 30 {
			upload = 98
		}
		undone = append(undone, runWithSteps(i, "success", step("Upload logs", upload, "success")))
	}

	assert.Empty(t, foundStepRegressions(t, faster), "a step that got faster")
	assert.Empty(t, foundStepRegressions(t, undone), "a slowdown that was undone")
}

func TestStepChangePoints_LeaveJobChangePointsAsTheyWere(t *testing.T) {
	var all []model.RunDetail
	for i := range 60 {
		upload, build := 13, 60
		if i >= 30 {
			upload = 98
		}
		if i >= 45 {
			build = 75
		}
		all = append(all, runWithSteps(i, "success", step("Build", build, "success"), step("Upload logs", upload, "success")))
	}
	jobChangePoints := func(analyzers ...Analyzer) []Finding {
		var found []Finding
		for _, f := range NewEngine(analyzers...).Run(context.Background(), all, all, nil, nil).Findings {
			if f.Type == TypeChangepoint {
				found = append(found, f)
			}
		}
		return found
	}

	alone := jobChangePoints(ChangePointAnalyzer{})
	require.NotEmpty(t, alone)
	assert.Equal(t, alone, jobChangePoints(ChangePointAnalyzer{}, StepChangePointAnalyzer{}))
}
