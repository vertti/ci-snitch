package output

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vertti/ci-snitch/internal/analyze"
)

// Decision thresholds shared by all formatters. Presentation may differ per
// medium; the rules deciding WHAT to say must not.
const (
	// dominantStepShare: a step accounting for at least this share of
	// failures is reported as the dominant cause rather than "spread across
	// N steps".
	dominantStepShare = 0.6
	// minRunsShown: a series with fewer runs prints no failure, pipeline or
	// step line. Its rate and medians move with a single run.
	minRunsShown = 20
	// minFailuresShown: under minRunsShown, a workflow still prints its
	// failure line once this many of its runs failed.
	minFailuresShown = 3
)

// wfJobKey scopes job lookups to their workflow — job names collide across
// workflows constantly ("build", "test").
type wfJobKey struct{ wf, job string }

// isRegressionSlowdown reports whether a change point is the kind formatters
// prioritize: a deduplicated actionable regression that got slower.
func isRegressionSlowdown(d *analyze.ChangePointDetail) bool {
	return d.Category == analyze.CategoryRegression && d.Direction == analyze.DirectionSlowdown
}

// dominantFailingStep returns the top failing step and whether it alone
// explains the failure pattern: it is the only failing step, or it accounts
// for at least dominantStepShare of failures.
func dominantFailingStep(d *analyze.FailureDetail) (analyze.FailingStep, bool) {
	if len(d.FailingSteps) == 0 {
		return analyze.FailingStep{}, false
	}
	top := d.FailingSteps[0]
	if len(d.FailingSteps) == 1 {
		return top, true
	}
	dominant := d.FailureCount > 0 &&
		float64(top.Count) >= float64(d.FailureCount)*dominantStepShare
	return top, dominant
}

// groupedFindings holds findings split by type for rendering.
type groupedFindings struct {
	Summaries    []analyze.Finding
	Steps        []analyze.Finding
	Pipelines    []analyze.Finding
	Changepoints []analyze.Finding
	// StepRegressions are ordered by how much time the step gained, largest first.
	StepRegressions []analyze.Finding
	Failures        []analyze.Finding
	// Speedups are the jobs that got faster in the last week, the largest
	// saving first.
	Speedups []analyze.Finding
}

func enoughRuns(f *analyze.Finding) bool {
	switch d := f.Detail.(type) {
	case analyze.StepTimingDetail:
		return d.TotalRuns >= minRunsShown
	case analyze.PipelineDetail:
		return d.TotalRuns >= minRunsShown
	case analyze.FailureDetail:
		return d.TotalRuns >= minRunsShown || d.FailureCount >= minFailuresShown
	}
	return true
}

// groupByType splits findings into typed buckets, without the series that
// have too few runs to print.
// groupByType splits the findings the human formats print; end is when the
// scanned runs end.
func groupByType(findings []analyze.Finding, end time.Time) groupedFindings {
	var g groupedFindings
	for _, f := range findings {
		if !enoughRuns(&f) {
			continue
		}
		if d, ok := f.Detail.(analyze.ChangePointDetail); ok && f.Type == analyze.TypeChangepoint {
			if d.Category == analyze.CategorySpeedup && !d.Date.Before(end.Add(-speedupsShownFor)) {
				g.Speedups = append(g.Speedups, f)
			}
			if d.Category == analyze.CategoryReverted || (d.Direction == analyze.DirectionSpeedup && d.Category != analyze.CategoryOscillating) {
				continue
			}
		}
		switch f.Type {
		case analyze.TypeSummary:
			g.Summaries = append(g.Summaries, f)
		case analyze.TypeSteps:
			g.Steps = append(g.Steps, f)
		case analyze.TypePipeline:
			g.Pipelines = append(g.Pipelines, f)
		case analyze.TypeChangepoint:
			g.Changepoints = append(g.Changepoints, f)
		case analyze.TypeStepChangepoint:
			g.StepRegressions = append(g.StepRegressions, f)
		case analyze.TypeFailure:
			g.Failures = append(g.Failures, f)
		}
	}
	slices.SortStableFunc(g.StepRegressions, func(a, b analyze.Finding) int {
		ad, _ := a.Detail.(analyze.ChangePointDetail)
		bd, _ := b.Detail.(analyze.ChangePointDetail)
		return cmp.Or(cmp.Compare(bd.AfterMean-bd.BeforeMean, ad.AfterMean-ad.BeforeMean),
			cmp.Compare(changePointLabel(&ad), changePointLabel(&bd)))
	})
	slices.SortStableFunc(g.Speedups, func(a, b analyze.Finding) int {
		ad, _ := a.Detail.(analyze.ChangePointDetail)
		bd, _ := b.Detail.(analyze.ChangePointDetail)
		return cmp.Or(cmp.Compare(savedPerWeek(&bd, end), savedPerWeek(&ad, end)),
			cmp.Compare(changePointLabel(&ad), changePointLabel(&bd)))
	})
	g.Speedups = g.Speedups[:min(len(g.Speedups), maxSpeedupsShown)]
	return g
}

