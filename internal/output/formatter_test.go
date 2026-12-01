package output

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/analyze"
	"github.com/vertti/ci-snitch/internal/diag"
)

func dur(d time.Duration) analyze.Duration { return analyze.Duration(d) }

func testResult() *analyze.AnalysisResult {
	return &analyze.AnalysisResult{
		Findings: []analyze.Finding{
			{
				Type: "summary", Severity: analyze.SeverityInfo,
				Title: "Workflow \"CI\" summary",
				Detail: analyze.SummaryDetail{
					Workflow: "CI",
					Stats: analyze.SummaryStats{
						TotalRuns: 50, Mean: dur(5 * time.Minute), Median: dur(5 * time.Minute),
						P95: dur(7 * time.Minute), P99: dur(8 * time.Minute),
						Min: dur(3 * time.Minute), Max: dur(10 * time.Minute),
						TotalTime: dur(250 * time.Minute),
					},
					Jobs: []analyze.JobSummary{
						{Name: "build", Stats: analyze.SummaryStats{TotalRuns: 50, Median: dur(3 * time.Minute), P95: dur(4 * time.Minute), Min: dur(2 * time.Minute), Max: dur(6 * time.Minute)}},
						{Name: "test", Stats: analyze.SummaryStats{TotalRuns: 50, Median: dur(2 * time.Minute), P95: dur(3 * time.Minute), Min: dur(1 * time.Minute), Max: dur(4 * time.Minute)}},
					},
				},
			},
			{
				Type: "outlier", Severity: analyze.SeverityWarning,
				Title:       "Slow run in \"CI\"",
				Description: "Run took 10m (p97)",
				Detail: analyze.OutlierDetail{
					RunID: 123, CommitSHA: "aabbccdd11223344",
					Duration: dur(10 * time.Minute), Percentile: 97,
					WorkflowName: "CI",
				},
			},
			{
				Type: "changepoint", Severity: analyze.SeverityWarning,
				Title:       "Performance slowdown in job \"build\"",
				Description: "+25% change at 2026-04-01 (commit aabbccdd), before: 5m, after: 6m15s (p=0.0300)",
				Detail: analyze.ChangePointDetail{
					JobName: "build", ChangeIdx: 20,
					BeforeMean: dur(5 * time.Minute), AfterMean: dur(6*time.Minute + 15*time.Second),
					PctChange: 25, Direction: analyze.DirectionSlowdown,
					PValue: 0.03, CommitSHA: "aabbccdd11223344",
					Date: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
				},
			},
		},
		Overview: &analyze.Overview{
			Weeks: 4.4, RunnerHoursPerWeek: 0.9,
			Rows: []analyze.OverviewRow{
				{Workflow: "CI", JobGroup: "build", RunsPerWeek: 11.3, Typical: dur(3 * time.Minute), Slow: dur(4 * time.Minute), RunnerHoursPerWeek: 0.6, PctOfJobTime: 62},
				{Workflow: "CI", JobGroup: "test", RunsPerWeek: 11.3, Typical: dur(2 * time.Minute), Slow: dur(3 * time.Minute), RunnerHoursPerWeek: 0.3, PctOfJobTime: 38},
			},
			Failed: analyze.OverviewShare{RunnerHoursPerWeek: 0.1, PctOfJobTime: 9},
		},
		Meta: analyze.ResultMeta{
			TotalRuns:   50,
			TimeRange:   [2]time.Time{time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
			WorkflowIDs: []int64{100},
		},
	}
}

func TestGet(t *testing.T) {
	opts := Options{}

	f, ok := Get("json", opts)
	assert.IsType(t, JSONFormatter{}, f)
	assert.True(t, ok)

	f, ok = Get("table", opts)
	assert.IsType(t, TableFormatter{}, f)
	assert.True(t, ok)

	f, ok = Get("markdown", opts)
	assert.IsType(t, MarkdownFormatter{}, f)
	assert.True(t, ok)

	f, ok = Get("md", opts)
	assert.IsType(t, MarkdownFormatter{}, f)
	assert.True(t, ok)

	f, ok = Get("llm", opts)
	assert.IsType(t, LLMFormatter{}, f)
	assert.True(t, ok)

	f, ok = Get("unknown", opts)
	assert.IsType(t, TableFormatter{}, f)
	assert.False(t, ok)
}

func TestLLMFormatter(t *testing.T) {
	var buf bytes.Buffer
	err := LLMFormatter{}.Format(&buf, testResult())
	require.NoError(t, err)

	out := buf.String()
	assert.Contains(t, out, "# CI Performance Report")
	assert.Contains(t, out, "## Priority Findings")
	assert.Contains(t, out, "## Where the time goes")
	assert.Contains(t, out, "## Raw Data")
	assert.Contains(t, out, "```json")
}

func TestJSONFormatter(t *testing.T) {
	var buf bytes.Buffer
	err := JSONFormatter{}.Format(&buf, testResult())
	require.NoError(t, err)

	var parsed map[string]any
	err = json.Unmarshal(buf.Bytes(), &parsed)
	require.NoError(t, err, "output should be valid JSON")

	findings, ok := parsed["findings"].([]any)
	require.True(t, ok)
	assert.Len(t, findings, 3)
}

func TestTableFormatter(t *testing.T) {
	var buf bytes.Buffer
	err := TableFormatter{}.Format(&buf, testResult())
	require.NoError(t, err)

	out := buf.String()
	assert.Contains(t, out, "CI")
	assert.Contains(t, out, "50 runs")
	assert.Contains(t, out, "build")
	assert.Contains(t, out, "test")
	assert.NotContains(t, out, "Outliers")
	assert.Contains(t, out, "Change Points")
	assert.Contains(t, out, "50 runs analyzed")
}

func TestTableFormatter_Empty(t *testing.T) {
	var buf bytes.Buffer
	err := TableFormatter{}.Format(&buf, &analyze.AnalysisResult{})
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "No findings")
}

func TestMarkdown_VerboseShowsMinorChangepoints(t *testing.T) {
	// MarkdownFormatter.Verbose was set by Get() but never read — markdown
	// silently ignored -v while the table formatter used it to reveal minor
	// change points.
	minorCP := analyze.Finding{
		Type:     analyze.TypeChangepoint,
		Severity: analyze.SeverityInfo,
		Detail: analyze.ChangePointDetail{
			WorkflowName: "CI", JobName: "tiny-job",
			PctChange: 15, Direction: analyze.DirectionSlowdown,
			Category:  analyze.CategoryMinor,
			CommitSHA: "abcd1234efgh",
		},
	}
	result := &analyze.AnalysisResult{Findings: []analyze.Finding{minorCP}}

	var verbose bytes.Buffer
	require.NoError(t, MarkdownFormatter{Verbose: true}.Format(&verbose, result))
	assert.Contains(t, verbose.String(), "tiny-job", "-v must reveal minor change points, as in the table format")

	var quiet bytes.Buffer
	require.NoError(t, MarkdownFormatter{}.Format(&quiet, result))
	assert.NotContains(t, quiet.String(), "tiny-job")
	assert.Contains(t, quiet.String(), "1 minor or reverted change point", "hidden findings should be counted, not invisible")
}

