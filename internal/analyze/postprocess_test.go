package analyze

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/model"
)

func TestPostProcess_CategorizeOscillating(t *testing.T) {
	findings := []Finding{
		{Type: TypeChangepoint, Severity: SeverityWarning, Detail: ChangePointDetail{JobName: "test", Direction: DirectionSlowdown, Date: time.Now().Add(-3 * time.Hour)}},
		{Type: TypeChangepoint, Severity: SeverityWarning, Detail: ChangePointDetail{JobName: "test", Direction: DirectionSpeedup, Date: time.Now().Add(-2 * time.Hour)}},
		{Type: TypeChangepoint, Severity: SeverityWarning, Detail: ChangePointDetail{JobName: "test", Direction: DirectionSlowdown, Date: time.Now().Add(-1 * time.Hour)}},
	}

	result := postProcess(findings)
	for _, f := range result {
		d, ok := f.Detail.(ChangePointDetail)
		if !ok {
			continue
		}
		assert.Equal(t, CategoryOscillating, d.Category, "3+ shifts should be oscillating")
	}
}

func TestPostProcess_OscillationNotMixedAcrossWorkflows(t *testing.T) {
	// Jobs routinely share names ("build", "test") across workflows. Two
	// notable shifts in each of two workflows must not sum to 4 and trip the
	// >=3 oscillating threshold for both.
	findings := []Finding{
		{Type: TypeChangepoint, Severity: SeverityWarning, Detail: ChangePointDetail{
			WorkflowName: "CI", JobName: "build", Direction: DirectionSlowdown,
			Persistence: PersistencePersistent, PctChange: 15, Date: time.Now().Add(-4 * time.Hour),
		}},
		{Type: TypeChangepoint, Severity: SeverityWarning, Detail: ChangePointDetail{
			WorkflowName: "CI", JobName: "build", Direction: DirectionSpeedup,
			PctChange: -20, Date: time.Now().Add(-3 * time.Hour),
		}},
		{Type: TypeChangepoint, Severity: SeverityWarning, Detail: ChangePointDetail{
			WorkflowName: "Deploy", JobName: "build", Direction: DirectionSlowdown,
			Persistence: PersistencePersistent, PctChange: 25, Date: time.Now().Add(-2 * time.Hour),
		}},
		{Type: TypeChangepoint, Severity: SeverityWarning, Detail: ChangePointDetail{
			WorkflowName: "Deploy", JobName: "build", Direction: DirectionSpeedup,
			PctChange: -15, Date: time.Now().Add(-1 * time.Hour),
		}},
	}

	result := postProcess(findings)
	for _, f := range result {
		d, ok := f.Detail.(ChangePointDetail)
		if !ok {
			continue
		}
		assert.NotEqual(t, CategoryOscillating, d.Category,
			"%s/%s: 2 shifts per workflow must not be flagged oscillating just because another workflow has a same-named job", d.WorkflowName, d.JobName)
	}
}

func TestPostProcess_RegressionDedupScopedToWorkflow(t *testing.T) {
	// One persistent regression in each of two workflows, same job name.
	// Neither may demote the other: they are different jobs.
	findings := []Finding{
		{Type: TypeChangepoint, Severity: SeverityWarning, Detail: ChangePointDetail{
			WorkflowName: "CI", JobName: "test", Direction: DirectionSlowdown, PriorLevel: Duration(5 * time.Minute), CurrentLevel: Duration(8 * time.Minute),
			Persistence: PersistencePersistent, PctChange: 15, Date: time.Now().Add(-2 * time.Hour),
		}},
		{Type: TypeChangepoint, Severity: SeverityWarning, Detail: ChangePointDetail{
			WorkflowName: "Deploy", JobName: "test", Direction: DirectionSlowdown, PriorLevel: Duration(5 * time.Minute), CurrentLevel: Duration(8 * time.Minute),
			Persistence: PersistencePersistent, PctChange: 20, Date: time.Now().Add(-1 * time.Hour),
		}},
	}

	result := postProcess(findings)
	regressionsByWf := make(map[string]int)
	for _, f := range result {
		d, ok := f.Detail.(ChangePointDetail)
		if ok && d.Category == CategoryRegression {
			regressionsByWf[d.WorkflowName]++
		}
	}
	assert.Equal(t, map[string]int{"CI": 1, "Deploy": 1}, regressionsByWf,
		"each workflow must keep its own regression; cross-workflow dedup by job name loses real regressions")
}