const (
	speedupsShownFor = 7 * 24 * time.Hour
	maxSpeedupsShown = 5
)

// savedPerWeek is the runner time a speedup saves a week: the level it left
// minus today's, over the runs a week since it.
func savedPerWeek(d *analyze.ChangePointDetail, end time.Time) time.Duration {
	weeks := max(end.Sub(d.Date), 24*time.Hour).Hours() / (7 * 24)
	return time.Duration(float64(d.PriorLevel-d.CurrentLevel) * float64(d.PostChangeRuns) / weeks)
}

// fasterLine is one speedup: what got faster, by how much, since when, and
// what it saves.
func fasterLine(d *analyze.ChangePointDetail, end time.Time) string {
	return fmt.Sprintf("%s %+.0f%% (%s -> %s) since %s, saves %s runner hours per week",
		changePointLabel(d), float64(d.CurrentLevel-d.PriorLevel)/float64(max(d.PriorLevel, 1))*100,
		fmtDur(d.PriorLevel), fmtDur(d.CurrentLevel),
		d.Date.Format("2006-01-02"), fmtNumber(savedPerWeek(d, end).Hours()))
}

// changePointLabel names the job a change point is in and, for a step's, the step.
func changePointLabel(d *analyze.ChangePointDetail) string {
	label := jobLabel(d.WorkflowName, d.JobName)
	if d.StepName != "" {
		label += " › " + d.StepName
	}
	if n := len(d.OtherJobs); n > 0 {
		label += " (and " + plural(n, "other job") + ")"
	}
	return label
}

// fmtDur formats a duration as a compact human-readable string (e.g. "5m30s",
// "2h30m" — a 2.5-hour p95 as "150m" is unreadable).
func fmtDur(ad analyze.Duration) string {
	d := ad.Std().Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d >= time.Hour {
		h := int(d.Hours())
		m := int(d.Minutes()) % 60
		return fmt.Sprintf("%dh%dm", h, m)
	}
	m := int(d.Minutes())
	s := int(d.Seconds()) % 60
	if s == 0 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dm%02ds", m, s)
}

// escMD escapes pipes so names can't break markdown table rows.
func escMD(s string) string {
	return strings.ReplaceAll(s, "|", `\|`)
}

// fmtTotalTime formats a duration as hours and minutes (e.g. "2h30m").
func fmtTotalTime(ad analyze.Duration) string {
	d := ad.Std()
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	if h > 0 {
		return fmt.Sprintf("%dh%dm", h, m)
	}
	return fmt.Sprintf("%dm", m)
}