func TestMarkdownFormatter(t *testing.T) {
	var buf bytes.Buffer
	err := MarkdownFormatter{}.Format(&buf, richTestResult())
	require.NoError(t, err)

	out := buf.String()

	// Summary section
	assert.Contains(t, out, "# CI Performance Report")
	assert.Contains(t, out, "**50 runs**")
	assert.Contains(t, out, "### CI")
	assert.Contains(t, out, "| build |")

	// Changepoint section renders arrow icons, not literal direction strings
	assert.Contains(t, out, "## Performance Changes")
	assert.Contains(t, out, "▲")
	assert.NotContains(t, out, "**slowdown")

	assert.NotContains(t, out, "Outliers")

	// Parity with table/JSON (U4): the README markets markdown for PR
	// comments alongside failure/cost/pipeline features.
	assert.Contains(t, out, "## Failure Rates")
	assert.Contains(t, out, "| 15% |")
	assert.NotContains(t, out, "## Cost")
	assert.Contains(t, out, "## Pipeline Structure")
	assert.Contains(t, out, "deploy-stage")
	assert.NotContains(t, out, "Runner Sizing")
	assert.Contains(t, out, "## Step-Level Timing")
	assert.Contains(t, out, "docker build")
}

func TestCompactResult_FiltersNoise(t *testing.T) {
	result := analyze.AnalysisResult{
		Findings: []analyze.Finding{
			{Type: analyze.TypeSummary, Detail: analyze.SummaryDetail{Workflow: "CI"}},
			{Type: analyze.TypeChangepoint, Detail: analyze.ChangePointDetail{Category: analyze.CategoryRegression}},
			{Type: analyze.TypeChangepoint, Detail: analyze.ChangePointDetail{Category: analyze.CategorySpeedup}},
			{Type: analyze.TypeChangepoint, Detail: analyze.ChangePointDetail{Category: analyze.CategoryOscillating}},
			{Type: analyze.TypeChangepoint, Detail: analyze.ChangePointDetail{Category: analyze.CategoryMinor}},
			{Type: analyze.TypeChangepoint, Detail: analyze.ChangePointDetail{Category: analyze.CategoryMinor}},
			{Type: analyze.TypeFailure, Detail: analyze.FailureDetail{Workflow: "CI"}},
			{Type: analyze.TypeCost, Detail: analyze.CostDetail{Workflow: "CI"}},
		},
		Meta: analyze.ResultMeta{TotalRuns: 100},
	}

	compact := compactResult(&result)

	// Should keep: summary, 2 actionable changepoints, failure, cost = 5
	// Should drop: 1 oscillating + 2 minor = 3
	assert.Len(t, compact.Findings, 5)
	assert.Equal(t, 100, compact.Meta.TotalRuns)

	// Verify no oscillating or minor changepoints remain
	for _, f := range compact.Findings {
		if f.Type == analyze.TypeChangepoint {
			d, ok := f.Detail.(analyze.ChangePointDetail)
			require.True(t, ok)
			assert.NotEqual(t, analyze.CategoryOscillating, d.Category)
			assert.NotEqual(t, analyze.CategoryMinor, d.Category)
		}
	}
}

func richTestResult() *analyze.AnalysisResult {
	base := testResult()
	base.Findings = append(base.Findings, analyze.Finding{
		Type: analyze.TypeStepChangepoint, Severity: analyze.SeverityCritical,
		Title: "Performance slowdown in step \"Upload logs\" of job \"build\"",
		Detail: analyze.ChangePointDetail{
			WorkflowName: "CI", JobName: "build", StepName: "Upload logs",
			Direction: analyze.DirectionSlowdown, Category: analyze.CategoryRegression,
			BeforeMean: dur(13 * time.Second), AfterMean: dur(98 * time.Second), PctChange: 654,
			PriorLevel: dur(13 * time.Second), CurrentLevel: dur(98 * time.Second),
			PValue: 0.0004, QValue: 0.002, Persistence: analyze.PersistencePersistent, PostChangeRuns: 22,
			CommitSHA: "ccddeeff00112233", Date: time.Date(2026, 3, 20, 0, 0, 0, 0, time.UTC),
		},
	})
	base.StepTotals = []analyze.StepTotal{
		{Name: "docker build", Total: dur(2*time.Hour + 5*time.Minute), Runs: 50, Jobs: 1, Workflows: 1, PctOfJobTime: 50},
		{Name: "Checkout", Total: dur(4 * time.Minute), Runs: 150, Jobs: 3, Workflows: 2, PctOfJobTime: 1.6},
	}
	base.Findings = append(base.Findings,
		analyze.Finding{
			Type: analyze.TypeCost, Severity: analyze.SeverityInfo,
			Title: "Workflow \"CI\" cost",
			Detail: analyze.CostDetail{
				Workflow: "CI", TotalRuns: 50, BillableMinutes: 500,
				DailyRate: 50, PriorityScore: 100, DailySavingsEstimate: 5,
				Jobs: []analyze.JobCostBreakdown{
					{Name: "build", BillableMinutes: 300, Multiplier: 1, Runs: 50},
					{Name: "test", BillableMinutes: 200, Multiplier: 1, Runs: 50},
				},
			},
		},
		analyze.Finding{
			Type: analyze.TypeFailure, Severity: analyze.SeverityWarning,
			Title: "Workflow \"CI\" failure rate",
			Detail: analyze.FailureDetail{
				Workflow: "CI", TotalRuns: 100, FailureCount: 15, FailureRate: 0.15,
				ByConclusion: map[string]int{"failure": 10, "cancelled": 5},
				RetriedRuns:  3, ExtraAttempts: 4,
			},
		},
		analyze.Finding{
			Type: analyze.TypeOutlier, Severity: analyze.SeverityCritical,
			Title: "Outliers in CI / build",
			Detail: analyze.OutlierGroupDetail{
				WorkflowName: "CI", JobName: "build", Count: 5, ExcessTotal: dur(32 * time.Minute),
				WorstDuration: dur(15 * time.Minute), WorstPercentile: 99,
				WorstCommitSHA: "aabbccdd11223344", MaxSeverity: analyze.SeverityCritical,
			},
		},
		analyze.Finding{
			Type: analyze.TypePipeline, Severity: analyze.SeverityInfo,
			Title: "Pipeline structure for \"CI\"",
			Detail: analyze.PipelineDetail{
				Workflow: "CI", TotalRuns: 50,
				MedianWallClock: dur(20 * time.Minute), MedianJobSum: dur(35 * time.Minute),
				Parallelism:  0.6,
				CriticalPath: "deploy-stage",
				Stages: []analyze.PipelineStage{
					{Name: "build-stage", Jobs: []string{"build"}, Duration: dur(8 * time.Minute), PctOfPipeline: 40},
					{Name: "deploy-stage", Jobs: []string{"deploy"}, Duration: dur(12 * time.Minute), PctOfPipeline: 60, Sequential: true, PotentialSavings: dur(8 * time.Minute)},
				},
			},
		},
		analyze.Finding{
			Type: analyze.TypeRunner, Severity: analyze.SeverityInfo,
			Title: "Runner sizing: CI / quick",
			Detail: analyze.RunnerDetail{
				WorkflowName: "CI", JobName: "quick", RunnerLabel: "ubuntu-latest-16-cores",
				Cores: 16, MedianDur: dur(45 * time.Second), Runs: 30, Multiplier: 8,
				Issue: "oversized", Suggestion: "job takes 45s on 16 cores — consider downsizing to save ~8x cost",
			},
		},
		analyze.Finding{
			Type: analyze.TypeSteps, Severity: analyze.SeverityInfo,
			Title: "Step timing for CI / build",
			Detail: analyze.StepTimingDetail{
				WorkflowName: "CI", JobName: "build", TotalRuns: 50,
				Steps: []analyze.StepSummary{
					{Name: "docker build", Runs: 50, Median: dur(2 * time.Minute), P95: dur(4 * time.Minute), PctOfJob: 66, Volatility: 3.8},
					{Name: "checkout", Runs: 50, Median: dur(10 * time.Second), P95: dur(15 * time.Second), PctOfJob: 5, Volatility: 1.1},
				},
			},
		},
	)
	return base
}

