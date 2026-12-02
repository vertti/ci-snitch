package analyze

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/model"
)

func TestPipelineAnalyzer_DetectsStages(t *testing.T) {
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)

	// Model the Deploy Test Env pattern:
	// Stage 1: 4 parallel test jobs (start together, ~8min)
	// Stage 2: Merge artifacts (serial, ~15s)
	// Stage 3: 2 parallel build jobs (~4min)
	// Stage 4: Deploy (serial, ~10min)
	var details []model.RunDetail
	for i := range 10 {
		start := base.Add(time.Duration(i) * time.Hour)
		details = append(details, model.RunDetail{
			Run: model.WorkflowRun{
				ID: int64(7000 + i), WorkflowID: 700,
				Status: "completed", Conclusion: "success",
				CreatedAt: start, StartedAt: start,
				UpdatedAt: start.Add(23 * time.Minute),
			},
			Jobs: []model.Job{
				{Name: "Unit tests", StartedAt: start, CompletedAt: start.Add(4 * time.Minute)},
				{Name: "Integration tests (1, 3)", StartedAt: start, CompletedAt: start.Add(8 * time.Minute)},
				{Name: "Integration tests (2, 3)", StartedAt: start, CompletedAt: start.Add(8 * time.Minute)},
				{Name: "Integration tests (3, 3)", StartedAt: start, CompletedAt: start.Add(7 * time.Minute)},
				{Name: "Merge artifacts", StartedAt: start.Add(9 * time.Minute), CompletedAt: start.Add(9*time.Minute + 15*time.Second)},
				{Name: "Build lab", StartedAt: start.Add(10 * time.Minute), CompletedAt: start.Add(14 * time.Minute)},
				{Name: "Build admin", StartedAt: start.Add(10 * time.Minute), CompletedAt: start.Add(13 * time.Minute)},
				{Name: "Deploy to Test", StartedAt: start.Add(14 * time.Minute), CompletedAt: start.Add(23 * time.Minute)},
			},
		})
	}

	analyzer := PipelineAnalyzer{}
	findings, err := analyzer.Analyze(context.Background(), &AnalysisContext{
		Details:       details,
		WorkflowNames: map[int64]string{700: "Deploy Test Environment"},
	})
	require.NoError(t, err)
	require.Len(t, findings, 1)

	d, ok := findings[0].Detail.(PipelineDetail)
	require.True(t, ok)

	assert.Equal(t, "Deploy Test Environment", d.Workflow)
	assert.Equal(t, 10, d.TotalRuns)
	assert.Greater(t, d.Parallelism, 0.3, "should detect meaningful parallelism")
	assert.GreaterOrEqual(t, len(d.Stages), 3, "should detect at least 3 stages")

	// Deploy to Test should be the critical path (longest stage)
	assert.Equal(t, "Deploy to Test", d.CriticalPath)
}

func TestPipelineAnalyzer_SingleJobWorkflow(t *testing.T) {
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	var details []model.RunDetail
	for i := range 10 {
		start := base.Add(time.Duration(i) * time.Hour)
		details = append(details, model.RunDetail{
			Run: model.WorkflowRun{
				ID: int64(8000 + i), WorkflowID: 800,
				Status: "completed", Conclusion: "success",
				CreatedAt: start, StartedAt: start,
				UpdatedAt: start.Add(5 * time.Minute),
			},
			Jobs: []model.Job{
				{Name: "build", StartedAt: start, CompletedAt: start.Add(5 * time.Minute)},
			},
		})
	}

	analyzer := PipelineAnalyzer{}
	findings, err := analyzer.Analyze(context.Background(), &AnalysisContext{
		Details:       details,
		WorkflowNames: map[int64]string{800: "Simple CI"},
	})
	require.NoError(t, err)
	assert.Empty(t, findings, "single-job workflows should not produce pipeline findings")
}

func TestDetectStages(t *testing.T) {
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	jobs := []model.Job{
		// Stage 1: 3 parallel jobs starting within seconds
		{Name: "test-a", StartedAt: base, CompletedAt: base.Add(5 * time.Minute)},
		{Name: "test-b", StartedAt: base.Add(1 * time.Second), CompletedAt: base.Add(4 * time.Minute)},
		{Name: "test-c", StartedAt: base.Add(2 * time.Second), CompletedAt: base.Add(6 * time.Minute)},
		// Stage 2: starts after stage 1
		{Name: "deploy", StartedAt: base.Add(7 * time.Minute), CompletedAt: base.Add(15 * time.Minute)},
	}

	stages := detectStages(jobs)
	require.Len(t, stages, 2)
	assert.Len(t, stages[0].jobs, 3, "first stage should have 3 parallel jobs")
	assert.Len(t, stages[1].jobs, 1, "second stage should have 1 job")
	assert.Equal(t, "deploy", stages[1].name)
}