func TestPostProcess_MultipleComparisonsDemoteBorderlineChangePoints(t *testing.T) {
	// One Mann-Whitney test per change point across dozens of jobs at
	// alpha=0.05 guarantees ~1 false "significant regression" per 20 stable
	// jobs. Borderline raw p-values must not survive BH correction over the
	// whole batch; strong signals must.
	mk := func(job string, p float64, sev string) Finding {
		return Finding{Type: TypeChangepoint, Severity: sev, Detail: ChangePointDetail{
			WorkflowName: "CI", JobName: job, Direction: DirectionSlowdown, PriorLevel: Duration(5 * time.Minute), CurrentLevel: Duration(8 * time.Minute),
			Persistence: PersistencePersistent, PctChange: 40, PValue: p,
			Date: time.Now(),
		}}
	}
	findings := []Finding{
		mk("real", 0.0001, SeverityWarning),
		mk("borderline", 0.045, SeverityWarning),
	}
	for i := range 18 {
		findings = append(findings, mk(fmt.Sprintf("noise-%d", i), 0.5, SeverityInfo))
	}

	result := postProcess(findings)
	byJob := map[string]ChangePointDetail{}
	for _, f := range result {
		if d, ok := f.Detail.(ChangePointDetail); ok {
			byJob[d.JobName] = d
		}
	}

	require.Contains(t, byJob, "real")
	require.Contains(t, byJob, "borderline")
	assert.Equal(t, CategoryRegression, byJob["real"].Category)
	assert.Less(t, byJob["real"].QValue, 0.05)
	assert.Equal(t, CategoryMinor, byJob["borderline"].Category,
		"raw p=0.045 among 20 tests must not survive multiple-comparison correction")
	assert.Greater(t, byJob["borderline"].QValue, 0.05)
}

func TestPostProcess_GroupOutliers(t *testing.T) {
	findings := []Finding{
		{Type: TypeOutlier, Severity: SeverityWarning, Detail: OutlierDetail{WorkflowName: "CI", JobName: "test", Duration: Duration(5 * time.Minute), Percentile: 96, CommitSHA: "aaa"}},
		{Type: TypeOutlier, Severity: SeverityCritical, Detail: OutlierDetail{WorkflowName: "CI", JobName: "test", Duration: Duration(10 * time.Minute), Percentile: 99, CommitSHA: "bbb"}},
		{Type: TypeOutlier, Severity: SeverityWarning, Detail: OutlierDetail{WorkflowName: "CI", JobName: "test", Duration: Duration(6 * time.Minute), Percentile: 97, CommitSHA: "ccc"}},
	}

	result := postProcess(findings)
	var groups []OutlierGroupDetail
	for _, f := range result {
		if d, ok := f.Detail.(OutlierGroupDetail); ok {
			groups = append(groups, d)
		}
	}
	require.Len(t, groups, 1, "3 outliers for same job should become 1 group")
	assert.Equal(t, 3, groups[0].Count)
	assert.Equal(t, Duration(10*time.Minute), groups[0].WorstDuration)
	assert.Equal(t, SeverityCritical, groups[0].MaxSeverity)
}

func TestPostProcess_HighOverlapDowngradedToMinor(t *testing.T) {
	// A changepoint where >50% of after-points are within the before IQR
	// should be downgraded to minor (likely outlier-driven, not a real shift)
	findings := []Finding{
		{Type: TypeChangepoint, Severity: SeverityWarning, Detail: ChangePointDetail{
			JobName: "deploy", Direction: DirectionSlowdown,
			Persistence: PersistencePersistent, PctChange: 30,
			OverlapRatio: 0.7, // 70% overlap — not a real shift
		}},
	}

	result := postProcess(findings)
	var cps []ChangePointDetail
	for _, f := range result {
		if d, ok := f.Detail.(ChangePointDetail); ok {
			cps = append(cps, d)
		}
	}
	require.Len(t, cps, 1)
	assert.Equal(t, CategoryMinor, cps[0].Category, "high overlap should be downgraded to minor")
}