func TestTableFormatter_AllSections(t *testing.T) {
	var buf bytes.Buffer
	err := TableFormatter{}.Format(&buf, richTestResult())
	require.NoError(t, err)

	out := buf.String()
	assert.Contains(t, out, "Triage")
	assert.NotContains(t, out, "CI Cost")
	assert.Contains(t, out, "Failure Rates")
	assert.Contains(t, out, "15%")
	assert.NotContains(t, out, "Outliers")
	assert.Contains(t, out, "Change Points")
	assert.Contains(t, out, "build")
	assert.NotContains(t, out, "Volatility")
	// Pipeline table (was 0% covered)
	assert.Contains(t, out, "deploy-stage")
	assert.Contains(t, out, "critical path")
	assert.Contains(t, out, "~8m/run if parallel", "sequential stages show the savings upper bound")
	assert.NotContains(t, out, "Runner Sizing")
}

func TestLLMFormatter_RawOutputWritesJSONFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "raw.json")
	var buf bytes.Buffer
	err := LLMFormatter{RawOutputPath: path}.Format(&buf, richTestResult())
	require.NoError(t, err)

	data, err := os.ReadFile(path) //nolint:gosec // path is a test temp file
	require.NoError(t, err, "--raw-output must write the file")
	var parsed map[string]any
	require.NoError(t, json.Unmarshal(data, &parsed), "raw output must be valid JSON")
	assert.Contains(t, parsed, "findings")
	assert.Contains(t, buf.String(), filepath.Base(path),
		"the briefing should point the LLM at the raw file")
}

func TestLLM_CategoryBreakdownDeterministic(t *testing.T) {
	// Two categories tied at the same count: map iteration order must not
	// decide their display order (flapping output flakes golden tests and
	// confuses diff-based consumers).
	d := &analyze.FailureDetail{ByCategory: map[string]int{"infra": 5, "build": 5, "test": 2}}
	first := categoryBreakdown(d)
	for range 50 {
		require.Equal(t, first, categoryBreakdown(d), "tied categories must have a stable order")
	}
	assert.Contains(t, first, "build")
	assert.Less(t, strings.Index(first, "build"), strings.Index(first, "infra"),
		"ties break lexicographically")
}

func TestLLM_BriefingIncludesCaveats(t *testing.T) {
	result := richTestResult()
	result.Diagnostics = []diag.Diagnostic{
		diag.New(diag.Warn, diag.KindPartialData, "graphql", "3 runs exceed 50 jobs; extra entries were not fetched"),
	}
	var buf bytes.Buffer
	require.NoError(t, LLMFormatter{}.Format(&buf, result))

	out := buf.String()
	assert.Contains(t, out, "## Data Caveats", "an LLM consumer must see partial-data caveats")
	assert.Contains(t, out, "extra entries were not fetched")
}

func TestFmtDur_HoursRenderAsHours(t *testing.T) {
	assert.Equal(t, "2h30m", fmtDur(dur(150*time.Minute)), "a 2.5h p95 rendered as '150m'")
	assert.Equal(t, "1h0m", fmtDur(dur(time.Hour)))
	assert.Equal(t, "5m30s", fmtDur(dur(5*time.Minute+30*time.Second)))
	assert.Equal(t, "45s", fmtDur(dur(45*time.Second)))
}

func TestJSONFormatter_EmptyDiagnosticsIsArray(t *testing.T) {
	var buf bytes.Buffer
	err := JSONFormatter{}.Format(&buf, &analyze.AnalysisResult{})
	require.NoError(t, err)
	assert.Contains(t, buf.String(), `"diagnostics": []`,
		`null breaks jq '.diagnostics[]' consumers`)
}

func TestMarkdownFormatter_EscapesPipesInNames(t *testing.T) {
	result := &analyze.AnalysisResult{
		Findings: []analyze.Finding{{
			Type: analyze.TypeFailure, Severity: analyze.SeverityWarning,
			Detail: analyze.FailureDetail{Workflow: "build|test", FailureRate: 0.2, FailureCount: 4, TotalRuns: 20},
		}},
	}
	var buf bytes.Buffer
	require.NoError(t, MarkdownFormatter{}.Format(&buf, result))
	assert.Contains(t, buf.String(), `build\|test`,
		"an unescaped pipe in a name breaks the markdown table")
	assert.NotContains(t, buf.String(), "| build|test |")
}

func TestProgress_QuietDiscardsEverything(t *testing.T) {
	r, w, err := os.Pipe()
	require.NoError(t, err)
	old := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = old }()

	p := NewProgressQuiet()
	p.Status("working")
	p.Log("noise")
	p.Done()
	require.NoError(t, w.Close())
	os.Stderr = old

	out, err := io.ReadAll(r)
	require.NoError(t, err)
	assert.Empty(t, string(out), "quiet mode must write nothing to stderr")
}

func TestProgress_NonTTYWritesLines(t *testing.T) {
	// Capture stderr through a pipe: exercises the real constructor's
	// non-TTY branch (plain lines, no ANSI clearing).
	r, w, err := os.Pipe()
	require.NoError(t, err)
	old := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = old }()

	p := NewProgress()
	p.Status("working on %s", "thing")
	p.Log("found %d items", 3)
	p.Done()
	require.NoError(t, w.Close())
	os.Stderr = old

	out, err := io.ReadAll(r)
	require.NoError(t, err)
	assert.Contains(t, string(out), "working on thing")
	assert.Contains(t, string(out), "found 3 items")
	assert.NotContains(t, string(out), "\033[", "no ANSI escapes on a non-TTY")
}

func TestMarkdownFormatter_SpeedupArrow(t *testing.T) {
	result := analyze.AnalysisResult{
		Findings: []analyze.Finding{
			{
				Type: "changepoint", Severity: analyze.SeverityWarning,
				Detail: analyze.ChangePointDetail{
					JobName: "deploy", ChangeIdx: 10,
					BeforeMean: dur(10 * time.Minute), AfterMean: dur(7 * time.Minute),
					PctChange: -30, Direction: analyze.DirectionSpeedup,
					PValue: 0.01, CommitSHA: "11223344aabbccdd",
					Date: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC),
				},
			},
		},
		Meta: analyze.ResultMeta{
			TotalRuns: 50,
			TimeRange: [2]time.Time{time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		},
	}

	var buf bytes.Buffer
	err := MarkdownFormatter{}.Format(&buf, &result)
	require.NoError(t, err)

	out := buf.String()
	assert.Contains(t, out, "▼")
	assert.NotContains(t, out, "speedup")
}

