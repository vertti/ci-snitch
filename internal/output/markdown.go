package output

import (
	"fmt"
	"io"
	"time"

	"github.com/vertti/ci-snitch/internal/analyze"
)

// MarkdownFormatter outputs results as a markdown report.
type MarkdownFormatter struct {
	Verbose bool
}

// Format implements Formatter.
func (m MarkdownFormatter) Format(w io.Writer, result *analyze.AnalysisResult) error {
	out := &stickyErrWriter{w: w}
	w = out
	_, _ = fmt.Fprintf(w, "# CI Performance Report\n\n")
	_, _ = fmt.Fprintf(w, "**%d runs** analyzed (%s to %s)\n\n",
		result.Meta.TotalRuns,
		result.Meta.TimeRange[0].Format("2006-01-02"),
		result.Meta.TimeRange[1].Format("2006-01-02"))
	if notice := partialDataNotice(&result.Meta); notice != "" {
		_, _ = fmt.Fprintf(w, "> **Partial data:** %s\n\n", notice)
	}

	g := groupByType(result.Findings, result.Meta.TimeRange[1])

	if result.Overview != nil && len(result.Shortlist) > 0 {
		writeShortlistMD(w, result.Shortlist, result.Overview.RunnerHoursPerWeek)
	}
	if result.Overview != nil {
		writeOverviewMD(w, result.Overview, "Workflow", false)
	}
	mdWriteSummaries(w, g.Summaries)
	mdWriteFaster(w, g.Speedups, result.Meta.TimeRange[1])
	mdWriteChangepoints(w, g.Changepoints, m.Verbose)
	mdWriteStepRegressions(w, g.StepRegressions)
	mdWriteFailures(w, g.Failures)
	mdWritePipelines(w, g.Pipelines)
	if len(result.StepTotals) > 0 {
		writeStepTotalsMD(w, result.StepTotals)
		_, _ = fmt.Fprintln(w)
	}
	mdWriteSteps(w, g.Steps, m.Verbose)

	return out.Err()
}

func mdWriteSummaries(w io.Writer, findings []analyze.Finding) {
	for _, f := range findings {
		d, ok := f.Detail.(analyze.SummaryDetail)
		if !ok {
			continue
		}
		if len(d.Jobs) == 0 {
			continue
		}
		_, _ = fmt.Fprintf(w, "### %s\n\n", d.Workflow)
		_, _ = fmt.Fprintln(w, "| Job | Runs | Median | P95 | Min | Max |")
		_, _ = fmt.Fprintln(w, "|-----|------|--------|-----|-----|-----|")
		for _, job := range d.Jobs {
			_, _ = fmt.Fprintf(w, "| %s | %d | %s | %s | %s | %s |\n",
				escMD(job.Name), job.Stats.TotalRuns,
				fmtDur(job.Stats.Median), fmtDur(job.Stats.P95),
				fmtDur(job.Stats.Min), fmtDur(job.Stats.Max))
		}
		_, _ = fmt.Fprintln(w)
	}
}

// mdWriteChangepoints lists the shifts that still stand, as the table does;
// what it leaves out (oscillating, minor, reverted) is counted.
func mdWriteFaster(w io.Writer, speedups []analyze.Finding, end time.Time) {
	if len(speedups) == 0 {
		return
	}
	_, _ = fmt.Fprintf(w, "## Faster in the last week (%d)\n", len(speedups))
	for _, f := range speedups {
		d, _ := f.Detail.(analyze.ChangePointDetail)
		_, _ = fmt.Fprintf(w, "- %s\n", fasterLine(&d, end))
	}
	_, _ = fmt.Fprintln(w)
}

func mdWriteChangepoints(w io.Writer, findings []analyze.Finding, verbose bool) {
	var notable, minor []analyze.Finding
	for _, f := range findings {
		d, _ := f.Detail.(analyze.ChangePointDetail)
		switch {
		case d.Category == analyze.CategoryOscillating:
		case f.Severity == analyze.SeverityInfo, d.Category == analyze.CategoryMinor:
			minor = append(minor, f)
		default:
			notable = append(notable, f)
		}
	}
	if verbose {
		notable = append(notable, minor...)
		minor = nil
	}

	if len(notable) > 0 {
		_, _ = fmt.Fprintf(w, "## Performance Changes (%d)\n", len(notable))
		for _, f := range notable {
			d, ok := f.Detail.(analyze.ChangePointDetail)
			if !ok {
				continue
			}
			mdWriteChangePointLine(w, &d)
		}
		_, _ = fmt.Fprintln(w)
	}
	if note := oscillatingNote(findings); note != "" {
		_, _ = fmt.Fprintf(w, "_%s._\n\n", note)
	}
	if len(minor) > 0 {
		plural := "s"
		if len(minor) == 1 {
			plural = ""
		}
		_, _ = fmt.Fprintf(w, "_%d minor change point%s hidden — use -v to include them._\n\n", len(minor), plural)
	}
}

