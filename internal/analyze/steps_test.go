package analyze

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/model"
)

func makeStepDetails() []model.RunDetail {
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	var details []model.RunDetail

	for i := range 10 {
		start := base.Add(time.Duration(i) * time.Hour)
		details = append(details, model.RunDetail{
			Run: model.WorkflowRun{
				ID:         int64(2000 + i),
				WorkflowID: 200,
				StartedAt:  start,
				UpdatedAt:  start.Add(10 * time.Minute),
			},
			Jobs: []model.Job{
				{
					Name:        "build",
					StartedAt:   start,
					CompletedAt: start.Add(8 * time.Minute),
					Steps: []model.Step{
						{Name: "Checkout", StartedAt: start, CompletedAt: start.Add(5 * time.Second)},
						{Name: "Setup Go", StartedAt: start.Add(5 * time.Second), CompletedAt: start.Add(30 * time.Second)},
						{Name: "Run tests", StartedAt: start.Add(30 * time.Second), CompletedAt: start.Add(6 * time.Minute)},
						{Name: "Build binary", StartedAt: start.Add(6 * time.Minute), CompletedAt: start.Add(8 * time.Minute)},
					},
				},
			},
		})
	}
	return details
}

func TestStepAnalyzer_BasicOutput(t *testing.T) {
	details := makeStepDetails()
	analyzer := StepAnalyzer{}
	findings, err := analyzer.Analyze(context.Background(), &AnalysisContext{Details: details})
	require.NoError(t, err)
	require.NotEmpty(t, findings)

	d, ok := findings[0].Detail.(StepTimingDetail)
	require.True(t, ok)
	assert.Equal(t, "build", d.JobName)
	assert.Equal(t, 10, d.TotalRuns)

	// Top 3 steps by duration should be: Run tests, Build binary, Setup Go
	require.Len(t, d.Steps, 3)
	assert.Equal(t, "Run tests", d.Steps[0].Name)
	assert.Equal(t, "Build binary", d.Steps[1].Name)
	assert.Equal(t, "Setup Go", d.Steps[2].Name)

	// Run tests takes ~5.5min of 8min job ≈ 69%
	assert.Greater(t, d.Steps[0].PctOfJob, 50.0)
}

func TestStepAnalyzer_TooFewRuns(t *testing.T) {
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	details := []model.RunDetail{
		{
			Run: model.WorkflowRun{WorkflowID: 1, StartedAt: base, UpdatedAt: base.Add(5 * time.Minute)},
			Jobs: []model.Job{
				{
					Name:        "build",
					StartedAt:   base,
					CompletedAt: base.Add(5 * time.Minute),
					Steps: []model.Step{
						{Name: "test", StartedAt: base, CompletedAt: base.Add(4 * time.Minute)},
					},
				},
			},
		},
	}
	analyzer := StepAnalyzer{}
	findings, err := analyzer.Analyze(context.Background(), &AnalysisContext{Details: details})
	require.NoError(t, err)
	assert.Empty(t, findings, "should not report steps with too few runs")
}

func TestStepAnalyzer_EmptyInput(t *testing.T) {
	analyzer := StepAnalyzer{}
	findings, err := analyzer.Analyze(context.Background(), &AnalysisContext{})
	require.NoError(t, err)
	assert.Empty(t, findings)
}

func TestStepTimingDetail_Type(t *testing.T) {
	d := StepTimingDetail{}
	assert.Equal(t, "steps", d.DetailType())
}

func TestStepAnalyzer_JobMedianIgnoresFetchOrder(t *testing.T) {
	// "build" lasts 10s, 100s, 20s in fetch order: median 20s, not the middle
	// element. "lint" always lasts 30s, so it is the slower job.
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	var details []model.RunDetail
	for i, buildSeconds := range []int{10, 100, 20} {
		start := base.Add(time.Duration(i) * time.Hour)
		details = append(details, model.RunDetail{
			Run: model.WorkflowRun{ID: int64(3000 + i), WorkflowID: 300, StartedAt: start},
			Jobs: []model.Job{
				{
					Name: "build", StartedAt: start, CompletedAt: start.Add(time.Duration(buildSeconds) * time.Second),
					Steps: []model.Step{{Name: "Compile", StartedAt: start, CompletedAt: start.Add(5 * time.Second)}},
				},
				{
					Name: "lint", StartedAt: start, CompletedAt: start.Add(30 * time.Second),
					Steps: []model.Step{{Name: "Lint", StartedAt: start, CompletedAt: start.Add(15 * time.Second)}},
				},
			},
		})
	}

	findings, err := StepAnalyzer{}.Analyze(context.Background(), &AnalysisContext{Details: details})
	require.NoError(t, err)
	require.Len(t, findings, 2)

	byJob := make(map[string]StepTimingDetail)
	var order []string
	for _, f := range findings {
		d, ok := f.Detail.(StepTimingDetail)
		require.True(t, ok)
		byJob[d.JobName] = d
		order = append(order, d.JobName)
	}
	assert.Equal(t, []string{"lint", "build"}, order, "jobs are ranked by median duration")
	require.Len(t, byJob["build"].Steps, 1)
	assert.InDelta(t, 25.0, byJob["build"].Steps[0].PctOfJob, 0.01, "5s of a 20s median job")
}