func TestLLMFormatter_AllSections(t *testing.T) {
	var buf bytes.Buffer
	err := LLMFormatter{}.Format(&buf, richTestResult())
	require.NoError(t, err)

	out := buf.String()
	assert.Contains(t, out, "Priority Findings")
	assert.Contains(t, out, "[FAILING]")
	assert.NotContains(t, out, "[COST]")
	assert.Contains(t, out, "Where the time goes")
	assert.Contains(t, out, "Raw Data")
	assert.NotContains(t, out, "Suggested Investigations")
	assert.NotContains(t, out, "Runner Sizing")
	assert.Contains(t, out, "- deploy-stage: 12m (60%, 1 jobs) [critical] [seq] (~8m/run if parallel)")
}

func TestGroupByType(t *testing.T) {
	findings := []analyze.Finding{
		{Type: analyze.TypeSummary},
		{Type: analyze.TypeSummary},
		{Type: analyze.TypeOutlier},
		{Type: analyze.TypeChangepoint},
		{Type: analyze.TypeFailure},
		{Type: analyze.TypeCost},
		{Type: analyze.TypeCost},
		{Type: analyze.TypeSteps},
	}

	g := groupByType(findings)
	assert.Len(t, g.Summaries, 2)
	assert.Len(t, g.Changepoints, 1)
	assert.Len(t, g.Failures, 1)
	assert.Len(t, g.Steps, 1)
}

func TestTruncSHA(t *testing.T) {
	assert.Equal(t, "aabbccdd", truncSHA("aabbccdd11223344"))
	assert.Equal(t, "short", truncSHA("short"))
	assert.Empty(t, truncSHA(""))
}

func TestFmtTotalTime(t *testing.T) {
	assert.Equal(t, "30m", fmtTotalTime(dur(30*time.Minute)))
	assert.Equal(t, "2h30m", fmtTotalTime(dur(150*time.Minute)))
	assert.Equal(t, "0m", fmtTotalTime(0))
}

func TestTableFormatter_StepTable(t *testing.T) {
	result := analyze.AnalysisResult{
		Findings: []analyze.Finding{
			{
				Type: analyze.TypeSteps, Severity: analyze.SeverityInfo,
				Detail: analyze.StepTimingDetail{
					WorkflowName: "CI", JobName: "build", TotalRuns: 50,
					Steps: []analyze.StepSummary{
						{Name: "Checkout", Runs: 50, Median: dur(5 * time.Second), P95: dur(8 * time.Second), PctOfJob: 3, Volatility: 1.2},
						{Name: "Build", Runs: 50, Median: dur(2 * time.Minute), P95: dur(3 * time.Minute), PctOfJob: 60, Volatility: 2.5},
						{Name: "Test", Runs: 50, Median: dur(1 * time.Minute), P95: dur(2 * time.Minute), PctOfJob: 30, Volatility: 1.1},
					},
				},
			},
		},
		Meta: analyze.ResultMeta{TotalRuns: 50, TimeRange: [2]time.Time{time.Now(), time.Now()}},
	}

	var buf bytes.Buffer
	err := TableFormatter{}.Format(&buf, &result)
	require.NoError(t, err)

	out := buf.String()
	assert.Contains(t, out, "Step Breakdown")
	assert.Contains(t, out, "Checkout")
	assert.Contains(t, out, "Build")
	assert.Contains(t, out, "60% of job")
	assert.NotContains(t, out, "[2.5x]")
}

func TestTableFormatter_OscillatingJobs(t *testing.T) {
	result := analyze.AnalysisResult{
		Findings: []analyze.Finding{
			{Type: analyze.TypeChangepoint, Severity: analyze.SeverityWarning, Detail: analyze.ChangePointDetail{
				JobName: "test", Direction: analyze.DirectionSlowdown, Category: analyze.CategoryOscillating, CurrentLevel: dur(8 * time.Minute),
				BeforeMean: dur(5 * time.Minute), AfterMean: dur(7 * time.Minute),
			}},
			{Type: analyze.TypeChangepoint, Severity: analyze.SeverityWarning, Detail: analyze.ChangePointDetail{
				JobName: "test", Direction: analyze.DirectionSpeedup, Category: analyze.CategoryOscillating, CurrentLevel: dur(8 * time.Minute),
				BeforeMean: dur(7 * time.Minute), AfterMean: dur(5 * time.Minute),
			}},
			{Type: analyze.TypeChangepoint, Severity: analyze.SeverityWarning, Detail: analyze.ChangePointDetail{
				JobName: "test", Direction: analyze.DirectionSlowdown, Category: analyze.CategoryOscillating, CurrentLevel: dur(8 * time.Minute),
				BeforeMean: dur(5 * time.Minute), AfterMean: dur(8 * time.Minute),
			}},
		},
		Meta: analyze.ResultMeta{TotalRuns: 50, TimeRange: [2]time.Time{time.Now(), time.Now()}},
	}

	var buf bytes.Buffer
	err := TableFormatter{}.Format(&buf, &result)
	require.NoError(t, err)

	out := buf.String()
	assert.Contains(t, out, "(3 change points on 1 oscillating job left out: too volatile for change detection)")
	assert.NotContains(t, out, "Oscillating Jobs")
	assert.NotContains(t, out, "trending up")
}

func TestTableFormatter_OscillatingJobsWithTheSameNameStayPerWorkflow(t *testing.T) {
	shift := func(workflow string, before, after time.Duration) analyze.Finding {
		now := map[string]time.Duration{"CI": 8 * time.Minute, "Release": 12 * time.Minute}[workflow]
		return analyze.Finding{Type: analyze.TypeChangepoint, Severity: analyze.SeverityWarning, Detail: analyze.ChangePointDetail{
			WorkflowName: workflow, JobName: "build", Category: analyze.CategoryOscillating,
			BeforeMean: dur(before), AfterMean: dur(after), CurrentLevel: dur(now),
		}}
	}
	result := analyze.AnalysisResult{
		Findings: []analyze.Finding{
			shift("CI", 5*time.Minute, 7*time.Minute),
			shift("CI", 7*time.Minute, 5*time.Minute),
			shift("CI", 5*time.Minute, 8*time.Minute),
			shift("Release", 20*time.Minute, 30*time.Minute),
			shift("Release", 30*time.Minute, 20*time.Minute),
			shift("Release", 20*time.Minute, 12*time.Minute),
		},
		Meta: analyze.ResultMeta{TotalRuns: 50, TimeRange: [2]time.Time{time.Now(), time.Now()}},
	}

	pal := plainPalette()
	var buf bytes.Buffer
	require.NoError(t, TableFormatter{pal: &pal}.Format(&buf, &result))

	out := buf.String()
	assert.Contains(t, out, "(6 change points on 2 oscillating jobs left out")
}

