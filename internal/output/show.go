package output

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vertti/ci-snitch/internal/analyze"
	"github.com/vertti/ci-snitch/internal/diag"
)

// ShowFormats are the formats FormatView accepts.
var ShowFormats = []string{formatTable, formatJSON, formatMarkdown}

// FormatView writes v in format, one of ShowFormats.
func FormatView(w io.Writer, v analyze.View, format string) error {
	if !slices.Contains(ShowFormats, format) {
		return fmt.Errorf("unknown format %q (supported: %s)", format, strings.Join(ShowFormats, ", "))
	}
	out := &stickyErrWriter{w: w}
	p := paletteFor(w)
	switch v := v.(type) {
	case *analyze.WorkflowView:
		switch format {
		case formatTable:
			writeWorkflowTable(out, v, &p)
		case formatMarkdown:
			writeWorkflowMD(out, v)
		default:
			view := *v
			view.Diagnostics = nonNil(view.Diagnostics)
			return encodeJSON(out, &view)
		}
	case *analyze.StepView:
		switch format {
		case formatTable:
			writeStepTable(out, v, &p)
		case formatMarkdown:
			writeStepMD(out, v)
		default:
			view := *v
			view.Diagnostics = nonNil(view.Diagnostics)
			return encodeJSON(out, &view)
		}
	case *analyze.JobView:
		switch format {
		case formatTable:
			writeJobTable(out, v, &p)
		case formatMarkdown:
			writeJobMD(out, v)
		default:
			view := *v
			view.Diagnostics = nonNil(view.Diagnostics)
			return encodeJSON(out, &view)
		}
	}
	return out.Err()
}

func nonNil(diags []diag.Diagnostic) []diag.Diagnostic {
	if diags == nil {
		return []diag.Diagnostic{}
	}
	return diags
}

func encodeJSON(w *stickyErrWriter, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	return w.Err()
}

func writeWorkflowTable(w io.Writer, v *analyze.WorkflowView, p *palette) {
	if notice := partialDataNotice(&v.Meta); notice != "" {
		_, _ = fmt.Fprintf(w, "%s%sPARTIAL DATA:%s %s\n\n", p.bold, p.yellow, p.reset, notice)
	}
	_, _ = fmt.Fprintf(w, "%s%s%s  %s%s%s\n\n", p.bold, v.Workflow, p.reset, p.dim, viewScope(v.Path, &v.Meta), p.reset)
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
	p.writeRows(w, weekRows(v.Weeks))
	p.writeWhatIf(w, v.WhatIf, v.WaitingUnavailable)
	p.writeLinks(w, v.Links, v.Meta.Repo)
}

func writeWorkflowMD(w io.Writer, v *analyze.WorkflowView) {
	_, _ = fmt.Fprintf(w, "# %s\n\n%s.\n\n", v.Workflow, viewScope("`"+v.Path+"`", &v.Meta))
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
	_, _ = fmt.Fprint(w, "## Weekly\n\n")
	writeRowsMD(w, weekRows(v.Weeks))
	writeWhatIfMD(w, v.WhatIf, v.WaitingUnavailable)
	writeLinksMD(w, v.Links, v.Meta.Repo)
}

func writeJobTable(w io.Writer, v *analyze.JobView, p *palette) {
	if notice := partialDataNotice(&v.Meta); notice != "" {
		_, _ = fmt.Fprintf(w, "%s%sPARTIAL DATA:%s %s\n\n", p.bold, p.yellow, p.reset, notice)
	}
	_, _ = fmt.Fprintf(w, "%s%s%s  %s%s%s\n\n", p.bold, v.Job, p.reset, p.dim, viewScope("job of "+v.Workflow, &v.Meta), p.reset)
	if len(v.Shards) > 1 {
		_, _ = fmt.Fprintf(w, "%s── Shards ──%s\n", p.dim, p.reset)
		p.writeRows(w, shardRows(v.Shards))
		_, _ = fmt.Fprintln(w)
	}
	if len(v.Steps) > 0 {
		_, _ = fmt.Fprintf(w, "%s── Steps, over every shard of successful runs ──%s\n", p.dim, p.reset)
		p.writeRows(w, stepRows(v.Steps))
		_, _ = fmt.Fprintln(w)
	}
	_, _ = fmt.Fprintf(w, "%s── Weekly ──%s\n", p.dim, p.reset)
	p.writeRows(w, weekRows(v.Weeks))
	p.writeWhatIf(w, v.WhatIf, v.WaitingUnavailable)
	p.writeLinks(w, v.Links, v.Meta.Repo)
}

