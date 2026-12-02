package output

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/vertti/ci-snitch/internal/analyze"
)

// TableFormatter outputs results as a human-readable table.
type TableFormatter struct {
	Verbose bool
	// pal overrides palette derivation from the writer. Nil (the common
	// case) means derive per Format call: colored on a TTY, plain otherwise.
	pal *palette
}

// Format implements Formatter.
func (t TableFormatter) Format(w io.Writer, result *analyze.AnalysisResult) error {
	p := paletteFor(w)
	if t.pal != nil {
		p = *t.pal
	}
	out := &stickyErrWriter{w: w}
	w = out

	if notice := partialDataNotice(&result.Meta); notice != "" {
		_, _ = fmt.Fprintf(w, "%s%sPARTIAL DATA:%s %s\n\n", p.bold, p.yellow, p.reset, notice)
	}

	if len(result.Findings) == 0 && result.Overview == nil {
		_, _ = fmt.Fprintln(w, "No findings.")
		return out.Err()
	}

	g := groupByType(result.Findings, result.Meta.TimeRange[1])

	if len(g.Summaries) > 0 {
		p.writeTriageHeader(w, g.Summaries, g.Changepoints, g.Failures)
	}
	if result.Overview != nil {
		p.writeOverview(w, result.Overview)
	}
	p.writeJobRows(w, g.Summaries)

	if len(result.StepTotals) > 0 {
		p.writeStepTotals(w, result.StepTotals)
	}

	if len(g.Steps) > 0 {
		p.writeStepTable(w, g.Steps, t.Verbose)
	}

	if len(g.Pipelines) > 0 {
		p.writePipelineTable(w, g.Pipelines)
	}

	if len(g.Failures) > 0 {
		p.writeFailureTable(w, g.Failures)
	}

	if len(g.Speedups) > 0 {
		_, _ = fmt.Fprintf(w, "%s── Faster in the last week (%d) ──%s\n", p.dim, len(g.Speedups), p.reset)
		for _, f := range g.Speedups {
			d, _ := f.Detail.(analyze.ChangePointDetail)
			_, _ = fmt.Fprintf(w, "  %s▼%s %s\n", p.green, p.reset, fasterLine(&d, result.Meta.TimeRange[1]))
		}
		_, _ = fmt.Fprintln(w)
	}
	if len(g.Changepoints) > 0 {
		p.writeChangePointTable(w, g.Changepoints, t.Verbose)
	}

	if len(g.StepRegressions) > 0 {
		_, _ = fmt.Fprintf(w, "%s── Step Regressions (%d) ──%s\n", p.dim, len(g.StepRegressions), p.reset)
		p.writeChangePointRows(w, g.StepRegressions)
		_, _ = fmt.Fprintln(w)
	}

	// Meta
	_, _ = fmt.Fprintf(w, "\n%s%d runs analyzed%s (%s to %s)\n",
		p.dim, result.Meta.TotalRuns, p.reset,
		result.Meta.TimeRange[0].Format("2006-01-02"),
		result.Meta.TimeRange[1].Format("2006-01-02"))

	// Legend
	p.writeLegend(w, commitBranch(result.Findings))
	return out.Err()
}

func (p *palette) writeTriageHeader(w io.Writer, summaries, changepoints, failures []analyze.Finding) {
	_, _ = fmt.Fprintf(w, "%s── Triage ──%s\n", p.dim, p.reset)
	p.writeTriageTopCITime(w, summaries)
	p.writeTriageRegressions(w, changepoints)
	p.writeTriageFailing(w, failures)
	_, _ = fmt.Fprintln(w)
}

func (p *palette) writeTriageTopCITime(w io.Writer, summaries []analyze.Finding) {
	_, _ = fmt.Fprintf(w, "  %sTop CI time:%s  ", p.dim, p.reset)
	count := min(3, len(summaries))
	for i := range count {
		d, ok := summaries[i].Detail.(analyze.SummaryDetail)
		if !ok {
			continue
		}
		if i > 0 {
			_, _ = fmt.Fprint(w, "  ")
		}
		_, _ = fmt.Fprintf(w, "%s%s%s %s(%s)%s", p.bold, d.Workflow, p.reset, p.dim, fmtTotalTime(d.Stats.TotalTime), p.reset)
	}
	_, _ = fmt.Fprintln(w)
}