func TestPostProcess_LowOverlapKeepsRegression(t *testing.T) {
	findings := []Finding{
		{Type: TypeChangepoint, Severity: SeverityWarning, Detail: ChangePointDetail{
			JobName: "build", Direction: DirectionSlowdown, PriorLevel: Duration(5 * time.Minute), CurrentLevel: Duration(8 * time.Minute),
			Persistence: PersistencePersistent, PctChange: 25,
			OverlapRatio: 0.1, // 10% overlap — genuine shift
		}},
	}

	result := postProcess(findings)
	var cps []ChangePointDetail
	for _, f := range result {
		if d, ok := f.Detail.(ChangePointDetail); ok {
			cps = append(cps, d)
		}
	}
	require.Len(t, cps, 1)
	assert.Equal(t, CategoryRegression, cps[0].Category, "low overlap should remain regression")
}

func TestPostProcess_FilterLowFailureRate(t *testing.T) {
	findings := []Finding{
		{Type: TypeFailure, Severity: SeverityInfo, Detail: FailureDetail{Workflow: "cleanup", FailureRate: 0.01}},
		{Type: TypeFailure, Severity: SeverityWarning, Detail: FailureDetail{Workflow: "tests", FailureRate: 0.10}},
	}

	result := postProcess(findings)
	var failures []FailureDetail
	for _, f := range result {
		if d, ok := f.Detail.(FailureDetail); ok {
			failures = append(failures, d)
		}
	}
	require.Len(t, failures, 1, "sub-5% failure rate should be filtered")
	assert.Equal(t, "tests", failures[0].Workflow)
}

func changePointCategories(findings []Finding) []string {
	var categories []string
	for _, f := range findings {
		if d, ok := f.Detail.(ChangePointDetail); ok {
			categories = append(categories, d.Category)
		}
	}
	return categories
}

// plateaus builds a job's durations as consecutive plateaus of runsEach runs.
func plateaus(runsEach int, levels ...time.Duration) []time.Duration {
	var durations []time.Duration
	for _, level := range levels {
		for i := range runsEach {
			durations = append(durations, level+time.Duration(i%3)*time.Second)
		}
	}
	return durations
}

func analyzeChangePoints(t *testing.T, durations []time.Duration) []Finding {
	t.Helper()
	details := makeTimedDetails(durations)
	result := NewEngine(ChangePointAnalyzer{}).Run(t.Context(), details, details, nil, map[int64]string{100: "CI"})
	require.Empty(t, result.Diagnostics)
	return result.Findings
}

func TestPostProcess_RepeatedSlowdownsAreARegressionNotOscillation(t *testing.T) {
	slowdown := func(pct float64) Finding {
		return Finding{Type: TypeChangepoint, Severity: SeverityWarning, Detail: ChangePointDetail{
			WorkflowName: "CI", JobName: "build", Direction: DirectionSlowdown, PriorLevel: Duration(5 * time.Minute), CurrentLevel: Duration(8 * time.Minute),
			Persistence: PersistencePersistent, PctChange: pct,
		}}
	}

	result := postProcess([]Finding{slowdown(60), slowdown(38), slowdown(27)})
	assert.Equal(t, []string{CategoryRegression, CategoryMinor, CategoryMinor}, changePointCategories(result),
		"three slowdowns in a row never reverse direction: together they are one regression")
}

func TestEngine_SteadilySlowingJobReportsARegression(t *testing.T) {
	findings := analyzeChangePoints(t, plateaus(25, 5*time.Minute, 8*time.Minute, 11*time.Minute, 14*time.Minute))

	categories := changePointCategories(findings)
	require.Len(t, categories, 3, "one change point per step")
	assert.Contains(t, categories, CategoryRegression)
	assert.NotContains(t, categories, CategoryOscillating)
}