func writeJobMD(w io.Writer, v *analyze.JobView) {
	_, _ = fmt.Fprintf(w, "# %s\n\n%s.\n\n", v.Job, viewScope("Job of "+v.Workflow, &v.Meta))
	if notice := partialDataNotice(&v.Meta); notice != "" {
		_, _ = fmt.Fprintf(w, "> **Partial data:** %s\n\n", notice)
	}
	if len(v.Shards) > 1 {
		_, _ = fmt.Fprint(w, "## Shards\n\n")
		writeRowsMD(w, shardRows(v.Shards))
		_, _ = fmt.Fprintln(w)
	}
	if len(v.Steps) > 0 {
		_, _ = fmt.Fprint(w, "## Steps\n\nOver every shard of successful runs.\n\n")
		writeRowsMD(w, stepRows(v.Steps))
		_, _ = fmt.Fprintln(w)
	}
	_, _ = fmt.Fprint(w, "## Weekly\n\n")
	writeRowsMD(w, weekRows(v.Weeks))
	writeWhatIfMD(w, v.WhatIf, v.WaitingUnavailable)
	writeLinksMD(w, v.Links, v.Meta.Repo)
}

func writeStepTable(w io.Writer, v *analyze.StepView, p *palette) {
	if notice := partialDataNotice(&v.Meta); notice != "" {
		_, _ = fmt.Fprintf(w, "%s%sPARTIAL DATA:%s %s\n\n", p.bold, p.yellow, p.reset, notice)
	}
	_, _ = fmt.Fprintf(w, "%s%s%s  %s%s%s\n\n", p.bold, v.Step, p.reset, p.dim, viewScope(stepSubject("step", v), &v.Meta), p.reset)
	_, _ = fmt.Fprintf(w, "%s── Jobs it runs in, timed in successful runs ──%s\n", p.dim, p.reset)
	p.writeRows(w, stepJobRows(v))
	p.writeWhatIf(w, v.WhatIf, v.WaitingUnavailable)
	p.writeLinks(w, v.Links, v.Meta.Repo)
}

func writeStepMD(w io.Writer, v *analyze.StepView) {
	_, _ = fmt.Fprintf(w, "# %s\n\n%s.\n\n", v.Step, viewScope(stepSubject("Step", v), &v.Meta))
	if notice := partialDataNotice(&v.Meta); notice != "" {
		_, _ = fmt.Fprintf(w, "> **Partial data:** %s\n\n", notice)
	}
	_, _ = fmt.Fprint(w, "## Jobs it runs in\n\nTimed in successful runs.\n\n")
	writeRowsMD(w, stepJobRows(v))
	writeWhatIfMD(w, v.WhatIf, v.WaitingUnavailable)
	writeLinksMD(w, v.Links, v.Meta.Repo)
}

func stepSubject(noun string, v *analyze.StepView) string {
	return noun + " in " + plural(len(v.Jobs), "job")
}

func stepJobRows(v *analyze.StepView) [][]string {
	rows := [][]string{append(timedHeader("Job", "Over twice typical"), "Runner h/week")}
	cells := func(label string, r *analyze.StepJobRow) []string {
		return []string{label, strconv.Itoa(r.Runs), fmtDur(r.Typical), fmtDur(r.Slow),
			fmt.Sprintf("%.0f%%", r.PctOverTwiceTypical), fmtNumber(r.RunnerHoursPerWeek)}
	}
	for i := range v.Jobs {
		rows = append(rows, cells(jobLabel(v.Jobs[i].Workflow, v.Jobs[i].Job), &v.Jobs[i]))
	}
	if len(v.Jobs) > 1 {
		rows = append(rows, cells("all jobs", &v.Total))
	}
	return rows
}

const whatIfNote = "Runner hours scale with the cut. Waiting counts only the pull-request pushes whose last run it ran in, up to that run's lead over the next workflow to end."

func (p *palette) writeWhatIf(w io.Writer, rows []analyze.WhatIf, unavailable string) {
	if len(rows) == 0 {
		return
	}
	_, _ = fmt.Fprintf(w, "\n%s── What a cut would save ──%s\n", p.dim, p.reset)
	p.writeRows(w, whatIfRows(rows))
	_, _ = fmt.Fprintf(w, "  %s%s%s\n", p.dim, whatIfNoteFor(unavailable), p.reset)
}

func writeWhatIfMD(w io.Writer, rows []analyze.WhatIf, unavailable string) {
	if len(rows) == 0 {
		return
	}
	_, _ = fmt.Fprint(w, "\n## What a cut would save\n\n"+whatIfNoteFor(unavailable)+"\n\n")
	writeRowsMD(w, whatIfRows(rows))
}

// whatIfNoteFor explains the what-if rows, and why waiting is unknown when
// it is.
func whatIfNoteFor(unavailable string) string {
	if unavailable == "" {
		return whatIfNote
	}
	return "Runner hours scale with the cut. Waiting is not known: " + unavailable + "."
}