func (p *palette) writeTriageRegressions(w io.Writer, changepoints []analyze.Finding) {
	var regressions []analyze.ChangePointDetail
	for _, f := range changepoints {
		d, ok := f.Detail.(analyze.ChangePointDetail)
		if ok && isRegressionSlowdown(&d) {
			regressions = append(regressions, d)
		}
	}
	if len(regressions) == 0 {
		return
	}
	_, _ = fmt.Fprintf(w, "  %sRegressions:%s  ", p.dim, p.reset)
	shown := min(5, len(regressions))
	for i := range regressions[:shown] {
		if i > 0 {
			_, _ = fmt.Fprint(w, ", ")
		}
		_, _ = fmt.Fprintf(w, "%s%s %+.0f%%%s", p.red, regressions[i].JobName, regressions[i].PctChange, p.reset)
	}
	if len(regressions) > shown {
		_, _ = fmt.Fprintf(w, "%s, +%d more%s", p.dim, len(regressions)-shown, p.reset)
	}
	_, _ = fmt.Fprintln(w)
}

func (p *palette) writeTriageFailing(w io.Writer, failures []analyze.Finding) {
	if len(failures) == 0 {
		return
	}
	_, _ = fmt.Fprintf(w, "  %sFailing:%s  ", p.dim, p.reset)
	count := min(3, len(failures))
	for i := range count {
		d, ok := failures[i].Detail.(analyze.FailureDetail)
		if !ok {
			continue
		}
		if i > 0 {
			_, _ = fmt.Fprint(w, ", ")
		}
		_, _ = fmt.Fprintf(w, "%s%s%s %s(%.0f%%)%s", p.red, d.Workflow, p.reset, p.dim, d.FailureRate*100, p.reset)
	}
	_, _ = fmt.Fprintln(w)
}

// writeOverview prints where the job time goes: the largest rows, one line
// for the rest, and what ran in runs that did not succeed.
func (p *palette) writeOverview(w io.Writer, o *analyze.Overview) {
	_, _ = fmt.Fprintf(w, "%s── Where the time goes: %s runner hours per week ──%s\n", p.dim, fmtNumber(o.RunnerHoursPerWeek), p.reset)
	rows, rest := overviewShown(o)
	table := [][]string{{"", "RUNS/WEEK", "TYPICAL", "SLOW", "RUNNER H/WEEK", "SHARE"}}
	tags := []string{""}
	for i := range rows {
		table = append(table, []string{
			overviewLabel(&rows[i]), fmtNumber(rows[i].RunsPerWeek), fmtDur(rows[i].Typical), fmtDur(rows[i].Slow),
			fmtNumber(rows[i].RunnerHoursPerWeek), fmt.Sprintf("%.0f%%", rows[i].PctOfJobTime),
		})
		tag := ""
		if rows[i].Queue != nil {
			tag = p.fmtQueueTime(*rows[i].Queue)
		}
		tags = append(tags, tag)
	}
	if rest.Rows > 0 {
		table = append(table, []string{fmt.Sprintf("%d more", rest.Rows), "", "", "", fmtNumber(rest.RunnerHoursPerWeek), fmt.Sprintf("%.0f%%", rest.PctOfJobTime)})
		tags = append(tags, "")
	}

	widths := make([]int, len(table[0]))
	for _, cells := range table {
		for i, cell := range cells {
			widths[i] = max(widths[i], utf8.RuneCountInString(cell))
		}
	}
	for r, cells := range table {
		color, reset := "", ""
		if r == 0 {
			color, reset = p.dim, p.reset
		}
		_, _ = fmt.Fprintf(w, "  %s%-*s", color, widths[0], cells[0])
		for i := 1; i < len(cells); i++ {
			_, _ = fmt.Fprintf(w, "  %*s", widths[i], cells[i])
		}
		_, _ = fmt.Fprintf(w, "%s%s\n", reset, tags[r])
	}
	if lost := overviewLost(o); lost != "" {
		_, _ = fmt.Fprintf(w, "  %s%s.%s\n", p.dim, lost, p.reset)
	}
	_, _ = fmt.Fprintln(w)
}

