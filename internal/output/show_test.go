package output

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/analyze"
)

func showTestView() *analyze.WorkflowView {
	since := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	m := func(n float64) analyze.Duration { return analyze.Duration(n * float64(time.Minute)) }
	return &analyze.WorkflowView{
		Kind: "workflow", Workflow: "CI", Path: ".github/workflows/ci.yml",
		TypicalRun: &analyze.Waterfall{
			RunID: 1001, CreatedAt: since.AddDate(0, 0, 3), HeadBranch: "main", WallClock: m(16),
			Jobs: []analyze.WaterfallJob{
				{Name: "build", Start: m(0.5), Duration: m(4)},
				{Name: "test (1)", Start: m(5), Duration: m(11)},
				{Name: "test (2)", Start: m(5), Duration: m(6)},
				{Name: "lint", Start: m(0.5), Duration: m(1)},
			},
		},
		Jobs: &analyze.Overview{
			Weeks: 1.5, RunnerHoursPerWeek: 30,
			Rows: []analyze.OverviewRow{
				{Workflow: "CI", JobGroup: "test", RunsPerWeek: 70, Typical: m(11), Slow: m(19), RunnerHoursPerWeek: 22, PctOfJobTime: 73.3},
				{Workflow: "CI", JobGroup: "build", RunsPerWeek: 70, Typical: m(4), Slow: m(6), RunnerHoursPerWeek: 7, PctOfJobTime: 23.3},
			},
			Other:  &analyze.OverviewShare{Rows: 1, RunnerHoursPerWeek: 1, PctOfJobTime: 3.3},
			Failed: analyze.OverviewShare{RunnerHoursPerWeek: 2, PctOfJobTime: 6.7},
		},
		Weeks: []analyze.WeekRow{
			{Start: since, End: since.AddDate(0, 0, 7), Runs: 72, Typical: m(15), Slow: m(21), RunnerHours: 31.2},
			{Start: since.AddDate(0, 0, 7), End: since.AddDate(0, 0, 10), Runs: 33, Typical: m(16), Slow: m(20), RunnerHours: 14},
		},
		WhatIf: []analyze.WhatIf{
			{CutPct: 15, RunnerHoursPerWeek: 4.5, WaitingHoursPerWeek: new(1.2)},
			{CutPct: 30, RunnerHoursPerWeek: 9, WaitingHoursPerWeek: new(1.6)},
			{CutPct: 50, RunnerHoursPerWeek: 15, WaitingHoursPerWeek: new(1.6)},
		},
		Links: []analyze.RunLink{
			{Label: "typical", RunID: 1001, Took: analyze.Duration(16 * time.Minute), CreatedAt: since.AddDate(0, 0, 3)},
			{Label: "slow", RunID: 1002, JobID: 5002, Took: analyze.Duration(21 * time.Minute), CreatedAt: since.AddDate(0, 0, 5)},
			{Label: "slowest", RunID: 1003, Took: analyze.Duration(64 * time.Minute), CreatedAt: since.AddDate(0, 0, 8)},
		},
		Meta: analyze.ResultMeta{
			Repo: "example-org/example-repo", TotalRuns: 105, TimeRange: [2]time.Time{since, since.AddDate(0, 0, 10)},
			Incomplete: []analyze.IncompleteWorkflow{{Workflow: "CI", Hydrated: 105, Listed: 107}},
		},
	}
}

func showTestJobView() *analyze.JobView {
	view := showTestView()
	m := func(n float64) analyze.Duration { return analyze.Duration(n * float64(time.Minute)) }
	return &analyze.JobView{
		Kind: "job", Workflow: "CI", Job: "test",
		Shards: []analyze.ShardRow{
			{Name: "test (1)", Runs: 105, Typical: m(11), Slow: m(19), RunnerHoursPerWeek: 13},
			{Name: "test (2)", Runs: 105, Typical: m(6), Slow: m(9), RunnerHoursPerWeek: 9},
		},
		Steps: []analyze.StepRow{
			{Name: "Run tests", Runs: 210, Typical: m(7), Slow: m(15), PctOfJobTime: 81.5},
			{Name: "Set up Go", Runs: 210, Typical: m(1), Slow: m(2), PctOfJobTime: 12.2},
			{Name: "Checkout | fetch", Runs: 210, Typical: m(0.25), Slow: m(0.5), PctOfJobTime: 3},
		},
		Weeks:  view.Weeks,
		WhatIf: view.WhatIf,
		Links:  view.Links,
		Meta:   view.Meta,
	}
}

func TestGolden_ShowJobTable(t *testing.T) {
	var buf bytes.Buffer
	pal := plainPalette()
	writeJobTable(&buf, showTestJobView(), &pal)
	checkGolden(t, "show_job_table.golden", buf.Bytes())
}

func TestGolden_ShowJobMarkdown(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, FormatView(&buf, showTestJobView(), "markdown"))
	checkGolden(t, "show_job_markdown.golden", buf.Bytes())
}

