package output

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vertti/ci-snitch/internal/analyze"
	"github.com/vertti/ci-snitch/internal/diag"
)

// ShowFormats are the formats FormatWorkflowView accepts.
var ShowFormats = []string{formatTable, formatJSON, formatMarkdown}

// FormatWorkflowView writes v in format, one of ShowFormats.
func FormatWorkflowView(w io.Writer, v *analyze.WorkflowView, format string) error {
	out := &stickyErrWriter{w: w}
	switch format {
	case formatTable:
		p := paletteFor(w)
		writeWorkflowTable(out, v, &p)
	case formatMarkdown:
		writeWorkflowMD(out, v)
	case formatJSON:
		view := *v
		if view.Diagnostics == nil {
			view.Diagnostics = []diag.Diagnostic{}
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(&view); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown format %q (supported: %s)", format, strings.Join(ShowFormats, ", "))
	}
	return out.Err()
}

func writeWorkflowTable(w io.Writer, v *analyze.WorkflowView, p *palette) {
	if notice := partialDataNotice(&v.Meta); notice != "" {
		_, _ = fmt.Fprintf(w, "%s%sPARTIAL DATA:%s %s\n\n", p.bold, p.yellow, p.reset, notice)
	}
	_, _ = fmt.Fprintf(w, "%s%s%s  %s%s%s\n\n", p.bold, v.Workflow, p.reset, p.dim, workflowScope(v, ""), p.reset)
	if r := v.TypicalRun; r != nil {
		_, _ = fmt.Fprintf(w, "%s── Typical run: %s ──%s\n", p.dim, typicalRunNote(r), p.reset)
		for _, line := range waterfallLines(r) {
			_, _ = fmt.Fprintf(w, "  %s\n", line)
		}
		_, _ = fmt.Fprintln(w)
	}
	if v.Jobs != nil {
		p.writeOverview(w, jobsOnly(v.Jobs))
	}
	_, _ = fmt.Fprintf(w, "%s── Weekly ──%s\n", p.dim, p.reset)
	rows := [][]string{{"WEEK OF", "RUNS", "TYPICAL", "SLOW", "RUNNER H"}}
	for i := range v.Weeks {
		rows = append(rows, weekCells(&v.Weeks[i]))
	}
	widths := make([]int, len(rows[0]))
	for _, cells := range rows {
		for i, cell := range cells {
			widths[i] = max(widths[i], utf8.RuneCountInString(cell))
		}
	}
	for r, cells := range rows {
		color, reset := "", ""
		if r == 0 {
			color, reset = p.dim, p.reset
		}
		_, _ = fmt.Fprintf(w, "  %s%-*s", color, widths[0], cells[0])
		for i := 1; i < len(cells); i++ {
			_, _ = fmt.Fprintf(w, "  %*s", widths[i], cells[i])
		}
		_, _ = fmt.Fprintf(w, "%s\n", reset)
	}
}

func writeWorkflowMD(w io.Writer, v *analyze.WorkflowView) {
	_, _ = fmt.Fprintf(w, "# %s\n\n%s.\n\n", v.Workflow, workflowScope(v, "`"))
	if notice := partialDataNotice(&v.Meta); notice != "" {
		_, _ = fmt.Fprintf(w, "> **Partial data:** %s\n\n", notice)
	}
	if r := v.TypicalRun; r != nil {
		_, _ = fmt.Fprintf(w, "## Typical run\n\n%s.\n\n```text\n", typicalRunNote(r))
		for _, line := range waterfallLines(r) {
			_, _ = fmt.Fprintln(w, line)
		}
		_, _ = fmt.Fprint(w, "```\n\n")
	}
	if v.Jobs != nil {
		writeOverviewMD(w, jobsOnly(v.Jobs), "Job", false)
	}
	_, _ = fmt.Fprint(w, "## Weekly\n\n| Week of | Runs | Typical | Slow | Runner h |\n|---------|------|---------|------|----------|\n")
	for i := range v.Weeks {
		_, _ = fmt.Fprintf(w, "| %s |\n", strings.Join(weekCells(&v.Weeks[i]), " | "))
	}
}

// workflowScope says which file the workflow is, quoted by quote, and which
// runs were read.
func workflowScope(v *analyze.WorkflowView, quote string) string {
	return fmt.Sprintf("%s%s%s, %s from %s to %s", quote, v.Path, quote, plural(v.Meta.TotalRuns, "run"),
		v.Meta.TimeRange[0].Format("2006-01-02"), v.Meta.TimeRange[1].Format("2006-01-02"))
}

func typicalRunNote(r *analyze.Waterfall) string {
	return fmt.Sprintf("%s, run %d on %s, %s", fmtDur(r.WallClock), r.RunID, r.HeadBranch, r.CreatedAt.Format("2006-01-02"))
}

// jobsOnly drops the workflow from the rows: they are all its job groups.
func jobsOnly(o *analyze.Overview) *analyze.Overview {
	jobs := *o
	jobs.Rows = make([]analyze.OverviewRow, len(o.Rows))
	for i, r := range o.Rows {
		r.Workflow = ""
		jobs.Rows[i] = r
	}
	return &jobs
}

func weekCells(wk *analyze.WeekRow) []string {
	label := wk.Start.Format("2006-01-02")
	if span := wk.End.Sub(wk.Start); span < 7*24*time.Hour {
		label += fmt.Sprintf(" (%s)", fmtSpan(span))
	}
	return []string{label, strconv.Itoa(wk.Runs), fmtDur(wk.Typical), fmtDur(wk.Slow), fmtNumber(wk.RunnerHours)}
}

// fmtSpan words a span of under a week in whole days and hours.
func fmtSpan(d time.Duration) string {
	days, hours := int(d/(24*time.Hour)), int(d%(24*time.Hour)/time.Hour)
	switch {
	case days > 0 && hours > 0:
		return fmt.Sprintf("%dd%dh", days, hours)
	case days > 0:
		return fmt.Sprintf("%dd", days)
	case hours > 0:
		return fmt.Sprintf("%dh", hours)
	}
	return "under 1h"
}

const waterfallWidth = 40

// waterfallLines draws each job as a bar from its start to its end, on a
// scale where the run's wall-clock is waterfallWidth characters.
func waterfallLines(r *analyze.Waterfall) []string {
	nameWidth, startWidth, tookWidth := len("JOB"), len("START"), len("TOOK")
	for _, j := range r.Jobs {
		nameWidth = max(nameWidth, utf8.RuneCountInString(j.Name))
		startWidth = max(startWidth, len(fmtDur(j.Start)))
		tookWidth = max(tookWidth, len(fmtDur(j.Duration)))
	}
	scale := float64(waterfallWidth) / float64(r.WallClock)
	lines := []string{fmt.Sprintf("%-*s  %*s  %*s", nameWidth, "JOB", startWidth, "START", tookWidth, "TOOK")}
	for _, j := range r.Jobs {
		from := max(0, int(float64(j.Start)*scale))
		to := max(from+1, int(math.Ceil(float64(j.Start+j.Duration)*scale)))
		lines = append(lines, fmt.Sprintf("%-*s  %*s  %*s  %s%s", nameWidth, j.Name, startWidth, fmtDur(j.Start), tookWidth, fmtDur(j.Duration),
			strings.Repeat(" ", from), strings.Repeat("█", to-from)))
	}
	return lines
}