// writeJobRows prints the jobs of each workflow that has more than one.
func (p *palette) writeJobRows(w io.Writer, findings []analyze.Finding) {
	for _, f := range findings {
		d, ok := f.Detail.(analyze.SummaryDetail)
		// Workflows with ≤2 runs: don't expand job tree (stats are meaningless)
		if !ok || len(d.Jobs) < 2 || d.Stats.TotalRuns <= 2 {
			continue
		}
		_, _ = fmt.Fprintf(w, "%s%s%s\n", p.bold, d.Workflow, p.reset)
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for j, job := range d.Jobs {
			prefix := "  |-"
			if j == len(d.Jobs)-1 {
				prefix = "  `-"
			}
			_, _ = fmt.Fprintf(tw, "%s%s%s %s\t%d runs\tmedian %s\tp95 %s\tmin %s\tmax %s\n",
				p.dim, prefix, p.reset, job.Name,
				job.Stats.TotalRuns,
				fmtDur(job.Stats.Median), fmtDur(job.Stats.P95),
				fmtDur(job.Stats.Min), fmtDur(job.Stats.Max))
		}
		_ = tw.Flush()
		_, _ = fmt.Fprintln(w)
	}
}

func (p *palette) fmtQueueTime(q analyze.QueueStats) string {
	if !notableQueue(&q) {
		return ""
	}
	return fmt.Sprintf(" %s[queue %s, p95 %s]%s", p.yellow, fmtDur(q.Median), fmtDur(q.P95), p.reset)
}

func (p *palette) writeStepTotals(w io.Writer, totals []analyze.StepTotal) {
	_, _ = fmt.Fprintf(w, "%s── Step Totals (all workflows, jobs and conclusions) ──%s\n", p.dim, p.reset)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for i := range totals {
		_, _ = fmt.Fprintf(tw, "  %s\t%s\t%.1f%%\t%s\n",
			totals[i].Name, fmtDur(totals[i].Total), totals[i].PctOfJobTime, stepSpread(&totals[i]))
	}
	_ = tw.Flush()
	_, _ = fmt.Fprintln(w)
}

func (p *palette) writeStepTable(w io.Writer, findings []analyze.Finding, verbose bool) {
	shown := len(findings)
	if !verbose {
		shown = min(5, shown)
	}
	_, _ = fmt.Fprintf(w, "%s── Step Breakdown (top %d jobs) ──%s\n", p.dim, shown, p.reset)

	for _, f := range findings[:shown] {
		d, ok := f.Detail.(analyze.StepTimingDetail)
		if !ok {
			continue
		}

		_, _ = fmt.Fprintf(w, "  %s%s%s %s/ %s%s\n",
			p.bold, d.WorkflowName, p.reset, p.dim, d.JobName, p.reset)

		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, st := range d.Steps {
			_, _ = fmt.Fprintf(tw, "    %s\tmedian %s\tp95 %s\t%s%.0f%% of job%s\n",
				st.Name,
				fmtDur(st.Median), fmtDur(st.P95),
				p.dim, st.PctOfJob, p.reset)
		}
		_ = tw.Flush()
	}
	if len(findings) > shown {
		_, _ = fmt.Fprintf(w, "  %s(%s hidden, use -v to show)%s\n", p.dim, moreJobs(len(findings)-shown), p.reset)
	}
	_, _ = fmt.Fprintln(w)
}

func (p *palette) writePipelineTable(w io.Writer, findings []analyze.Finding) {
	_, _ = fmt.Fprintf(w, "%s── Pipeline Structure ──%s\n", p.dim, p.reset)

	for _, f := range findings {
		d, ok := f.Detail.(analyze.PipelineDetail)
		if !ok {
			continue
		}

		_, _ = fmt.Fprintf(w, "  %s%s%s  %s%.0f%% parallel%s, wall-clock %s%s%s, total job time %s%s%s\n",
			p.bold, d.Workflow, p.reset,
			p.cyan, d.Parallelism*100, p.reset,
			p.cyan, fmtDur(d.MedianWallClock), p.reset,
			p.dim, fmtDur(d.MedianJobSum), p.reset)

		for i, stage := range d.Stages {
			prefix := "  |-"
			if i == len(d.Stages)-1 {
				prefix = "  `-"
			}
			arrow := ""
			if stage.Sequential {
				arrow = " " + p.yellow + "<< waits" + p.reset
				if stage.PotentialSavings.Std() >= time.Minute {
					arrow += " " + p.dim + "(~" + fmtDur(stage.PotentialSavings) + "/run if parallel)" + p.reset
				}
			}
			critical := ""
			if stage.Name == d.CriticalPath {
				critical = " " + p.red + "<< critical path" + p.reset
			}
			_, _ = fmt.Fprintf(w, "  %s%s%s %s  %s  %.0f%%%s%s\n",
				p.dim, prefix, p.reset,
				stage.Name, fmtDur(stage.Duration), stage.PctOfPipeline,
				arrow, critical)
		}
		_, _ = fmt.Fprintln(w)
	}
}