func TestTableFormatter_ChangePointPersistence(t *testing.T) {
	result := analyze.AnalysisResult{
		Findings: []analyze.Finding{
			{Type: analyze.TypeChangepoint, Severity: analyze.SeverityWarning, Detail: analyze.ChangePointDetail{
				JobName: "build", Direction: analyze.DirectionSlowdown, Category: analyze.CategoryRegression,
				BeforeMean: dur(3 * time.Minute), AfterMean: dur(4 * time.Minute),
				PctChange: 33, PValue: 0.001, CommitSHA: "aabbccdd11223344",
				Date:        time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
				Persistence: "persistent", PostChangeRuns: 30,
			}},
			{Type: analyze.TypeChangepoint, Severity: analyze.SeverityWarning, Detail: analyze.ChangePointDetail{
				JobName: "deploy", Direction: analyze.DirectionSpeedup, Category: analyze.CategorySpeedup,
				BeforeMean: dur(10 * time.Minute), AfterMean: dur(7 * time.Minute),
				PctChange: -30, PValue: 0.05, CommitSHA: "11223344aabbccdd",
				Date:        time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC),
				Persistence: "transient", PostChangeRuns: 15,
			}},
			{Type: analyze.TypeChangepoint, Severity: analyze.SeverityInfo, Detail: analyze.ChangePointDetail{
				JobName: "lint", Direction: analyze.DirectionSlowdown, Category: analyze.CategoryMinor,
				BeforeMean: dur(30 * time.Second), AfterMean: dur(32 * time.Second),
				PctChange: 7, PValue: 0.2, CommitSHA: "ccddaabb11223344",
				Date:        time.Date(2026, 4, 3, 0, 0, 0, 0, time.UTC),
				Persistence: "inconclusive", PostChangeRuns: 3,
			}},
		},
		Meta: analyze.ResultMeta{TotalRuns: 50, TimeRange: [2]time.Time{time.Now(), time.Now()}},
	}

	var buf bytes.Buffer
	err := TableFormatter{Verbose: true}.Format(&buf, &result)
	require.NoError(t, err)

	out := buf.String()
	assert.Contains(t, out, "30 runs")              // persistent
	assert.Contains(t, out, "transient")            // transient label
	assert.Contains(t, out, "? 3 runs")             // inconclusive
	assert.Contains(t, out, "Change Points (minor") // verbose shows minor
}

func TestFmtDur(t *testing.T) {
	tests := []struct {
		dur  analyze.Duration
		want string
	}{
		{dur(30 * time.Second), "30s"},
		{dur(90 * time.Second), "1m30s"},
		{dur(5 * time.Minute), "5m"},
		{dur(5*time.Minute + 30*time.Second), "5m30s"},
		{0, "0s"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			assert.Equal(t, tt.want, fmtDur(tt.dur))
		})
	}
}

func TestFormatters_SayWhenARegressionSpansSeveralSlowdowns(t *testing.T) {
	result := analyze.AnalysisResult{
		Findings: []analyze.Finding{{
			Type: analyze.TypeChangepoint, Severity: analyze.SeverityCritical,
			Detail: analyze.ChangePointDetail{
				WorkflowName: "Deploy", JobName: "deploy",
				Direction: analyze.DirectionSlowdown, Category: analyze.CategoryRegression,
				BeforeMean: dur(320 * time.Second), AfterMean: dur(1326 * time.Second), PctChange: 314,
				CommitSHA: "aaaaaaa1bbbb", Date: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC),
				Persistence: analyze.PersistencePersistent, PostChangeRuns: 218, Slowdowns: 2,
			},
		}},
		Meta: analyze.ResultMeta{TotalRuns: 236, TimeRange: [2]time.Time{time.Now(), time.Now()}},
	}
	pal := plainPalette()
	want := map[string]struct {
		formatter Formatter
		text      string
	}{
		"table":    {TableFormatter{pal: &pal}, "218 runs (2 slowdowns)"},
		"markdown": {MarkdownFormatter{}, "persistent, 218 runs after, over 2 slowdowns)"},
		"llm":      {LLMFormatter{}, "over 2 slowdowns, the largest at commit `aaaaaaa1` on 2026-03-01"},
	}
	for name, tc := range want {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			require.NoError(t, tc.formatter.Format(&buf, &result))
			assert.Contains(t, buf.String(), tc.text)
		})
	}
}

func queueTestResult(median, p95 time.Duration) *analyze.AnalysisResult {
	return &analyze.AnalysisResult{
		Findings: []analyze.Finding{{
			Type: analyze.TypeSummary, Severity: analyze.SeverityInfo,
			Detail: analyze.SummaryDetail{
				Workflow: "Deploy",
				Stats:    analyze.SummaryStats{TotalRuns: 50, Median: dur(10 * time.Minute), P95: dur(12 * time.Minute), TotalTime: dur(500 * time.Minute)},
				Queue:    analyze.QueueStats{Median: dur(median), P95: dur(p95)},
			},
		}},
		Overview: &analyze.Overview{
			Weeks: 1, RunnerHoursPerWeek: 8,
			Rows: []analyze.OverviewRow{{
				Workflow: "Deploy", RunsPerWeek: 50, Typical: dur(10 * time.Minute), Slow: dur(12 * time.Minute), RunnerHoursPerWeek: 8, PctOfJobTime: 100,
				Queue: &analyze.QueueStats{Median: dur(median), P95: dur(p95)},
			}},
		},
		Meta: analyze.ResultMeta{TotalRuns: 50, TimeRange: [2]time.Time{time.Now(), time.Now()}},
	}
}

func TestFormatters_QueueTimeShowsTheTailAndIgnoresRunnerPickup(t *testing.T) {
	pal := plainPalette()
	render := func(f Formatter, median, p95 time.Duration) string {
		var buf bytes.Buffer
		require.NoError(t, f.Format(&buf, queueTestResult(median, p95)))
		return buf.String()
	}

	// A few seconds is a runner picking the job up, on every workflow.
	assert.NotContains(t, render(TableFormatter{pal: &pal}, 6*time.Second, 38*time.Second), "queue")

	// A short median can hide runs that waited half an hour for a concurrency group.
	assert.Contains(t, render(TableFormatter{pal: &pal}, 7*time.Second, 27*time.Minute+34*time.Second), "[queue 7s, p95 27m34s]")
	assert.Contains(t, render(LLMFormatter{}, 7*time.Second, 27*time.Minute+34*time.Second), "| 7s (p95 27m34s) |")
	assert.Contains(t, render(LLMFormatter{}, 6*time.Second, 38*time.Second), "| 6s |")
}

func failureResult(kind string, passedOnRetry int) *analyze.AnalysisResult {
	return &analyze.AnalysisResult{
		Findings: []analyze.Finding{{
			Type: analyze.TypeFailure, Severity: analyze.SeverityWarning, Title: "CI",
			Detail: analyze.FailureDetail{
				Workflow: "CI", TotalRuns: 100, FailureCount: 10, FailureRate: 0.10, FailureKind: kind,
				ByConclusion: map[string]int{"failure": 10},
				RetriedRuns:  14, PassedOnRetry: passedOnRetry, ExtraAttempts: 15,
			},
		}},
		Meta: analyze.ResultMeta{TotalRuns: 100},
	}
}