func TestPostProcess_RevertedSlowdownIsNotAnActiveRegression(t *testing.T) {
	result := postProcess([]Finding{
		{Type: TypeChangepoint, Severity: SeverityCritical, Detail: ChangePointDetail{
			WorkflowName: "CI", JobName: "build", Direction: DirectionSlowdown,
			Persistence: PersistenceTransient, PctChange: 60,
			PriorLevel: Duration(5 * time.Minute), CurrentLevel: Duration(5 * time.Minute),
		}},
		{Type: TypeChangepoint, Severity: SeverityCritical, Detail: ChangePointDetail{
			WorkflowName: "CI", JobName: "build", Direction: DirectionSpeedup,
			Persistence: PersistencePersistent, PctChange: -37,
			PriorLevel: Duration(5 * time.Minute), CurrentLevel: Duration(5 * time.Minute),
		}},
	})
	assert.Equal(t, []string{CategoryReverted, CategoryReverted}, changePointCategories(result))
}

func TestEngine_SlowdownThatWasRevertedLeavesNoRegression(t *testing.T) {
	findings := analyzeChangePoints(t, plateaus(30, 5*time.Minute, 8*time.Minute, 5*time.Minute))

	require.Len(t, findings, 2)
	slowdown, ok := findings[0].Detail.(ChangePointDetail)
	require.True(t, ok)
	assert.Equal(t, PersistenceTransient, slowdown.Persistence)
	assert.Equal(t, []string{CategoryReverted, CategorySpeedup}, changePointCategories(findings))
}

func TestPostProcess_ConsecutiveSlowdownsReadAsOneRegressionFromFirstLevelToLast(t *testing.T) {
	// A job goes 5m20s -> 19m52s at one commit, then 19m52s -> 22m6s at a later
	// one, and stays there.
	onset := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	big := Finding{Type: TypeChangepoint, Severity: SeverityCritical, Detail: ChangePointDetail{
		WorkflowName: "Deploy", JobName: "deploy", Direction: DirectionSlowdown,
		PriorLevel: Duration(320 * time.Second), CurrentLevel: Duration(1326 * time.Second),
		BeforeMean: Duration(320 * time.Second), AfterMean: Duration(1192 * time.Second), PctChange: 272.5,
		CommitSHA: "aaaaaaa1", Date: onset, ChangeIdx: 6,
		Persistence: PersistenceInconclusive, PostChangeRuns: 8,
	}}
	small := Finding{Type: TypeChangepoint, Severity: SeverityWarning, Detail: ChangePointDetail{
		WorkflowName: "Deploy", JobName: "deploy", Direction: DirectionSlowdown,
		PriorLevel: Duration(1192 * time.Second), CurrentLevel: Duration(1326 * time.Second),
		BeforeMean: Duration(1192 * time.Second), AfterMean: Duration(1326 * time.Second), PctChange: 11.2,
		CommitSHA: "bbbbbbb2", Date: onset.Add(24 * time.Hour), ChangeIdx: 14,
		Persistence: PersistencePersistent, PostChangeRuns: 218,
	}}

	result := postProcess([]Finding{big, small})
	require.Equal(t, []string{CategoryRegression, CategoryMinor}, changePointCategories(result))

	d, ok := result[0].Detail.(ChangePointDetail)
	require.True(t, ok)
	assert.Equal(t, "aaaaaaa1", d.CommitSHA, "the commit of the largest slowdown is the one to look at")
	assert.Equal(t, Duration(320*time.Second), d.BeforeMean, "level before the first slowdown")
	assert.Equal(t, Duration(1326*time.Second), d.AfterMean, "level after the last one")
	assert.InDelta(t, 314.4, d.PctChange, 0.1)
	assert.Equal(t, 2, d.Slowdowns)
	assert.Equal(t, PersistencePersistent, d.Persistence, "how the final level has held")
	assert.Equal(t, 218, d.PostChangeRuns)
}