func mdWriteChangePointLine(w io.Writer, d *analyze.ChangePointDetail) {
	span := ""
	if d.Slowdowns > 1 {
		span = fmt.Sprintf(", over %d slowdowns", d.Slowdowns)
	}
	at := fmt.Sprintf("at %#q", truncSHA(d.CommitSHA))
	if note := sinceNote(d); note != "" {
		at = note
	}
	_, _ = fmt.Fprintf(w, "- **▲ %+.0f%%** in `%s` %s — %s -> %s (%s, %d runs after%s)\n",
		d.PctChange, changePointLabel(d), at,
		fmtDur(d.BeforeMean), fmtDur(d.AfterMean),
		d.Persistence, d.PostChangeRuns, span)
}

func mdWriteStepRegressions(w io.Writer, findings []analyze.Finding) {
	if len(findings) == 0 {
		return
	}
	_, _ = fmt.Fprintf(w, "## Step Regressions (%d)\n", len(findings))
	for _, f := range findings {
		if d, ok := f.Detail.(analyze.ChangePointDetail); ok {
			mdWriteChangePointLine(w, &d)
		}
	}
	_, _ = fmt.Fprintln(w)
}

func mdWriteFailures(w io.Writer, findings []analyze.Finding) {
	if len(findings) == 0 {
		return
	}
	_, _ = fmt.Fprintf(w, "## Failure Rates (%d)\n", len(findings))
	_, _ = fmt.Fprintln(w, "| Workflow | Rate | Failures | Kind | Trend |")
	_, _ = fmt.Fprintln(w, "|----------|------|----------|------|-------|")
	for _, f := range findings {
		d, ok := f.Detail.(analyze.FailureDetail)
		if !ok {
			continue
		}
		_, _ = fmt.Fprintf(w, "| %s | %.0f%% | %d/%d | %s | %s |\n",
			escMD(d.Workflow), d.FailureRate*100, d.FailureCount, d.TotalRuns, d.FailureKind, d.Trend)
	}
	_, _ = fmt.Fprintln(w)
}

func mdWritePipelines(w io.Writer, findings []analyze.Finding) {
	if len(findings) == 0 {
		return
	}
	_, _ = fmt.Fprintln(w, "## Pipeline Structure")
	for _, f := range findings {
		d, ok := f.Detail.(analyze.PipelineDetail)
		if !ok {
			continue
		}
		_, _ = fmt.Fprintf(w, "**%s** — %.0f%% parallel, wall-clock %s, total job time %s\n\n",
			escMD(d.Workflow), d.Parallelism*100, fmtDur(d.MedianWallClock), fmtDur(d.MedianJobSum))
		for _, st := range d.Stages {
			marker := ""
			if st.Name == d.CriticalPath {
				marker = " ← critical path"
			}
			_, _ = fmt.Fprintf(w, "- %s: %s (%.0f%%)%s\n",
				escMD(st.Name), fmtDur(st.Duration), st.PctOfPipeline, marker)
		}
		_, _ = fmt.Fprintln(w)
	}
}

func mdWriteSteps(w io.Writer, findings []analyze.Finding, verbose bool) {
	if len(findings) == 0 {
		return
	}
	shown := len(findings)
	if !verbose {
		shown = min(5, shown)
	}
	_, _ = fmt.Fprintln(w, "## Step-Level Timing")
	for _, f := range findings[:shown] {
		d, ok := f.Detail.(analyze.StepTimingDetail)
		if !ok {
			continue
		}
		_, _ = fmt.Fprintf(w, "### %s / %s\n", escMD(d.WorkflowName), escMD(d.JobName))
		_, _ = fmt.Fprintln(w, "| Step | Median | P95 | % of job |")
		_, _ = fmt.Fprintln(w, "|------|--------|-----|----------|")
		for _, st := range d.Steps {
			_, _ = fmt.Fprintf(w, "| %s | %s | %s | %.0f%% |\n",
				escMD(st.Name), fmtDur(st.Median), fmtDur(st.P95), st.PctOfJob)
		}
		_, _ = fmt.Fprintln(w)
	}
	if hidden := len(findings) - shown; hidden > 0 {
		_, _ = fmt.Fprintf(w, "_%s hidden — use -v to include them._\n\n", moreJobs(hidden))
	}
}