func TestLLMFormatter_TagsAWorkflowFlakyOnlyWhenTheAnalyzerSaysSo(t *testing.T) {
	for kind, tag := range map[string]string{
		analyze.FailureKindFlaky:      "[FLAKY]",
		analyze.FailureKindSystematic: "[SYSTEMATIC]",
		analyze.FailureKindMixed:      "[FAILING]",
		analyze.FailureKindUnknown:    "[FAILING]",
	} {
		var buf bytes.Buffer
		require.NoError(t, LLMFormatter{}.Format(&buf, failureResult(kind, 13)))
		assert.Contains(t, buf.String(), "- **"+tag+"** CI:", kind)
	}
}

func TestFormatters_SayHowManyRetriedRunsThenPassed(t *testing.T) {
	var llm, table bytes.Buffer
	require.NoError(t, LLMFormatter{}.Format(&llm, failureResult(analyze.FailureKindMixed, 13)))
	require.NoError(t, (&TableFormatter{}).Format(&table, failureResult(analyze.FailureKindMixed, 13)))

	assert.Contains(t, llm.String(), "14 retried (13 then passed, +15 extra attempts)")
	assert.Contains(t, table.String(), "retried: 14 (13 then passed, +15 attempts)")
}

func TestTableFormatter_TriageRowDoesNotCallFailingWorkflowsFlaky(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, (&TableFormatter{}).Format(&buf, richTestResult()))

	assert.Contains(t, buf.String(), "Failing:")
	assert.NotContains(t, buf.String(), "Flaky:")
}

func stepTotalsResult() *analyze.AnalysisResult {
	r := testResult()
	r.StepTotals = []analyze.StepTotal{
		{Name: "Run tests", Total: dur(36*time.Hour + 12*time.Minute), Runs: 1285, Jobs: 6, Workflows: 2, PctOfJobTime: 14.9},
		{Name: "Install | deps", Total: dur(12*time.Hour + 48*time.Minute), Runs: 2771, Jobs: 10, Workflows: 4, PctOfJobTime: 5.3},
	}
	return r
}

func TestFormatters_ShowWhereStepTimeGoes(t *testing.T) {
	pal := plainPalette()
	for name, f := range map[string]Formatter{
		"llm":      LLMFormatter{},
		"markdown": MarkdownFormatter{},
		"table":    TableFormatter{pal: &pal},
	} {
		var buf bytes.Buffer
		require.NoError(t, f.Format(&buf, stepTotalsResult()), name)
		out := buf.String()

		assert.Contains(t, out, "Step Totals", name)
		assert.Regexp(t, `Run tests\W+36h12m\W+14\.9%`, out, name)
		assert.Regexp(t, `1285 runs\W+6 jobs\W+2 workflows`, out, name)
	}
}

func TestFormatters_OmitStepTotalsWhenThereAreNone(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, LLMFormatter{}.Format(&buf, testResult()))

	assert.NotContains(t, buf.String(), "Step Totals")
}

func sameJobNameInTwoWorkflows() *analyze.AnalysisResult {
	var findings []analyze.Finding
	for _, wf := range []string{"CI", "Release"} {
		findings = append(findings,
			analyze.Finding{
				Type: analyze.TypeChangepoint, Severity: analyze.SeverityCritical, Title: "Performance slowdown in job \"build\"",
				Detail: analyze.ChangePointDetail{
					WorkflowName: wf, JobName: "build", Direction: analyze.DirectionSlowdown,
					Category: analyze.CategoryRegression, Persistence: analyze.PersistencePersistent,
					BeforeMean: dur(5 * time.Minute), AfterMean: dur(8 * time.Minute), PctChange: 60,
					PValue: 0.001, PostChangeRuns: 20, CommitSHA: "aabbccdd11223344",
					Date: time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC),
				},
			},
			analyze.Finding{
				Type: analyze.TypeOutlier, Severity: analyze.SeverityWarning, Title: "Outliers in " + wf + " / build",
				Detail: analyze.OutlierGroupDetail{
					WorkflowName: wf, JobName: "build", Count: 5, ExcessTotal: dur(20 * time.Minute),
					WorstDuration: dur(15 * time.Minute), WorstPercentile: 99, MaxSeverity: analyze.SeverityWarning,
				},
			})
	}
	return &analyze.AnalysisResult{Findings: findings, Meta: analyze.ResultMeta{TotalRuns: 100}}
}

func TestFormatters_NameTheWorkflowOfAJobWithAChangePoint(t *testing.T) {
	pal := plainPalette()
	for name, f := range map[string]Formatter{
		"llm":      LLMFormatter{},
		"markdown": MarkdownFormatter{},
		"table":    TableFormatter{pal: &pal},
	} {
		var buf bytes.Buffer
		require.NoError(t, f.Format(&buf, sameJobNameInTwoWorkflows()), name)

		assert.Regexp(t, `(▲|REGRESSION)\W+(\+60%\W+in\W+)?CI / build`, buf.String(), name)
		assert.Regexp(t, `(▲|REGRESSION)\W+(\+60%\W+in\W+)?Release / build`, buf.String(), name)
	}
}

func regressionAndRevertedShift() *analyze.AnalysisResult {
	shift := func(job, category string) analyze.Finding {
		return analyze.Finding{
			Type: analyze.TypeChangepoint, Severity: analyze.SeverityCritical,
			Detail: analyze.ChangePointDetail{
				WorkflowName: "CI", JobName: job, Direction: analyze.DirectionSlowdown, Category: category,
				BeforeMean: dur(5 * time.Minute), AfterMean: dur(8 * time.Minute), PctChange: 60, PValue: 0.001,
				Persistence: analyze.PersistencePersistent, PostChangeRuns: 20, CommitSHA: "aabbccdd11223344",
			},
		}
	}
	return &analyze.AnalysisResult{
		Findings: []analyze.Finding{shift("still-slow", analyze.CategoryRegression), shift("back-to-normal", analyze.CategoryReverted)},
		Meta:     analyze.ResultMeta{TotalRuns: 100},
	}
}

func TestTableAndMarkdown_HideRevertedShiftsUnlessVerbose(t *testing.T) {
	pal := plainPalette()
	for name, formatters := range map[string][2]Formatter{
		"table":    {TableFormatter{pal: &pal}, TableFormatter{pal: &pal, Verbose: true}},
		"markdown": {MarkdownFormatter{}, MarkdownFormatter{Verbose: true}},
	} {
		var quiet, verbose bytes.Buffer
		require.NoError(t, formatters[0].Format(&quiet, regressionAndRevertedShift()), name)
		require.NoError(t, formatters[1].Format(&verbose, regressionAndRevertedShift()), name)

		assert.Contains(t, quiet.String(), "still-slow", name)
		assert.NotContains(t, quiet.String(), "back-to-normal", name)
		assert.Regexp(t, `1 minor or reverted change point`, quiet.String(), name)
		assert.Contains(t, verbose.String(), "back-to-normal", name)
	}
}