func TestFormatView_JSONSaysWhichKindOfViewItIs(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, FormatView(&buf, showTestJobView(), "json"))
	assert.Contains(t, buf.String(), `"kind": "job"`)
}

func TestGolden_ShowWorkflowTable(t *testing.T) {
	var buf bytes.Buffer
	pal := plainPalette()
	writeWorkflowTable(&buf, showTestView(), &pal)
	checkGolden(t, "show_workflow_table.golden", buf.Bytes())
}

func TestGolden_ShowWorkflowMarkdown(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, FormatView(&buf, showTestView(), "markdown"))
	checkGolden(t, "show_workflow_markdown.golden", buf.Bytes())
}

func TestFormatWorkflowView_JSONListsNoDiagnosticsAsAnEmptyList(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, FormatView(&buf, showTestView(), "json"))
	assert.Contains(t, buf.String(), `"diagnostics": []`)
	assert.Contains(t, buf.String(), `"typical_run": {`)
}

func TestFormatWorkflowView_RejectsTheBriefing(t *testing.T) {
	err := FormatView(&bytes.Buffer{}, showTestView(), "llm")
	require.EqualError(t, err, `unknown format "llm" (supported: table, json, markdown)`)
}

func TestWaterfallLines_ABarSpansItsJobOnTheRunsScale(t *testing.T) {
	lines := waterfallLines(showTestView().TypicalRun)

	require.Len(t, lines, 5)
	assert.Equal(t, "JOB       START  TOOK", lines[0])
	assert.Equal(t, "test (1)     5m   11m  "+spaces(12)+bar(28), lines[2], "5 to 16 of 16 minutes: columns 12.5 to 40")
	assert.Equal(t, "lint        30s    1m  "+spaces(1)+bar(3), lines[4], "30s to 1m30s: columns 1.25 to 3.75")
}

func spaces(n int) string { return string(bytes.Repeat([]byte(" "), n)) }
func bar(n int) string    { return string(bytes.Repeat([]byte("█"), n)) }

func TestWeekCells_AShortLastWeekSaysHowLongItIs(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for span, want := range map[time.Duration]string{
		7 * 24 * time.Hour: "2026-12-01",
		158 * time.Hour:    "2026-12-01 (6d14h)",
		3 * 24 * time.Hour: "2026-12-01 (3d)",
		8 * time.Hour:      "2026-12-01 (8h)",
		20 * time.Minute:   "2026-12-01 (under 1h)",
	} {
		assert.Equal(t, want, weekCells(&analyze.WeekRow{Start: start, End: start.Add(span)})[0])
	}
}

func TestWaterfallLines_AJobStartedBeforeItsRunStartsItsBarAtTheEdge(t *testing.T) {
	r := &analyze.Waterfall{WallClock: analyze.Duration(time.Minute), Jobs: []analyze.WaterfallJob{
		{Name: "build", Start: analyze.Duration(-2 * time.Second), Duration: analyze.Duration(62 * time.Second)},
	}}

	lines := waterfallLines(r)

	assert.Equal(t, "build    -2s  1m02s  "+bar(40), lines[1])
}

func showTestStepView() *analyze.StepView {
	view := showTestView()
	m := func(n float64) analyze.Duration { return analyze.Duration(n * float64(time.Minute)) }
	return &analyze.StepView{
		Kind: "step", Step: "Set up Go", Runs: 105,
		Jobs: []analyze.StepJobRow{
			{Workflow: "CI", Job: "test", Runs: 210, Typical: m(1), Slow: m(2.5), PctOverTwiceTypical: 7.1, RunnerHoursPerWeek: 2.4},
			{Workflow: "Lint | docs", Job: "lint", Runs: 90, Typical: m(0.5), Slow: m(0.75), PctOverTwiceTypical: 0, RunnerHoursPerWeek: 0.5},
		},
		Total:  analyze.StepJobRow{Runs: 300, Typical: m(1), Slow: m(2.25), PctOverTwiceTypical: 5, RunnerHoursPerWeek: 2.9},
		WhatIf: view.WhatIf,
		Links:  view.Links,
		Meta:   view.Meta,
	}
}

func TestGolden_ShowStepTable(t *testing.T) {
	var buf bytes.Buffer
	pal := plainPalette()
	writeStepTable(&buf, showTestStepView(), &pal)
	checkGolden(t, "show_step_table.golden", buf.Bytes())
}

func TestGolden_ShowStepMarkdown(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, FormatView(&buf, showTestStepView(), "markdown"))
	checkGolden(t, "show_step_markdown.golden", buf.Bytes())
}

func TestWhatIfRows_UnknownWaitingIsAQuestionMarkWithItsReason(t *testing.T) {
	var buf bytes.Buffer
	pal := plainPalette()
	pal.writeWhatIf(&buf, []analyze.WhatIf{{CutPct: 15, RunnerHoursPerWeek: 1}}, "the default branch could not be read")

	assert.Contains(t, buf.String(), "  15%              1                        ?")
	assert.Contains(t, buf.String(), "Waiting is not known: the default branch could not be read.")
}