func (p *palette) writeFailureTable(w io.Writer, findings []analyze.Finding) {
	// Sub-5% already filtered by postprocessor
	if len(findings) == 0 {
		return
	}

	shown := min(7, len(findings))
	_, _ = fmt.Fprintf(w, "%s── Failure Rates (%d) ──%s\n", p.dim, len(findings), p.reset)

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, f := range findings[:shown] {
		d, ok := f.Detail.(analyze.FailureDetail)
		if !ok {
			continue
		}

		rateColor := p.dim
		switch {
		case d.FailureRate >= 0.2:
			rateColor = p.red
		case d.FailureRate >= 0.05:
			rateColor = p.yellow
		}

		// Build breakdown string (sorted for stable output)
		conclusions := make([]string, 0, len(d.ByConclusion))
		for conclusion := range d.ByConclusion {
			conclusions = append(conclusions, conclusion)
		}
		slices.Sort(conclusions)
		var parts []string
		for _, conclusion := range conclusions {
			parts = append(parts, fmt.Sprintf("%s: %d", conclusion, d.ByConclusion[conclusion]))
		}
		if d.RetriedRuns > 0 {
			parts = append(parts, fmt.Sprintf("retried: %d (%d then passed, +%d attempts)", d.RetriedRuns, d.PassedOnRetry, d.ExtraAttempts))
		}

		failsAt := ""
		if len(d.FailingSteps) > 0 {
			if top, dominant := dominantFailingStep(&d); dominant {
				failsAt = fmt.Sprintf("\tfails at: %s%s%s", p.yellow, top.StepName, p.reset)
			} else {
				failsAt = fmt.Sprintf("\tfailures across %d steps %s(top: %s)%s",
					len(d.FailingSteps), p.dim, top.StepName, p.reset)
			}
		}

		_, _ = fmt.Fprintf(tw, "  %s%s%s\t%s%.0f%%%s\t%s(%d/%d runs)%s\t%s%s%s%s\n",
			p.bold, d.Workflow, p.reset,
			rateColor, d.FailureRate*100, p.reset,
			p.dim, d.FailureCount, d.TotalRuns, p.reset,
			p.dim, strings.Join(parts, ", "), p.reset,
			failsAt)
	}
	_ = tw.Flush()
	if len(findings) > shown {
		_, _ = fmt.Fprintf(w, "  %s(%d more not shown)%s\n", p.dim, len(findings)-shown, p.reset)
	}
	_, _ = fmt.Fprintln(w)
}

func (p *palette) writeChangePointTable(w io.Writer, findings []analyze.Finding, verbose bool) {
	// Split by category (set by postprocessor)
	var actionable, minor []analyze.Finding
	for _, f := range findings {
		d, ok := f.Detail.(analyze.ChangePointDetail)
		if !ok {
			continue
		}
		switch d.Category {
		case analyze.CategoryOscillating:
		case analyze.CategoryMinor:
			minor = append(minor, f)
		default:
			actionable = append(actionable, f)
		}
	}

	if len(actionable) > 0 {
		_, _ = fmt.Fprintf(w, "%s── Change Points (%d) ──%s\n", p.dim, len(actionable), p.reset)
		p.writeChangePointRows(w, actionable)
		_, _ = fmt.Fprintln(w)
	}

	oscillating := oscillatingNote(findings)
	if oscillating != "" {
		_, _ = fmt.Fprintf(w, "  %s(%s)%s\n", p.dim, oscillating, p.reset)
	}

	switch {
	case verbose && len(minor) > 0:
		if oscillating != "" {
			_, _ = fmt.Fprintln(w)
		}
		_, _ = fmt.Fprintf(w, "%s── Change Points (minor, %d) ──%s\n", p.dim, len(minor), p.reset)
		p.writeChangePointRows(w, minor)
		_, _ = fmt.Fprintln(w)
	case len(minor) > 0:
		_, _ = fmt.Fprintf(w, "  %s(%d minor change points hidden, use -v to show)%s\n\n", p.dim, len(minor), p.reset)
	case oscillating != "":
		_, _ = fmt.Fprintln(w)
	}
}