func whatIfRows(rows []analyze.WhatIf) [][]string {
	out := [][]string{{"Cut", "Runner h/week", "Waiting h/week, at most"}}
	for _, r := range rows {
		waiting := "?"
		if r.WaitingHoursPerWeek != nil {
			waiting = fmtNumber(*r.WaitingHoursPerWeek)
		}
		out = append(out, []string{fmt.Sprintf("%d%%", r.CutPct), fmtNumber(r.RunnerHoursPerWeek), waiting})
	}
	return out
}

func (p *palette) writeLinks(w io.Writer, links []analyze.RunLink, repo string) {
	if len(links) == 0 {
		return
	}
	_, _ = fmt.Fprintf(w, "\n%s── Runs to look at ──%s\n", p.dim, p.reset)
	rows := make([][]string, 0, len(links))
	for _, l := range links {
		rows = append(rows, []string{l.Label, fmtDur(l.Took), l.CreatedAt.Format("2006-01-02"), runURL(repo, &l)})
	}
	widths := make([]int, 3)
	for _, cells := range rows {
		for i := range widths {
			widths[i] = max(widths[i], utf8.RuneCountInString(cells[i]))
		}
	}
	for _, cells := range rows {
		_, _ = fmt.Fprintf(w, "  %-*s  %*s  %s  %s\n", widths[0], cells[0], widths[1], cells[1], cells[2], cells[3])
	}
}

func writeLinksMD(w io.Writer, links []analyze.RunLink, repo string) {
	if len(links) == 0 {
		return
	}
	_, _ = fmt.Fprint(w, "\n## Runs to look at\n\n")
	for _, l := range links {
		_, _ = fmt.Fprintf(w, "- [%s, %s](%s), %s\n", l.Label, fmtDur(l.Took), runURL(repo, &l), l.CreatedAt.Format("2006-01-02"))
	}
}

// runURL is the page of a link's job, or of its run when it has no job.
func runURL(repo string, l *analyze.RunLink) string {
	url := fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, l.RunID)
	if l.JobID != 0 {
		url += fmt.Sprintf("/job/%d", l.JobID)
	}
	return url
}

// viewScope says what a view is, and which runs it was drawn from.
func viewScope(subject string, meta *analyze.ResultMeta) string {
	return fmt.Sprintf("%s, %s from %s to %s", subject, plural(meta.TotalRuns, "run"),
		meta.TimeRange[0].Format("2006-01-02"), meta.TimeRange[1].Format("2006-01-02"))
}

// writeRows prints a header and rows in aligned columns: the first left,
// the rest right.
func (p *palette) writeRows(w io.Writer, rows [][]string) {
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
			cells = upper(cells)
		}
		_, _ = fmt.Fprintf(w, "  %s%-*s", color, widths[0], cells[0])
		for i := 1; i < len(cells); i++ {
			_, _ = fmt.Fprintf(w, "  %*s", widths[i], cells[i])
		}
		_, _ = fmt.Fprintf(w, "%s\n", reset)
	}
}

func upper(cells []string) []string {
	out := make([]string, len(cells))
	for i, cell := range cells {
		out[i] = strings.ToUpper(cell)
	}
	return out
}

// writeRowsMD prints a header and rows as a markdown table.
func writeRowsMD(w io.Writer, rows [][]string) {
	for r, cells := range rows {
		escaped := make([]string, len(cells))
		for i, cell := range cells {
			escaped[i] = escMD(cell)
		}
		_, _ = fmt.Fprintf(w, "| %s |\n", strings.Join(escaped, " | "))
		if r == 0 {
			rules := make([]string, len(cells))
			for i, cell := range cells {
				rules[i] = strings.Repeat("-", len(cell))
			}
			_, _ = fmt.Fprintf(w, "| %s |\n", strings.Join(rules, " | "))
		}
	}
}

// timedHeader heads a table of rows that are each counted and timed.
func timedHeader(name, last string) []string {
	return []string{name, "Runs", "Typical", "Slow", last}
}

func weekRows(weeks []analyze.WeekRow) [][]string {
	rows := [][]string{timedHeader("Week of", "Runner h")}
	for i := range weeks {
		rows = append(rows, weekCells(&weeks[i]))
	}
	return rows
}

func shardRows(shards []analyze.ShardRow) [][]string {
	rows := [][]string{timedHeader("Shard", "Runner h/week")}
	for _, s := range shards {
		rows = append(rows, []string{s.Name, strconv.Itoa(s.Runs), fmtDur(s.Typical), fmtDur(s.Slow), fmtNumber(s.RunnerHoursPerWeek)})
	}
	return rows
}

func stepRows(steps []analyze.StepRow) [][]string {
	rows := [][]string{timedHeader("Step", "Share")}
	for _, s := range steps {
		rows = append(rows, []string{s.Name, strconv.Itoa(s.Runs), fmtDur(s.Typical), fmtDur(s.Slow), fmt.Sprintf("%.0f%%", s.PctOfJobTime)})
	}
	return rows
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