func TestMarkdown_SummarizesOscillatingJobsInsteadOfListingTheirChangePoints(t *testing.T) {
	shift := func(job, category string, pct float64) analyze.Finding {
		return analyze.Finding{
			Type: analyze.TypeChangepoint, Severity: analyze.SeverityCritical,
			Detail: analyze.ChangePointDetail{
				WorkflowName: "CI", JobName: job, Direction: analyze.DirectionSlowdown, Category: category,
				BeforeMean: dur(5 * time.Minute), AfterMean: dur(8 * time.Minute), PctChange: pct, PValue: 0.001,
				Persistence: analyze.PersistencePersistent, PostChangeRuns: 20, CommitSHA: "aabbccdd11223344",
			},
		}
	}
	result := &analyze.AnalysisResult{
		Findings: []analyze.Finding{
			shift("still-slow", analyze.CategoryRegression, 60),
			shift("bouncy", analyze.CategoryOscillating, 41),
			shift("bouncy", analyze.CategoryOscillating, 42),
			shift("bouncy", analyze.CategoryOscillating, 43),
			shift("jumpy", analyze.CategoryOscillating, 44),
			shift("folded", analyze.CategoryMinor, 45),
		},
		Meta: analyze.ResultMeta{TotalRuns: 100},
	}

	var buf bytes.Buffer
	require.NoError(t, MarkdownFormatter{}.Format(&buf, result))
	out := buf.String()

	assert.Contains(t, out, "## Performance Changes (1)")
	assert.Contains(t, out, "still-slow")
	assert.NotContains(t, out, "+41%")
	assert.NotContains(t, out, "+45%")
	assert.Contains(t, out, "4 change points on 2 oscillating jobs left out")
	assert.Contains(t, out, "1 minor or reverted change point hidden")
}

func TestLLMFormatter_CountsOscillatingJobsInOneLine(t *testing.T) {
	shift := func(before, after time.Duration) analyze.Finding {
		return analyze.Finding{
			Type: analyze.TypeChangepoint, Severity: analyze.SeverityCritical,
			Detail: analyze.ChangePointDetail{
				WorkflowName: "CI", JobName: "bouncy", Category: analyze.CategoryOscillating,
				BeforeMean: dur(before), AfterMean: dur(after), CurrentLevel: dur(133 * time.Second),
			},
		}
	}
	result := &analyze.AnalysisResult{
		Findings: []analyze.Finding{
			shift(93*time.Second, 150*time.Second),
			shift(150*time.Second, 100*time.Second),
			shift(100*time.Second, 133*time.Second),
		},
		Meta: analyze.ResultMeta{TotalRuns: 100},
	}

	var buf bytes.Buffer
	require.NoError(t, LLMFormatter{}.Format(&buf, result))

	assert.Contains(t, buf.String(), "\n3 change points on 1 oscillating job left out: too volatile for change detection.\n")
	assert.NotContains(t, buf.String(), "## Oscillating Jobs")
	assert.NotContains(t, buf.String(), "trending up")
}

func TestLLMFormatter_NoOscillatingSectionWithoutOscillatingJobs(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, LLMFormatter{}.Format(&buf, testResult()))

	assert.NotContains(t, buf.String(), "oscillating job")
}

func TestMarkdown_CountsOscillatingJobsWhoseLabelsCollideSeparately(t *testing.T) {
	shift := func(workflow, job string) analyze.Finding {
		return analyze.Finding{Type: analyze.TypeChangepoint, Severity: analyze.SeverityCritical, Detail: analyze.ChangePointDetail{
			WorkflowName: workflow, JobName: job, Category: analyze.CategoryOscillating,
		}}
	}
	result := &analyze.AnalysisResult{Findings: []analyze.Finding{shift("CI / build", "test"), shift("CI", "build / test")}}

	var buf bytes.Buffer
	require.NoError(t, MarkdownFormatter{}.Format(&buf, result))

	assert.Contains(t, buf.String(), "2 change points on 2 oscillating jobs left out")
}

func stepRegressionResult() *analyze.AnalysisResult {
	stepRegression := func(job, stepName string, before, after time.Duration) analyze.Finding {
		return analyze.Finding{
			Type: analyze.TypeStepChangepoint, Severity: analyze.SeverityCritical,
			Detail: analyze.ChangePointDetail{
				WorkflowName: "CI", JobName: job, StepName: stepName,
				Direction: analyze.DirectionSlowdown, Category: analyze.CategoryRegression,
				BeforeMean: dur(before), AfterMean: dur(after), PctChange: float64(after-before) / float64(before) * 100,
				PValue: 0.001, Persistence: analyze.PersistencePersistent, PostChangeRuns: 40,
				CommitSHA: "aabbccdd11223344", Date: time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC),
			},
		}
	}
	return &analyze.AnalysisResult{
		Findings: []analyze.Finding{
			stepRegression("lint", "Install", 20*time.Second, 35*time.Second),
			stepRegression("build", "Upload logs", 13*time.Second, 98*time.Second),
		},
		Meta: analyze.ResultMeta{TotalRuns: 100},
	}
}

func TestFormatters_ListStepRegressionsLargestFirst(t *testing.T) {
	pal := plainPalette()
	for name, f := range map[string]Formatter{
		"llm":      LLMFormatter{},
		"markdown": MarkdownFormatter{},
		"table":    TableFormatter{pal: &pal},
	} {
		var buf bytes.Buffer
		require.NoError(t, f.Format(&buf, stepRegressionResult()), name)
		out := buf.String()

		upload := strings.Index(out, "CI / build › Upload logs")
		install := strings.Index(out, "CI / lint › Install")
		require.GreaterOrEqual(t, upload, 0, "%s: the larger step regression is missing", name)
		require.Greater(t, install, upload, "%s: the smaller step regression must come second", name)
		assert.Regexp(t, `\+654%\W+(\(|in\W+)?.*13s\W+(->\W+)?1m38s`, out, name)
	}
}

func TestLLMFormatter_StepRegressionsAreTagged(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, LLMFormatter{}.Format(&buf, stepRegressionResult()))

	assert.Contains(t, buf.String(), "- **[STEP REGRESSION]** CI / build › Upload logs: +654% (13s -> 1m38s) at commit `aabbccdd` on 2026-03-15")
	assert.NotContains(t, buf.String(), "No critical findings")
}

func TestFormatters_NoStepRegressionSectionWithoutAny(t *testing.T) {
	pal := plainPalette()
	for name, f := range map[string]Formatter{
		"markdown": MarkdownFormatter{},
		"table":    TableFormatter{pal: &pal},
	} {
		var buf bytes.Buffer
		require.NoError(t, f.Format(&buf, testResult()), name)
		assert.NotContains(t, buf.String(), "Step Regressions", name)
	}
}

func TestOscillatingNote_OneChangePointIsSingular(t *testing.T) {
	one := []analyze.Finding{{Type: analyze.TypeChangepoint, Detail: analyze.ChangePointDetail{
		WorkflowName: "CI", JobName: "build", Category: analyze.CategoryOscillating,
	}}}

	assert.Equal(t, "1 change point on 1 oscillating job left out: too volatile for change detection", oscillatingNote(one))
}

func TestHumanFormats_PrintNoReportVocabulary(t *testing.T) {
	result := richTestResult()
	for i := range result.Findings {
		if d, ok := result.Findings[i].Detail.(analyze.SummaryDetail); ok {
			d.Stats.VolatilityLabel = analyze.VolatilityVolatile
			result.Findings[i].Detail = d
		}
	}
	pal := plainPalette()
	for name, formatter := range map[string]Formatter{
		"table": TableFormatter{pal: &pal, Verbose: true}, "markdown": MarkdownFormatter{Verbose: true}, "llm": LLMFormatter{RawOutputPath: filepath.Join(t.TempDir(), "raw.json")},
	} {
		var buf bytes.Buffer
		require.NoError(t, formatter.Format(&buf, result), name)
		for _, gone := range []string{"Glossary", "Volatility", "volatile", "Unpredictable", "P-VALUE", "p=0.", "0.0004", "3.8x"} {
			assert.NotContains(t, buf.String(), gone, name)
		}
	}
}