func TestPostProcess_SingleRegressionIsLeftAsItIs(t *testing.T) {
	only := Finding{Type: TypeChangepoint, Severity: SeverityCritical, Detail: ChangePointDetail{
		WorkflowName: "CI", JobName: "build", Direction: DirectionSlowdown, PriorLevel: Duration(5 * time.Minute), CurrentLevel: Duration(8 * time.Minute),
		BeforeMean: Duration(300 * time.Second), AfterMean: Duration(480 * time.Second), PctChange: 60,
		Persistence: PersistencePersistent, PostChangeRuns: 20,
	}}

	result := postProcess([]Finding{only})
	d, ok := result[0].Detail.(ChangePointDetail)
	require.True(t, ok)
	assert.Equal(t, CategoryRegression, d.Category)
	assert.Zero(t, d.Slowdowns)
	assert.InDelta(t, 60.0, d.PctChange, 0.001)
}

func TestEngine_SteadilySlowingJobReportsItsWholeSlowdown(t *testing.T) {
	findings := analyzeChangePoints(t, plateaus(25, 5*time.Minute, 8*time.Minute, 11*time.Minute, 14*time.Minute))

	var regressions []ChangePointDetail
	for _, f := range findings {
		if d, ok := f.Detail.(ChangePointDetail); ok && d.Category == CategoryRegression {
			regressions = append(regressions, d)
		}
	}
	require.Len(t, regressions, 1)
	assert.InDelta(t, (5 * time.Minute).Seconds(), time.Duration(regressions[0].BeforeMean).Seconds(), 2)
	assert.InDelta(t, (14 * time.Minute).Seconds(), time.Duration(regressions[0].AfterMean).Seconds(), 2)
	assert.InDelta(t, 180.0, regressions[0].PctChange, 1.0)
	assert.Equal(t, 3, regressions[0].Slowdowns)
}

func TestPostProcess_OutlierGroupSumsTheTimeOverTheMedian(t *testing.T) {
	findings := []Finding{
		{Type: TypeOutlier, Severity: SeverityWarning, Detail: OutlierDetail{WorkflowName: "CI", JobName: "test", Duration: Duration(5 * time.Minute), Excess: Duration(2 * time.Minute)}},
		{Type: TypeOutlier, Severity: SeverityWarning, Detail: OutlierDetail{WorkflowName: "CI", JobName: "test", Duration: Duration(10 * time.Minute), Excess: Duration(7 * time.Minute)}},
	}

	result := postProcess(findings)

	require.Len(t, result, 1)
	d, ok := result[0].Detail.(OutlierGroupDetail)
	require.True(t, ok)
	assert.Equal(t, Duration(9*time.Minute), d.ExcessTotal)
}

func TestCategorizeChangePoints_WorkflowsWithOneNameAreTwoSeries(t *testing.T) {
	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	var runs []model.RunDetail
	for wf := int64(1); wf <= 2; wf++ {
		for i := range 80 {
			d := time.Duration(wf*wf) * 100 * time.Second
			if i >= 40 {
				d *= 2
			}
			start := base.Add(time.Duration(i) * time.Hour)
			run := model.WorkflowRun{ID: wf*1000 + int64(i), WorkflowID: wf, Status: "completed", Conclusion: "success", Event: "push", HeadBranch: "main", HeadSHA: fmt.Sprintf("wf%d-run%d", wf, i), RunAttempt: 1, CreatedAt: start, StartedAt: start, UpdatedAt: start.Add(d)}
			runs = append(runs, model.RunDetail{Run: run, Jobs: []model.Job{{ID: run.ID, RunID: run.ID, Name: "build", Status: "completed", Conclusion: "success", StartedAt: start, CompletedAt: start.Add(d)}}})
		}
	}

	result := NewEngine(ChangePointAnalyzer{}).Run(context.Background(), runs, runs, nil, map[int64]string{1: "CI", 2: "CI"})

	var pcts []float64
	for _, f := range result.Findings {
		if d, ok := f.Detail.(ChangePointDetail); ok && d.Category == CategoryRegression {
			pcts = append(pcts, d.PctChange)
		}
	}
	assert.Equal(t, []float64{100, 100}, pcts)
}
