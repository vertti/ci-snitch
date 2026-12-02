package output

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/vertti/ci-snitch/internal/analyze"
)

func shortlistOutputResult() *analyze.AnalysisResult {
	result := fasterResult()
	result.Overview = &analyze.Overview{Weeks: 4, RunnerHoursPerWeek: 100, Rows: []analyze.OverviewRow{{Workflow: "CI", RunnerHoursPerWeek: 100, PctOfJobTime: 100}}}
	result.Shortlist = []analyze.ShortlistRow{
		{Kind: analyze.ShortlistLastToFinish, Workflow: "CI", RunnerHoursPerWeek: 55.5, WaitingHoursPerWeek: 2.4},
		{Kind: analyze.ShortlistStep, Step: "Run tests", RunnerHoursPerWeek: 22.1, SlowerSince: &analyze.Slower{
			Date: time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC), CommitSHA: "aabbccdd11223344", CommitBranch: "main", Gained: dur(time.Minute),
		}},
		{Kind: analyze.ShortlistCancelledRuns, RunnerHoursPerWeek: 10.2},
		{Kind: analyze.ShortlistFailedRuns, Workflow: "Deploy", RunnerHoursPerWeek: 4.8},
		{Kind: analyze.ShortlistRegression, Workflow: "CI", Job: "build", RunnerHoursPerWeek: 1.2},
		{Kind: analyze.ShortlistStep, Step: "Checkout", RunnerHoursPerWeek: 1.1},
	}
	return result
}

func TestFormats_PrintTheFirstFiveShortlistRowsFirst(t *testing.T) {
	for name, out := range renderAll(t, shortlistOutputResult(), false) {
		assert.Contains(t, out, "Shortlist", name)
		for _, want := range []string{
			"CI, last to finish on pushes", "55.5", "up to 2.4 waiting hours per week",
			"step Run tests", "22.1", "slower since 2026-06-20, first on main at aabbccdd",
			"cancelled runs", "10.2", "failed runs of Deploy", "4.8", "CI / build got slower", "1.2",
		} {
			assert.Contains(t, out, want, name)
		}
		assert.NotContains(t, out, "Checkout", name)
		assert.NotContains(t, out, "Triage", name)
		assert.NotContains(t, out, "Priority Findings", name)
		assert.Less(t, strings.Index(out, "Shortlist"), strings.Index(out, "Where the time goes"), name)
	}
}

func TestFormats_KeepTheBriefingsRegressionAndFailureDetail(t *testing.T) {
	out := renderAll(t, shortlistOutputResult(), false)["llm"]

	assert.Contains(t, out, "## Regressions and failures")
	assert.Contains(t, out, "[REGRESSION]")
}

func TestMarkdown_AShortlistNoteWithAPipeStaysInItsCell(t *testing.T) {
	result := shortlistOutputResult()
	result.Shortlist[1].SlowerSince.CommitBranch = "main|next"

	out := renderAll(t, result, false)["markdown"]

	assert.Contains(t, out, `first on main\|next at aabbccdd |`)
}