// styled is a table cell: its text and the color it is printed in.
type styled struct{ text, color string }

// writeChangePointRows lines the columns up by what is visible. A tab writer
// counts color codes as width, and the header carries fewer of them than the
// rows.
//
// ponytail: width is counted in runes, as the tab writers of the other
// tables count it, so a wide (CJK) character or a combining mark puts its
// row a column off. A display-width table would fix every table at once.
func (p *palette) writeChangePointRows(w io.Writer, findings []analyze.Finding) {
	type row struct {
		cells []styled
		last  string
	}
	header := row{last: p.dim + "STATUS" + p.reset}
	for _, name := range []string{"DIR", "JOB", "CHANGE", "BEFORE", "AFTER", "DATE", "COMMIT"} {
		header.cells = append(header.cells, styled{name, p.dim})
	}
	rows := []row{header}
	for _, f := range findings {
		d, ok := f.Detail.(analyze.ChangePointDetail)
		if !ok {
			continue
		}
		direction := styled{"▲", p.red}
		if d.Direction == analyze.DirectionSpeedup {
			direction = styled{"▼", p.green}
		}
		status := p.formatPersistence(&d)
		if d.Slowdowns > 1 {
			status += fmt.Sprintf(" (%d slowdowns)", d.Slowdowns)
		}
		rows = append(rows, row{
			cells: []styled{
				direction,
				{changePointLabel(&d), ""},
				{fmt.Sprintf("%+.0f%%", d.PctChange), direction.color},
				{fmtDur(d.BeforeMean), ""},
				{fmtDur(d.AfterMean), ""},
				{d.Date.Format("2006-01-02"), ""},
				{truncSHA(d.CommitSHA), p.dim},
			},
			last: status,
		})
	}

	widths := make([]int, len(header.cells))
	for _, r := range rows {
		for i, c := range r.cells {
			widths[i] = max(widths[i], utf8.RuneCountInString(c.text))
		}
	}
	for _, r := range rows {
		_, _ = fmt.Fprint(w, "  ")
		for i, c := range r.cells {
			reset := ""
			if c.color != "" {
				reset = p.reset
			}
			_, _ = fmt.Fprintf(w, "%s%s%s%*s", c.color, c.text, reset, widths[i]-utf8.RuneCountInString(c.text)+2, "")
		}
		_, _ = fmt.Fprintln(w, r.last)
	}
}

func (p *palette) formatPersistence(d *analyze.ChangePointDetail) string {
	switch d.Persistence {
	case analyze.PersistencePersistent:
		return fmt.Sprintf("%s✓ %d runs%s", p.green, d.PostChangeRuns, p.reset)
	case analyze.PersistenceTransient:
		return fmt.Sprintf("%stransient (%d runs)%s", p.yellow, d.PostChangeRuns, p.reset)
	case analyze.PersistenceInconclusive:
		return fmt.Sprintf("%s? %d runs%s", p.dim, d.PostChangeRuns, p.reset)
	default:
		return ""
	}
}

func (p *palette) writeLegend(w io.Writer, commitBranch string) {
	_, _ = fmt.Fprintf(w, "\n%s", p.dim)
	_, _ = fmt.Fprint(w, "Change points: ▲ slowdown  ▼ speedup | Status: N runs = persistent, transient = reverted, ? = too few runs")
	if commitBranch != "" {
		_, _ = fmt.Fprintf(w, " | Commit: the first on %s since the date", commitBranch)
	}
	_, _ = fmt.Fprintln(w)
	_, _ = fmt.Fprintf(w, "%s", p.reset)
}