func stepRun(id, wfID int64, conclusion, job string, steps map[string]time.Duration) model.RunDetail {
	start := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC).Add(time.Duration(id) * time.Hour)
	var (
		jobSteps []model.Step
		at       = start
	)
	for _, name := range slices.Sorted(maps.Keys(steps)) {
		jobSteps = append(jobSteps, model.Step{Name: name, StartedAt: at, CompletedAt: at.Add(steps[name])})
		at = at.Add(steps[name])
	}
	return model.RunDetail{
		Run:  model.WorkflowRun{ID: id, WorkflowID: wfID, Conclusion: conclusion, CreatedAt: start, StartedAt: start, UpdatedAt: at},
		Jobs: []model.Job{{Name: job, Conclusion: conclusion, StartedAt: start, CompletedAt: at, Steps: jobSteps}},
	}
}

func TestStepTotals_SumsAStepAcrossWorkflowsJobsAndConclusions(t *testing.T) {
	all := []model.RunDetail{
		stepRun(1, 100, "success", "unit", map[string]time.Duration{"Install": time.Minute, "Run tests": 9 * time.Minute}),
		stepRun(2, 100, "failure", "unit", map[string]time.Duration{"Install": time.Minute, "Run tests": 4 * time.Minute}),
		stepRun(3, 200, "success", "e2e", map[string]time.Duration{"Install": time.Minute, "Run tests": 3 * time.Minute, "Upload": time.Minute}),
	}

	totals := stepTotals(&AnalysisContext{AllDetails: all})

	require.Len(t, totals, 3)
	assert.Equal(t, StepTotal{Name: "Run tests", Total: Duration(16 * time.Minute), Runs: 3, Jobs: 2, Workflows: 2, PctOfJobTime: 80}, totals[0])
	assert.Equal(t, StepTotal{Name: "Install", Total: Duration(3 * time.Minute), Runs: 3, Jobs: 2, Workflows: 2, PctOfJobTime: 15}, totals[1])
	assert.Equal(t, StepTotal{Name: "Upload", Total: Duration(time.Minute), Runs: 1, Jobs: 1, Workflows: 1, PctOfJobTime: 5}, totals[2])
}

func TestStepTotals_CountsMatrixVariantsAsOneJob(t *testing.T) {
	all := []model.RunDetail{
		stepRun(1, 100, "success", "e2e (1, 3)", map[string]time.Duration{"Run tests": time.Minute}),
		stepRun(2, 100, "success", "e2e (2, 3)", map[string]time.Duration{"Run tests": time.Minute}),
	}

	totals := stepTotals(&AnalysisContext{AllDetails: all})

	require.Len(t, totals, 1)
	assert.Equal(t, 1, totals[0].Jobs)
	assert.Equal(t, 2, totals[0].Runs)
}

func TestStepTotals_KeepsTheTenLargest(t *testing.T) {
	steps := make(map[string]time.Duration)
	for i := range 12 {
		steps[fmt.Sprintf("step %02d", i)] = time.Duration(i+1) * time.Minute
	}

	totals := stepTotals(&AnalysisContext{AllDetails: []model.RunDetail{stepRun(1, 100, "success", "build", steps)}})

	require.Len(t, totals, 10)
	assert.Equal(t, "step 11", totals[0].Name)
	assert.Equal(t, "step 02", totals[9].Name)
}

func TestEngine_ResultCarriesStepTotals(t *testing.T) {
	details := makeStepDetails()

	result := NewEngine(DefaultAnalyzers()...).Run(context.Background(), details, details, nil, nil)

	require.NotEmpty(t, result.StepTotals)
	assert.Equal(t, "Run tests", result.StepTotals[0].Name)
}