// truncSHA returns the first 8 characters of a git SHA.
// sinceNote dates a change point whose commit was looked for on the default
// branch and names that commit when the job ran there again. It is empty for
// a change point that carries the commit of the run where it starts.
func sinceNote(d *analyze.ChangePointDetail) string {
	switch {
	case d.CommitSHA == "":
		return "since " + d.Date.Format("2006-01-02")
	case d.CommitBranch != "":
		return fmt.Sprintf("since %s, first on %s at %#q", d.Date.Format("2006-01-02"), d.CommitBranch, truncSHA(d.CommitSHA))
	}
	return ""
}

// commitBranch is the branch the findings' commits were taken from, or "".
func commitBranch(findings []analyze.Finding) string {
	for _, f := range findings {
		if d, ok := f.Detail.(analyze.ChangePointDetail); ok && d.CommitBranch != "" {
			return d.CommitBranch
		}
	}
	return ""
}

func truncSHA(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

const maxIncompleteNamed = 5

// partialDataNotice names the workflows that are missing run details, worst
// first as the slice is ordered; "" when the scan is complete.
func partialDataNotice(meta *analyze.ResultMeta) string {
	incomplete := meta.Incomplete
	if len(incomplete) == 0 {
		return ""
	}
	named := incomplete[:min(len(incomplete), maxIncompleteNamed)]
	parts := make([]string, 0, len(named)+1)
	for _, w := range named {
		parts = append(parts, fmt.Sprintf("%s: %d of %d runs fetched", w.Workflow, w.Hydrated, w.Listed))
	}
	if more := len(incomplete) - len(named); more > 0 {
		parts = append(parts, fmt.Sprintf("and %d more", more))
	}
	subject := "workflows are"
	if len(incomplete) == 1 {
		subject = "workflow is"
	}
	notice := fmt.Sprintf("%d %s missing run details (%s). Every number below covers only the fetched runs.",
		len(incomplete), subject, strings.Join(parts, "; "))
	if !meta.RetryAt.IsZero() {
		notice += fmt.Sprintf(" Run again after %s, when GitHub's rate limit lifts.", meta.RetryAt.UTC().Format("15:04:05 MST"))
	}
	return notice
}

// notableQueue reports a wait worth pointing at. A few seconds between a
// run's creation and its first job is a runner picking it up, on every
// workflow; a minute, typical or in the tail, is a queue.
func notableQueue(q *analyze.QueueStats) bool {
	return q.Median.Std() >= time.Minute || q.P95.Std() >= time.Minute
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func stepSpread(st *analyze.StepTotal) string {
	return fmt.Sprintf("%s, %s, %s", plural(st.Runs, "run"), plural(st.Jobs, "job"), plural(st.Workflows, "workflow"))
}

// writeStepTotalsMD is shared by the markdown report and the LLM briefing.
func writeStepTotalsMD(w io.Writer, totals []analyze.StepTotal) {
	_, _ = fmt.Fprintln(w, "## Step Totals")
	_, _ = fmt.Fprint(w, "\nTime per step name, summed over every workflow, job and conclusion. Share is of all job time.\n\n")
	_, _ = fmt.Fprintln(w, "| Step | Total | Share | Ran in |")
	_, _ = fmt.Fprintln(w, "|------|-------|-------|--------|")
	for i := range totals {
		_, _ = fmt.Fprintf(w, "| %s | %s | %.1f%% | %s |\n",
			escMD(totals[i].Name), fmtDur(totals[i].Total), totals[i].PctOfJobTime, stepSpread(&totals[i]))
	}
}

// jobLabel names a job with its workflow: job names repeat across workflows.
func jobLabel(workflow, job string) string {
	switch {
	case job == "":
		return workflow
	case workflow == "":
		return job
	}
	return workflow + " / " + job
}

// oscillatingNote counts the change points that sit on jobs too volatile to
// judge; "" when there are none.
func oscillatingNote(changepoints []analyze.Finding) string {
	jobs := make(map[wfJobKey]struct{})
	shifts := 0
	for _, f := range changepoints {
		d, ok := f.Detail.(analyze.ChangePointDetail)
		if !ok || d.Category != analyze.CategoryOscillating {
			continue
		}
		shifts++
		jobs[wfJobKey{d.WorkflowName, d.JobName}] = struct{}{}
	}
	if shifts == 0 {
		return ""
	}
	points, noun := "change points", "jobs"
	if shifts == 1 {
		points = "change point"
	}
	if len(jobs) == 1 {
		noun = "job"
	}
	return fmt.Sprintf("%d %s on %d oscillating %s left out: too volatile for change detection", shifts, points, len(jobs), noun)
}

// moreJobs words how many jobs a section leaves out.
func moreJobs(hidden int) string {
	if hidden == 1 {
		return "1 more job"
	}
	return fmt.Sprintf("%d more jobs", hidden)
}

// maxOverviewRows is how many overview rows the formats print; the rest fold
// into one line.
const maxOverviewRows = 10

// overviewShown is the overview as the formats print it: the largest rows,
// and one share for the rows past maxOverviewRows together with those the
// analyzer already folded.
func overviewShown(o *analyze.Overview) (rows []analyze.OverviewRow, rest analyze.OverviewShare) {
	rows = o.Rows[:min(maxOverviewRows, len(o.Rows))]
	if o.Other != nil {
		rest = *o.Other
	}
	for i := len(rows); i < len(o.Rows); i++ {
		rest.Rows++
		rest.RunnerHoursPerWeek += o.Rows[i].RunnerHoursPerWeek
		rest.PctOfJobTime += o.Rows[i].PctOfJobTime
	}
	return rows, rest
}

func overviewLabel(r *analyze.OverviewRow) string {
	if r.JobGroup == "" {
		return r.Workflow
	}
	return r.Workflow + " / " + r.JobGroup
}

// overviewLost says how much of the job time went into runs that did not
// succeed; "" when none did.
func overviewLost(o *analyze.Overview) string {
	const lost = "%s runner hours per week (%.0f%%) ran in %s runs"
	cancelled, failed := o.Cancelled, o.Failed
	switch {
	case cancelled.RunnerHoursPerWeek > 0 && failed.RunnerHoursPerWeek > 0:
		return fmt.Sprintf(lost+", %s (%.0f%%) in failed runs", fmtNumber(cancelled.RunnerHoursPerWeek), cancelled.PctOfJobTime, "cancelled",
			fmtNumber(failed.RunnerHoursPerWeek), failed.PctOfJobTime)
	case cancelled.RunnerHoursPerWeek > 0:
		return fmt.Sprintf(lost, fmtNumber(cancelled.RunnerHoursPerWeek), cancelled.PctOfJobTime, "cancelled")
	case failed.RunnerHoursPerWeek > 0:
		return fmt.Sprintf(lost, fmtNumber(failed.RunnerHoursPerWeek), failed.PctOfJobTime, "failed")
	}
	return ""
}

// fmtNumber prints a rate with one decimal, and none when it is zero.
func fmtNumber(v float64) string {
	return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64)
}

const maxShortlistShown = 5

// shortlistLabel names what a shortlist row costs runner time on.
func shortlistLabel(r *analyze.ShortlistRow) string {
	switch r.Kind {
	case analyze.ShortlistStep:
		return "step " + r.Step
	case analyze.ShortlistLastToFinish:
		return r.Workflow + ", last to finish on pushes"
	case analyze.ShortlistFailedRuns:
		return "failed runs of " + r.Workflow
	case analyze.ShortlistCancelledRuns:
		return "cancelled runs"
	case analyze.ShortlistRegression:
		return jobLabel(r.Workflow, r.Job) + " got slower"
	}
	return string(r.Kind)
}

// shortlistNote is what else a shortlist row says: the waiting it costs, or
// when its step got slower.
func shortlistNote(r *analyze.ShortlistRow) string {
	switch {
	case r.WaitingHoursPerWeek > 0:
		return fmt.Sprintf("speeding it up saves up to %s waiting hours per week", fmtNumber(r.WaitingHoursPerWeek))
	case r.SlowerSince != nil:
		s := r.SlowerSince
		note := "slower since " + s.Date.Format("2006-01-02")
		switch {
		case s.CommitBranch != "":
			note += fmt.Sprintf(", first on %s at %s", s.CommitBranch, truncSHA(s.CommitSHA))
		case s.CommitSHA != "":
			note += " at " + truncSHA(s.CommitSHA)
		}
		return note
	}
	return ""
}

func shortlistShare(r *analyze.ShortlistRow, total float64) string {
	return fmt.Sprintf("%.0f%%", r.RunnerHoursPerWeek/total*100)
}

// writeShortlistMD prints the first shortlist rows as a markdown table.
func writeShortlistMD(w io.Writer, rows []analyze.ShortlistRow, total float64) {
	_, _ = fmt.Fprint(w, "## Shortlist\n\nWhat costs runner time now. Rows overlap: a step's time is also its workflow's.\n\n")
	_, _ = fmt.Fprintln(w, "| What | Runner h/week | Share | Note |")
	_, _ = fmt.Fprintln(w, "|------|---------------|-------|------|")
	for _, r := range rows[:min(len(rows), maxShortlistShown)] {
		_, _ = fmt.Fprintf(w, "| %s | %s | %s | %s |\n", escMD(shortlistLabel(&r)), fmtNumber(r.RunnerHoursPerWeek), shortlistShare(&r, total), shortlistNote(&r))
	}
	_, _ = fmt.Fprintln(w)
}

// writeOverviewMD prints the overview as a markdown table, with the queue
// time of the rows that carry one when withQueue is set.
func writeOverviewMD(w io.Writer, o *analyze.Overview, withQueue bool) {
	_, _ = fmt.Fprintf(w, "## Where the time goes\n\n%s runner hours per week.", fmtNumber(o.RunnerHoursPerWeek))
	if lost := overviewLost(o); lost != "" {
		_, _ = fmt.Fprintf(w, " %s.", lost)
	}
	queueHeader, queueRule, noQueue := "", "", ""
	if withQueue {
		queueHeader, queueRule, noQueue = " Queue |", "-------|", " - |"
	}
	_, _ = fmt.Fprintf(w, "\n\n| Workflow | Runs/week | Typical | Slow |%s Runner h/week | Share |\n", queueHeader)
	_, _ = fmt.Fprintf(w, "|----------|-----------|---------|------|%s---------------|-------|\n", queueRule)
	rows, rest := overviewShown(o)
	for i := range rows {
		queue := noQueue
		if q := rows[i].Queue; withQueue && q != nil && q.Median.Std() > 0 {
			queue = " " + fmtDur(q.Median)
			if notableQueue(q) {
				queue += fmt.Sprintf(" (p95 %s)", fmtDur(q.P95))
			}
			queue += " |"
		}
		_, _ = fmt.Fprintf(w, "| %s | %s | %s | %s |%s %s | %.0f%% |\n",
			escMD(overviewLabel(&rows[i])), fmtNumber(rows[i].RunsPerWeek), fmtDur(rows[i].Typical), fmtDur(rows[i].Slow),
			queue, fmtNumber(rows[i].RunnerHoursPerWeek), rows[i].PctOfJobTime)
	}
	if rest.Rows > 0 {
		queue := ""
		if withQueue {
			queue = " |"
		}
		_, _ = fmt.Fprintf(w, "| %d more | | | |%s %s | %.0f%% |\n", rest.Rows, queue, fmtNumber(rest.RunnerHoursPerWeek), rest.PctOfJobTime)
	}
	_, _ = fmt.Fprintln(w)
}
