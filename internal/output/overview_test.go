package output

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/analyze"
)

// overviewResult has twelve overview rows, the largest split by job group,
// and one workflow with a queue worth a mention.
func overviewResult() *analyze.AnalysisResult {
	o := &analyze.Overview{
		Weeks: 4, RunnerHoursPerWeek: 200,
		Rows: []analyze.OverviewRow{
			{Workflow: "CI", JobGroup: "build", RunsPerWeek: 210.5, Typical: dur(5 * time.Minute), Slow: dur(9 * time.Minute), RunnerHoursPerWeek: 80, PctOfJobTime: 40},
			{Workflow: "Deploy", RunsPerWeek: 12, Typical: dur(31 * time.Minute), Slow: dur(57 * time.Minute), RunnerHoursPerWeek: 50, PctOfJobTime: 25},
		},
		Other:     &analyze.OverviewShare{Rows: 3, RunnerHoursPerWeek: 2, PctOfJobTime: 1},
		Cancelled: analyze.OverviewShare{RunnerHoursPerWeek: 14, PctOfJobTime: 7},
		Failed:    analyze.OverviewShare{RunnerHoursPerWeek: 10, PctOfJobTime: 5},
	}
	for i := range 10 {
		o.Rows = append(o.Rows, analyze.OverviewRow{
			Workflow: fmt.Sprintf("small-%02d", i), RunsPerWeek: 3, Typical: dur(time.Minute), Slow: dur(2 * time.Minute),
			RunnerHoursPerWeek: 6.8, PctOfJobTime: 3.4,
		})
	}
	return &analyze.AnalysisResult{
		Overview: o,
		Findings: []analyze.Finding{{
			Type: analyze.TypeSummary,
			Detail: analyze.SummaryDetail{
				Workflow: "Deploy",
				Stats:    analyze.SummaryStats{TotalRuns: 48, Median: dur(31 * time.Minute), P95: dur(57 * time.Minute)},
				Queue:    analyze.QueueStats{Median: dur(2 * time.Minute), P95: dur(6 * time.Minute)},
				Jobs: []analyze.JobSummary{
					{Name: "plan", Stats: analyze.SummaryStats{TotalRuns: 48, Median: dur(10 * time.Minute), P95: dur(12 * time.Minute)}},
					{Name: "apply", Stats: analyze.SummaryStats{TotalRuns: 48, Median: dur(20 * time.Minute), P95: dur(40 * time.Minute)}},
				},
			},
		}},
		Meta: analyze.ResultMeta{TotalRuns: 900},
	}
}

func renderOverview(t *testing.T) map[string]string {
	t.Helper()
	pal := plainPalette()
	out := make(map[string]string)
	for name, formatter := range map[string]Formatter{
		"table": TableFormatter{pal: &pal}, "markdown": MarkdownFormatter{}, "llm": LLMFormatter{RawOutputPath: filepath.Join(t.TempDir(), "raw.json")},
	} {
		var buf bytes.Buffer
		require.NoError(t, formatter.Format(&buf, overviewResult()), name)
		out[name] = buf.String()
	}
	return out
}

func TestOverview_EveryFormatPrintsTheTenLargestRowsAndFoldsTheRest(t *testing.T) {
	for name, out := range renderOverview(t) {
		assert.Contains(t, out, "Where the time goes", name)
		assert.Contains(t, out, "200 runner hours per week", name)
		assert.Contains(t, out, "CI / build", name)
		assert.Contains(t, out, "210.5", name)
		assert.Contains(t, out, "40%", name)
		assert.Contains(t, out, "small-07", name)
		assert.NotContains(t, out, "small-08", name, "the eleventh row is folded")
		assert.Contains(t, out, "5 more", name, "two rows past the tenth and three the analyzer folded")
		assert.Contains(t, out, "15.6", name, "their runner hours per week: 6.8 + 6.8 + 2")
		assert.Contains(t, out, "14 runner hours per week (7%) ran in cancelled runs, 10 (5%) in failed runs", name)
		_, section, found := strings.Cut(out, "Where the time goes")
		require.True(t, found, name)
		assert.Less(t, strings.Index(section, "CI / build"), strings.Index(section, "Deploy"), name)
	}
}

func TestOverview_ReplacesTheWorkflowLineAndKeepsTheJobRows(t *testing.T) {
	out := renderOverview(t)

	for _, name := range []string{"table", "markdown"} {
		assert.NotContains(t, out[name], "48 runs, median", name)
		assert.Contains(t, out[name], "plan", name)
		assert.Contains(t, out[name], "apply", name)
	}
	assert.NotContains(t, out["llm"], "Workflow Summaries")
}

func TestOverview_QueueStaysWhereItWasShown(t *testing.T) {
	out := renderOverview(t)

	assert.Contains(t, out["table"], "[queue 2m, p95 6m]")
	assert.Contains(t, out["llm"], "| 2m (p95 6m) |")
}

func TestOverview_NothingPrintedWithoutOne(t *testing.T) {
	result := overviewResult()
	result.Overview = nil
	pal := plainPalette()
	for name, formatter := range map[string]Formatter{"table": TableFormatter{pal: &pal}, "markdown": MarkdownFormatter{}, "llm": LLMFormatter{}} {
		var buf bytes.Buffer
		require.NoError(t, formatter.Format(&buf, result), name)
		assert.NotContains(t, buf.String(), "Where the time goes", name)
	}
}