func TestMarkdown_ListsStepTimingForTheFirstFiveJobs(t *testing.T) {
	result := &analyze.AnalysisResult{}
	for _, job := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		result.Findings = append(result.Findings, analyze.Finding{
			Type: analyze.TypeSteps,
			Detail: analyze.StepTimingDetail{
				WorkflowName: "CI", JobName: job, TotalRuns: 50,
				Steps: []analyze.StepSummary{{Name: "build", Median: dur(time.Minute), P95: dur(2 * time.Minute), PctOfJob: 80}},
			},
		})
	}

	var buf bytes.Buffer
	require.NoError(t, MarkdownFormatter{}.Format(&buf, result))
	assert.Equal(t, 5, strings.Count(buf.String(), "### CI / "))
	assert.Contains(t, buf.String(), "### CI / e\n")
	assert.NotContains(t, buf.String(), "### CI / f\n")
	assert.Contains(t, buf.String(), "_2 more jobs hidden — use -v to include them._")

	buf.Reset()
	require.NoError(t, MarkdownFormatter{Verbose: true}.Format(&buf, result))
	assert.Equal(t, 7, strings.Count(buf.String(), "### CI / "))
	assert.NotContains(t, buf.String(), "more jobs hidden")
}

func TestHiddenStepJobs_OneJobIsSingular(t *testing.T) {
	result := &analyze.AnalysisResult{}
	for _, job := range []string{"a", "b", "c", "d", "e", "f"} {
		result.Findings = append(result.Findings, analyze.Finding{
			Type: analyze.TypeSteps,
			Detail: analyze.StepTimingDetail{
				WorkflowName: "CI", JobName: job, TotalRuns: 50,
				Steps: []analyze.StepSummary{{Name: "build", Median: dur(time.Minute), P95: dur(2 * time.Minute), PctOfJob: 80}},
			},
		})
	}
	pal := plainPalette()
	for name, formatter := range map[string]Formatter{"markdown": MarkdownFormatter{}, "table": TableFormatter{pal: &pal}} {
		var buf bytes.Buffer
		require.NoError(t, formatter.Format(&buf, result), name)
		assert.Contains(t, buf.String(), "1 more job hidden", name)
	}
}

func TestTableFormatter_ColoredChangePointHeaderLinesUpWithItsRows(t *testing.T) {
	result := &analyze.AnalysisResult{Findings: []analyze.Finding{{
		Type: analyze.TypeChangepoint, Severity: analyze.SeverityCritical,
		Detail: analyze.ChangePointDetail{
			WorkflowName: "CI", JobName: "long job name", Direction: analyze.DirectionSlowdown, Category: analyze.CategoryRegression,
			PctChange: 100, BeforeMean: dur(time.Minute), AfterMean: dur(2 * time.Minute), CommitSHA: "aabbccdd11223344",
			Date: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), Persistence: analyze.PersistencePersistent, PostChangeRuns: 20,
		},
	}}}
	pal := colorPalette()
	var buf bytes.Buffer
	require.NoError(t, TableFormatter{pal: &pal}.Format(&buf, result))

	visible := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(buf.String(), "")
	var header, row string
	for line := range strings.SplitSeq(visible, "\n") {
		switch {
		case strings.Contains(line, "DIR") && strings.Contains(line, "STATUS"):
			header = line
		case strings.Contains(line, "CI / long job name"):
			row = line
		}
	}
	require.NotEmpty(t, header)
	require.NotEmpty(t, row)
	column := func(line, text string) int {
		before, _, found := strings.Cut(line, text)
		require.True(t, found, "%q in %q", text, line)
		return utf8.RuneCountInString(before)
	}
	assert.Equal(t, column(row, "CI / long job name"), column(header, "JOB"))
	assert.Equal(t, column(row, "+100%"), column(header, "CHANGE"))
	assert.Equal(t, column(row, "aabbccd"), column(header, "COMMIT"))
	assert.Equal(t, column(row, "✓"), column(header, "STATUS"))
}

// stepRegressionWith renders the rich result after edit changed its step regression.
func stepRegressionWith(t *testing.T, edit func(*analyze.ChangePointDetail)) map[string]string {
	t.Helper()
	result := richTestResult()
	for i := range result.Findings {
		if d, ok := result.Findings[i].Detail.(analyze.ChangePointDetail); ok && result.Findings[i].Type == analyze.TypeStepChangepoint {
			edit(&d)
			result.Findings[i].Detail = d
		}
	}
	pal := plainPalette()
	out := make(map[string]string)
	for name, formatter := range map[string]Formatter{
		"table": TableFormatter{pal: &pal}, "markdown": MarkdownFormatter{}, "llm": LLMFormatter{RawOutputPath: filepath.Join(t.TempDir(), "raw.json")},
	} {
		var buf bytes.Buffer
		require.NoError(t, formatter.Format(&buf, result), name)
		out[name] = buf.String()
	}
	return out
}

func TestFormats_ACommitTakenFromTheDefaultBranchIsNamedAsTheFirstOnIt(t *testing.T) {
	out := stepRegressionWith(t, func(d *analyze.ChangePointDetail) { d.CommitBranch = "trunk" })

	assert.Contains(t, out["markdown"], "since 2026-03-20, first on trunk at `ccddeeff`")
	assert.Contains(t, out["llm"], "since 2026-03-20, first on trunk at `ccddeeff`")
	assert.Contains(t, out["table"], "Commit: the first on trunk since the date")
}

func TestFormats_AChangePointWithoutACommitIsDatedOnly(t *testing.T) {
	out := stepRegressionWith(t, func(d *analyze.ChangePointDetail) { d.CommitSHA = "" })

	assert.Contains(t, out["markdown"], "`CI / build › Upload logs` since 2026-03-20 —")
	assert.Contains(t, out["llm"], "(13s -> 1m38s) since 2026-03-20 --")
	assert.NotContains(t, out["table"], "Commit: the first on")
}

func TestFormats_AFoldedStepRegressionSaysInHowManyOtherJobsTheStepGotSlower(t *testing.T) {
	result := richTestResult()
	for i := range result.Findings {
		if d, ok := result.Findings[i].Detail.(analyze.ChangePointDetail); ok && result.Findings[i].Type == analyze.TypeStepChangepoint {
			d.OtherJobs = []analyze.JobRef{{WorkflowName: "CI", JobName: "test"}, {WorkflowName: "Release", JobName: "build"}}
			result.Findings[i].Detail = d
		}
	}
	pal := plainPalette()
	for name, formatter := range map[string]Formatter{
		"table": TableFormatter{pal: &pal}, "markdown": MarkdownFormatter{}, "llm": LLMFormatter{RawOutputPath: filepath.Join(t.TempDir(), "raw.json")},
	} {
		var buf bytes.Buffer
		require.NoError(t, formatter.Format(&buf, result), name)
		assert.Contains(t, buf.String(), "CI / build › Upload logs (and 2 other jobs)", name)
	}
}