func TestPipelineAnalyzer_PotentialSavingsOnSequentialStages(t *testing.T) {
	// Reuse the 4-stage fixture from DetectsStages: for each sequential
	// transition, the wall-clock upper bound of parallelizing is
	// min(prev stage, this stage) — e.g. the 15s merge after 8m of tests
	// could save at most 15s; the 9m deploy after 4m builds at most 4m.
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	var details []model.RunDetail
	for i := range 10 {
		start := base.Add(time.Duration(i) * time.Hour)
		details = append(details, model.RunDetail{
			Run: model.WorkflowRun{
				ID: int64(7000 + i), WorkflowID: 700,
				Status: "completed", Conclusion: "success",
				CreatedAt: start, StartedAt: start,
				UpdatedAt: start.Add(23 * time.Minute),
			},
			Jobs: []model.Job{
				{Name: "tests", StartedAt: start, CompletedAt: start.Add(8 * time.Minute)},
				{Name: "build", StartedAt: start.Add(9 * time.Minute), CompletedAt: start.Add(13 * time.Minute)},
				{Name: "deploy", StartedAt: start.Add(14 * time.Minute), CompletedAt: start.Add(23 * time.Minute)},
			},
		})
	}

	analyzer := PipelineAnalyzer{}
	findings, err := analyzer.Analyze(context.Background(), &AnalysisContext{
		Details:       details,
		WorkflowNames: map[int64]string{700: "Deploy"},
	})
	require.NoError(t, err)
	require.NotEmpty(t, findings)

	d, ok := findings[0].Detail.(PipelineDetail)
	require.True(t, ok)
	require.Len(t, d.Stages, 3)

	assert.Zero(t, d.Stages[0].PotentialSavings, "the first stage waits for nothing")
	assert.InDelta(t, float64(4*time.Minute), float64(d.Stages[1].PotentialSavings), float64(time.Second),
		"build (4m) after tests (8m): parallelizing saves at most min(8m, 4m)")
	assert.InDelta(t, float64(4*time.Minute), float64(d.Stages[2].PotentialSavings), float64(time.Second),
		"deploy (9m) after build (4m): at most min(4m, 9m)")
}

func TestDetectStages_StaggeredFanOutIsOneStage(t *testing.T) {
	// A matrix fan-out on a constrained runner pool starts jobs more than
	// 30s apart, but they all RUN concurrently — grouping by start-time
	// proximity split them into fake "sequential" stages, corrupting the
	// stage count, critical path, and parallelism numbers.
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	var jobs []model.Job
	for i := range 4 {
		jobs = append(jobs, model.Job{
			Name:        "build",
			StartedAt:   base.Add(time.Duration(i) * 40 * time.Second), // 40s stagger
			CompletedAt: base.Add(time.Duration(i)*40*time.Second + 10*time.Minute),
		})
	}

	stages := detectStages(jobs)
	require.Len(t, stages, 1, "concurrently running jobs are one stage regardless of start stagger")
	assert.Len(t, stages[0].jobs, 4)
}

func TestDetectStages_ShortJobThenLaterJobSplits(t *testing.T) {
	// A job that starts after the previous work has ENDED waited for it —
	// even if the gap is under 30 seconds.
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	jobs := []model.Job{
		{Name: "setup", StartedAt: base, CompletedAt: base.Add(5 * time.Second)},
		{Name: "build", StartedAt: base.Add(15 * time.Second), CompletedAt: base.Add(5 * time.Minute)},
	}

	stages := detectStages(jobs)
	require.Len(t, stages, 2, "a job starting after the previous ended is a new (sequential) stage")
}

func TestPipelineDetail_Type(t *testing.T) {
	d := PipelineDetail{}
	assert.Equal(t, "pipeline", d.DetailType())
}

func TestPipelineAnalyzer_StagesFollowTheNewestRunWhateverTheInputOrder(t *testing.T) {
	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	var runs []model.RunDetail
	for i := range 20 {
		start := base.Add(time.Duration(i) * time.Hour)
		buildStart, testStart := start, start.Add(time.Minute)
		if i >= 10 {
			testStart, buildStart = start, start.Add(2*time.Minute)
		}
		runs = append(runs, model.RunDetail{
			Run: model.WorkflowRun{ID: int64(i + 1), WorkflowID: 1, Status: "completed", Conclusion: "success", CreatedAt: start, StartedAt: start, UpdatedAt: start.Add(3 * time.Minute)},
			Jobs: []model.Job{
				{Name: "build", StartedAt: buildStart, CompletedAt: buildStart.Add(time.Minute)},
				{Name: "test", StartedAt: testStart, CompletedAt: testStart.Add(2 * time.Minute)},
			},
		})
	}
	firstStage := func(details []model.RunDetail) string {
		findings, err := PipelineAnalyzer{}.Analyze(context.Background(), &AnalysisContext{Details: details, WorkflowNames: map[int64]string{1: "CI"}})
		require.NoError(t, err)
		require.Len(t, findings, 1)
		d, ok := findings[0].Detail.(PipelineDetail)
		require.True(t, ok)
		return d.Stages[0].Name
	}

	assert.Equal(t, "test", firstStage(runs))
	slices.Reverse(runs)
	assert.Equal(t, "test", firstStage(runs))
}