func TestOverviewLost_NamesOnlyTheRunsThatHoldJobTime(t *testing.T) {
	share := func(hours, pct float64) analyze.OverviewShare {
		return analyze.OverviewShare{RunnerHoursPerWeek: hours, PctOfJobTime: pct}
	}

	assert.Empty(t, overviewLost(&analyze.Overview{}))
	assert.Equal(t, "0.1 runner hours per week (9%) ran in failed runs", overviewLost(&analyze.Overview{Failed: share(0.1, 9)}))
	assert.Equal(t, "3 runner hours per week (2%) ran in cancelled runs", overviewLost(&analyze.Overview{Cancelled: share(3, 2)}))
	assert.Equal(t, "14 runner hours per week (7%) ran in cancelled runs, 10 (5%) in failed runs",
		overviewLost(&analyze.Overview{Cancelled: share(14, 7), Failed: share(10, 5)}))
}

func TestOverview_TablePrintsItWhenNoRunSucceeded(t *testing.T) {
	result := &analyze.AnalysisResult{
		Overview: &analyze.Overview{
			Weeks: 1, RunnerHoursPerWeek: 1,
			Rows:   []analyze.OverviewRow{{Workflow: "CI", JobGroup: "build", RunsPerWeek: 3, RunnerHoursPerWeek: 1, PctOfJobTime: 100}},
			Failed: analyze.OverviewShare{RunnerHoursPerWeek: 1, PctOfJobTime: 100},
		},
		Meta: analyze.ResultMeta{TotalRuns: 3},
	}
	pal := plainPalette()
	var buf bytes.Buffer
	require.NoError(t, TableFormatter{pal: &pal}.Format(&buf, result))

	assert.Contains(t, buf.String(), "Where the time goes")
	assert.Contains(t, buf.String(), "CI / build")
	assert.Contains(t, buf.String(), "1 runner hours per week (100%) ran in failed runs")
	assert.NotContains(t, buf.String(), "No findings")
}

func TestOverview_NoQueueOnWorkflowsThatShareAName(t *testing.T) {
	summary := func(runs int, queue time.Duration) analyze.Finding {
		return analyze.Finding{Type: analyze.TypeSummary, Detail: analyze.SummaryDetail{
			Workflow: "CI", Stats: analyze.SummaryStats{TotalRuns: runs},
			Queue: analyze.QueueStats{Median: dur(queue), P95: dur(queue)},
		}}
	}
	result := &analyze.AnalysisResult{
		Findings: []analyze.Finding{summary(6, 5*time.Minute), summary(3, 2*time.Minute)},
		Overview: &analyze.Overview{
			Weeks: 1, RunnerHoursPerWeek: 1,
			Rows: []analyze.OverviewRow{
				{Workflow: "CI", RunsPerWeek: 3, RunnerHoursPerWeek: 0.5, PctOfJobTime: 50},
				{Workflow: "CI", RunsPerWeek: 6, RunnerHoursPerWeek: 0.5, PctOfJobTime: 50},
			},
		},
	}
	pal := plainPalette()
	for name, formatter := range map[string]Formatter{"table": TableFormatter{pal: &pal}, "llm": LLMFormatter{RawOutputPath: filepath.Join(t.TempDir(), "raw.json")}} {
		var buf bytes.Buffer
		require.NoError(t, formatter.Format(&buf, result), name)
		_, section, _ := strings.Cut(buf.String(), "Where the time goes")
		assert.NotContains(t, section, "2m", name)
		assert.NotContains(t, section, "5m", name)
	}
}

func TestOverview_NoQueueWhenTwoRowsShareANameAndOnlyOneWorkflowHasASummary(t *testing.T) {
	result := &analyze.AnalysisResult{
		Findings: []analyze.Finding{{Type: analyze.TypeSummary, Detail: analyze.SummaryDetail{
			Workflow: "CI", Stats: analyze.SummaryStats{TotalRuns: 3},
			Queue: analyze.QueueStats{Median: dur(2 * time.Minute), P95: dur(2 * time.Minute)},
		}}},
		Overview: &analyze.Overview{
			Weeks: 1, RunnerHoursPerWeek: 1,
			Rows: []analyze.OverviewRow{
				{Workflow: "CI", RunsPerWeek: 3, RunnerHoursPerWeek: 0.5, PctOfJobTime: 50},
				{Workflow: "CI", RunsPerWeek: 6, RunnerHoursPerWeek: 0.5, PctOfJobTime: 50},
			},
		},
	}
	pal := plainPalette()
	for name, formatter := range map[string]Formatter{"table": TableFormatter{pal: &pal}, "llm": LLMFormatter{RawOutputPath: filepath.Join(t.TempDir(), "raw.json")}} {
		var buf bytes.Buffer
		require.NoError(t, formatter.Format(&buf, result), name)
		_, section, _ := strings.Cut(buf.String(), "Where the time goes")
		assert.NotContains(t, section, "2m", name)
	}
}
