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
}

// groupByType splits findings into typed buckets.
func groupByType(findings []analyze.Finding) groupedFindings {
	var g groupedFindings
	for _, f := range findings {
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
	return g
}

// changePointLabel names the job a change point is in and, for a step's, the step.
func changePointLabel(d *analyze.ChangePointDetail) string {
	label := jobLabel(d.WorkflowName, d.JobName)
	if d.StepName != "" {
		label += " › " + d.StepName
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

// queueByWorkflow is each workflow's queue time, for the overview rows that
// stand for a whole workflow. Rows and summaries carry a name and no id, so
// a name that two summaries or two such rows share gets none.
func queueByWorkflow(o *analyze.Overview, summaries []analyze.Finding) map[string]analyze.QueueStats {
	queues := make(map[string]analyze.QueueStats, len(summaries))
	summarised := make(map[string]int, len(summaries))
	for _, f := range summaries {
		if d, ok := f.Detail.(analyze.SummaryDetail); ok {
			summarised[d.Workflow]++
			queues[d.Workflow] = d.Queue
		}
	}
	rows := make(map[string]int, len(o.Rows))
	for i := range o.Rows {
		if o.Rows[i].JobGroup == "" {
			rows[o.Rows[i].Workflow]++
		}
	}
	for name := range queues {
		if summarised[name] > 1 || rows[name] > 1 {
			delete(queues, name)
		}
	}
	return queues
}

// writeOverviewMD prints the overview as a markdown table. With queues, the
// rows that stand for a whole workflow also say how long its runs waited.
func writeOverviewMD(w io.Writer, o *analyze.Overview, queues map[string]analyze.QueueStats) {
	_, _ = fmt.Fprintf(w, "## Where the time goes\n\n%s runner hours per week.", fmtNumber(o.RunnerHoursPerWeek))
	if lost := overviewLost(o); lost != "" {
		_, _ = fmt.Fprintf(w, " %s.", lost)
	}
	queueHeader, queueRule := "", ""
	if queues != nil {
		queueHeader, queueRule = " Queue |", "-------|"
	}
	_, _ = fmt.Fprintf(w, "\n\n| Workflow | Runs/week | Typical | Slow |%s Runner h/week | Share |\n", queueHeader)
	_, _ = fmt.Fprintf(w, "|----------|-----------|---------|------|%s---------------|-------|\n", queueRule)
	rows, rest := overviewShown(o)
	for i := range rows {
		queue := ""
		if queues != nil {
			queue = " - |"
			if q := queues[rows[i].Workflow]; rows[i].JobGroup == "" && q.Median.Std() > 0 {
				queue = " " + fmtDur(q.Median)
				if notableQueue(&q) {
					queue += fmt.Sprintf(" (p95 %s)", fmtDur(q.P95))
				}
				queue += " |"
			}
		}
		_, _ = fmt.Fprintf(w, "| %s | %s | %s | %s |%s %s | %.0f%% |\n",
			escMD(overviewLabel(&rows[i])), fmtNumber(rows[i].RunsPerWeek), fmtDur(rows[i].Typical), fmtDur(rows[i].Slow),
			queue, fmtNumber(rows[i].RunnerHoursPerWeek), rows[i].PctOfJobTime)
	}
	if rest.Rows > 0 {
		queue := ""
		if queues != nil {
			queue = " |"
		}
		_, _ = fmt.Fprintf(w, "| %d more | | | |%s %s | %.0f%% |\n", rest.Rows, queue, fmtNumber(rest.RunnerHoursPerWeek), rest.PctOfJobTime)
	}
	_, _ = fmt.Fprintln(w)
}
