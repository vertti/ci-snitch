package output

import (
	"bytes"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/analyze"
)

// sixtyPercentFailure builds a failure where the top step accounts for
// exactly 60% of failures (3 of 5) — the documented dominance boundary.
func sixtyPercentFailure() analyze.FailureDetail {
	return analyze.FailureDetail{
		Workflow:     "CI",
		TotalRuns:    20,
		FailureCount: 5,
		FailureRate:  0.25,
		FailingSteps: []analyze.FailingStep{
			{StepName: "integration tests", JobName: "test", Count: 3},
			{StepName: "lint", JobName: "lint", Count: 2},
		},
	}
}

func TestFailingStepHeadline_SixtyPercentIsDominant(t *testing.T) {
	d := sixtyPercentFailure()
	got := failingStepHeadline(&d)
	assert.Contains(t, got, "fails at step",
		"a step causing exactly 60%% of failures is dominant — the table formatter already treats it as such")
}

func TestDominantStepThresholdConsistentAcrossFormatters(t *testing.T) {
	// The dominance rule must be one shared decision, not a per-formatter
	// copy: llm used > 0.6 while table used >= 0.6, so a 3-of-5 failure
	// pattern read as "dominant step" in one format and "spread across
	// steps" in the other.
	d := sixtyPercentFailure()
	result := &analyze.AnalysisResult{
		Findings: []analyze.Finding{{
			Type:     analyze.TypeFailure,
			Severity: analyze.SeverityWarning,
			Detail:   d,
		}},
	}

	var llmBuf bytes.Buffer
	require.NoError(t, LLMFormatter{}.Format(&llmBuf, result))
	assert.Contains(t, llmBuf.String(), "fails at step", "llm formatter")

	var tableBuf bytes.Buffer
	require.NoError(t, TableFormatter{}.Format(&tableBuf, result))
	assert.Contains(t, tableBuf.String(), "fails at:", "table formatter")
}

func TestGroupByType_BucketsEveryTypeAFormatPrints(t *testing.T) {
	// groupByType has no default case: an unbucketed type silently
	// disappears from table/markdown/llm output. AllTypes is the registry
	// this test enforces — a new finding type is either bucketed or listed
	// here as JSON only.
	jsonOnly := []string{analyze.TypeRunner, analyze.TypeOutlier, analyze.TypeCost}

	bucketed := 0
	for _, typ := range analyze.AllTypes {
		g := groupByType([]analyze.Finding{{Type: typ}}, time.Time{})
		n := len(g.Summaries) + len(g.Steps) + len(g.Pipelines) + len(g.Changepoints) + len(g.StepRegressions) + len(g.Failures)
		if slices.Contains(jsonOnly, typ) {
			assert.Zero(t, n, "%s is JSON only", typ)
			continue
		}
		assert.Equal(t, 1, n, "%s must land in a groupedFindings bucket", typ)
		bucketed++
	}
	assert.Equal(t, len(analyze.AllTypes)-len(jsonOnly), bucketed)
	assert.GreaterOrEqual(t, len(analyze.AllTypes), 9, "AllTypes must cover the existing types")
}

func TestIsRegressionSlowdown(t *testing.T) {
	tests := []struct {
		name      string
		category  string
		direction string
		want      bool
	}{
		{"regression slowdown", analyze.CategoryRegression, analyze.DirectionSlowdown, true},
		{"regression speedup", analyze.CategoryRegression, analyze.DirectionSpeedup, false},
		{"non-regression slowdown", analyze.CategoryMinor, analyze.DirectionSlowdown, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := analyze.ChangePointDetail{Category: tt.category, Direction: tt.direction}
			assert.Equal(t, tt.want, isRegressionSlowdown(&d))
		})
	}
}

func TestDominantFailingStep_NoSteps(t *testing.T) {
	d := analyze.FailureDetail{FailureCount: 3}
	_, dominant := dominantFailingStep(&d)
	assert.False(t, dominant)
}

func TestDominantFailingStep_SingleStepAlwaysDominant(t *testing.T) {
	d := analyze.FailureDetail{
		FailureCount: 4,
		FailingSteps: []analyze.FailingStep{{StepName: "build", Count: 1}},
	}
	top, dominant := dominantFailingStep(&d)
	assert.True(t, dominant)
	assert.Equal(t, "build", top.StepName)
}

func TestDominantFailingStep_BelowThresholdIsDistributed(t *testing.T) {
	d := analyze.FailureDetail{
		FailureCount: 10,
		FailingSteps: []analyze.FailingStep{
			{StepName: "a", Count: 5},
			{StepName: "b", Count: 5},
		},
	}
	_, dominant := dominantFailingStep(&d)
	assert.False(t, dominant, "50%% is below the 60%% dominance share")
}

func TestGroupByType_HidesSeriesWithTooFewRuns(t *testing.T) {
	g := groupByType([]analyze.Finding{
		{Type: analyze.TypeSteps, Title: "steps, 19 runs", Detail: analyze.StepTimingDetail{TotalRuns: 19}},
		{Type: analyze.TypeSteps, Title: "steps, 20 runs", Detail: analyze.StepTimingDetail{TotalRuns: 20}},
		{Type: analyze.TypePipeline, Title: "pipeline, 19 runs", Detail: analyze.PipelineDetail{TotalRuns: 19}},
		{Type: analyze.TypePipeline, Title: "pipeline, 20 runs", Detail: analyze.PipelineDetail{TotalRuns: 20}},
		{Type: analyze.TypeFailure, Title: "1 of 5 failed", Detail: analyze.FailureDetail{TotalRuns: 5, FailureCount: 1}},
		{Type: analyze.TypeFailure, Title: "2 of 19 failed", Detail: analyze.FailureDetail{TotalRuns: 19, FailureCount: 2}},
		{Type: analyze.TypeFailure, Title: "3 of 5 failed", Detail: analyze.FailureDetail{TotalRuns: 5, FailureCount: 3}},
		{Type: analyze.TypeFailure, Title: "1 of 20 failed", Detail: analyze.FailureDetail{TotalRuns: 20, FailureCount: 1}},
	}, time.Time{})

	var shown []string
	for _, f := range slices.Concat(g.Steps, g.Pipelines, g.Failures) {
		shown = append(shown, f.Title)
	}
	assert.Equal(t, []string{"steps, 20 runs", "pipeline, 20 runs", "3 of 5 failed", "1 of 20 failed"}, shown)
}
