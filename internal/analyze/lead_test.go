package analyze

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/model"
)

// withLead runs change-point detection over a window that starts after the
// first leadRuns of the series, which are handed over as the lead.
func withLead(t *testing.T, durations []time.Duration, leadRuns int, analyzers ...Analyzer) AnalysisResult {
	t.Helper()
	details := makeTimedDetails(durations)
	lead, window := details[:leadRuns], details[leadRuns:]
	result := NewEngine(analyzers...).RunWithLead(t.Context(),
		Lead{Details: lead, AllDetails: lead, Since: window[0].Run.CreatedAt},
		window, window, nil, map[int64]string{100: "CI"})
	require.Empty(t, result.Diagnostics)
	return result
}

func changePoints(result *AnalysisResult) []ChangePointDetail {
	var points []ChangePointDetail
	for _, f := range result.Findings {
		if d, ok := f.Detail.(ChangePointDetail); ok {
			points = append(points, d)
		}
	}
	return points
}

func TestLead_ShiftAtTheStartOfTheWindowIsFoundAndDatedThere(t *testing.T) {
	durations := plateaus(30, time.Minute, 90*time.Second)

	alone := NewEngine(ChangePointAnalyzer{}).Run(t.Context(), makeTimedDetails(durations)[30:], makeTimedDetails(durations)[30:], nil, nil)
	assert.Empty(t, changePoints(&alone), "the window alone is thirty runs at one level")

	found := withLead(t, durations, 30, ChangePointAnalyzer{})
	points := changePoints(&found)
	require.Len(t, points, 1)
	assert.Equal(t, CategoryRegression, points[0].Category)
	assert.Equal(t, makeTimedDetails(durations)[30].Run.CreatedAt, points[0].Date, "the first run of the window")
	assert.Equal(t, Duration(time.Minute+time.Second), points[0].BeforeMean, "the level before comes from the lead")
}

func TestLead_ShiftBeforeTheWindowIsNotReported(t *testing.T) {
	durations := plateaus(30, time.Minute, 90*time.Second, 90*time.Second)

	found := withLead(t, durations, 60, ChangePointAnalyzer{})
	assert.Empty(t, changePoints(&found), "the job slowed down thirty runs before the window and has not moved since")
}

func TestLead_StepRegressionAtTheStartOfTheWindowIsFound(t *testing.T) {
	details := makeTimedDetails(plateaus(30, time.Minute, 90*time.Second))
	for i := range details {
		job := &details[i].Jobs[0]
		job.Conclusion = "success"
		job.Steps = []model.Step{{Name: "compile", Number: 1, Conclusion: "success", StartedAt: job.StartedAt, CompletedAt: job.CompletedAt}}
	}
	lead, window := details[:30], details[30:]

	result := NewEngine(StepChangePointAnalyzer{}).RunWithLead(t.Context(),
		Lead{Details: lead, AllDetails: lead, Since: window[0].Run.CreatedAt}, window, window, nil, map[int64]string{100: "CI"})

	points := changePoints(&result)
	require.Len(t, points, 1)
	assert.Equal(t, "compile", points[0].StepName)
	assert.Equal(t, window[0].Run.CreatedAt, points[0].Date)
}

func TestLead_OnlyChangePointDetectionReadsIt(t *testing.T) {
	result := withLead(t, plateaus(30, time.Minute, 90*time.Second), 30, SummaryAnalyzer{}, ChangePointAnalyzer{})

	assert.Equal(t, 30, result.Meta.TotalRuns)
	for _, f := range result.Findings {
		if d, ok := f.Detail.(SummaryDetail); ok {
			assert.Equal(t, 30, d.Stats.TotalRuns)
			assert.Equal(t, Duration(91*time.Second), d.Stats.Median, "the window's level, not the lead's")
		}
	}
}
