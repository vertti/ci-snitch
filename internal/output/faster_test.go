package output

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/analyze"
)

var fasterEnd = time.Date(2026, 6, 30, 12, 0, 0, 0, time.UTC)

func shift(job, category, direction string, daysBeforeEnd int, before, after time.Duration, runsAfter int) analyze.Finding {
	return analyze.Finding{
		Type: analyze.TypeChangepoint, Severity: analyze.SeverityCritical,
		Detail: analyze.ChangePointDetail{
			WorkflowName: "CI", JobName: job, Category: category, Direction: direction,
			BeforeMean: dur(before), AfterMean: dur(after), PriorLevel: dur(before), CurrentLevel: dur(after),
			PctChange: float64(after-before) / float64(before) * 100, PostChangeRuns: runsAfter,
			Persistence: analyze.PersistencePersistent, CommitSHA: "ccddeeff00112233",
			Date: fasterEnd.AddDate(0, 0, -daysBeforeEnd),
		},
	}
}

func renderAll(t *testing.T, result *analyze.AnalysisResult, verbose bool) map[string]string {
	t.Helper()
	pal := plainPalette()
	out := make(map[string]string)
	for name, formatter := range map[string]Formatter{
		"table": TableFormatter{pal: &pal, Verbose: verbose}, "markdown": MarkdownFormatter{Verbose: verbose},
		"llm": LLMFormatter{RawOutputPath: filepath.Join(t.TempDir(), "raw.json")},
	} {
		var buf bytes.Buffer
		require.NoError(t, formatter.Format(&buf, result), name)
		out[name] = buf.String()
	}
	return out
}

func fasterResult() *analyze.AnalysisResult {
	return &analyze.AnalysisResult{
		Meta: analyze.ResultMeta{TotalRuns: 100, TimeRange: [2]time.Time{fasterEnd.AddDate(0, 0, -30), fasterEnd}},
		Findings: []analyze.Finding{
			shift("fixed-yesterday", analyze.CategorySpeedup, analyze.DirectionSpeedup, 2, 10*time.Minute, 4*time.Minute, 20),
			shift("fixed-long-ago", analyze.CategorySpeedup, analyze.DirectionSpeedup, 10, 10*time.Minute, 4*time.Minute, 70),
			shift("went-back", analyze.CategoryReverted, analyze.DirectionSlowdown, 5, 4*time.Minute, 8*time.Minute, 30),
			shift("got-slower", analyze.CategoryRegression, analyze.DirectionSlowdown, 3, 4*time.Minute, 8*time.Minute, 30),
		},
	}
}

func TestFormats_ASpeedupFromTheLastWeekIsListedWithWhatItSaves(t *testing.T) {
	for name, out := range renderAll(t, fasterResult(), false) {
		assert.Contains(t, out, "Faster", name)
		assert.Contains(t, out, "fixed-yesterday", name)
		assert.Contains(t, out, "7 runner hours per week", name, "6 min saved on 20 runs over two days is 70 runs a week")
		assert.NotContains(t, out, "fixed-long-ago", name)
		assert.Contains(t, out, "got-slower", name)
	}
}

func TestFormats_AReversedShiftIsNotPrintedEvenVerbose(t *testing.T) {
	for name, out := range renderAll(t, fasterResult(), true) {
		assert.NotContains(t, out, "went-back", name)
	}
}

func TestFormats_FiveSpeedupsAtMostTheLargestSavingFirst(t *testing.T) {
	result := fasterResult()
	result.Findings = nil
	for i, job := range []string{"a", "b", "c", "d", "e", "f"} {
		result.Findings = append(result.Findings,
			shift("speedup-"+job, analyze.CategorySpeedup, analyze.DirectionSpeedup, 1, 10*time.Minute, 9*time.Minute, 10+i))
	}

	for name, out := range renderAll(t, result, false) {
		assert.NotContains(t, out, "speedup-a", name)
		assert.Less(t, strings.Index(out, "speedup-f"), strings.Index(out, "speedup-b"), name)
	}
}

func TestFormats_ASpeedupLineGivesTheChangeBetweenTheLevelsItPrints(t *testing.T) {
	result := fasterResult()
	d, _ := result.Findings[0].Detail.(analyze.ChangePointDetail)
	d.BeforeMean, d.PctChange, d.CurrentLevel = dur(20*time.Minute), -80, dur(7*time.Minute)
	result.Findings[0].Detail = d

	for name, out := range renderAll(t, result, false) {
		assert.Contains(t, out, "-30% (10m -> 7m)", name)
	}
}

func TestFormats_AMinorSpeedupIsNotPrintedEvenVerbose(t *testing.T) {
	result := fasterResult()
	result.Findings = append(result.Findings,
		shift("a-bit-faster", analyze.CategoryMinor, analyze.DirectionSpeedup, 2, 10*time.Minute, 595*time.Second, 40))

	for name, out := range renderAll(t, result, true) {
		assert.NotContains(t, out, "a-bit-faster", name)
	}
}
