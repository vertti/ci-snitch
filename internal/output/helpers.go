package output

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"slices"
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
	// minCostPriorityScore: a workflow below this priority score is not
	// worth a cost callout.
	minCostPriorityScore = 50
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
	Runners      []analyze.Finding
	Outliers     []analyze.Finding
	Changepoints []analyze.Finding
	// StepRegressions are ordered by how much time the step gained, largest first.
	StepRegressions []analyze.Finding
	Failures        []analyze.Finding
	Costs           []analyze.Finding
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
		case analyze.TypeRunner:
			g.Runners = append(g.Runners, f)
		case analyze.TypeOutlier:
			g.Outliers = append(g.Outliers, f)
		case analyze.TypeChangepoint:
			g.Changepoints = append(g.Changepoints, f)
		case analyze.TypeStepChangepoint:
			g.StepRegressions = append(g.StepRegressions, f)
		case analyze.TypeFailure:
			g.Failures = append(g.Failures, f)
		case analyze.TypeCost:
			g.Costs = append(g.Costs, f)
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

// fmtPercentile floors for display: "p100 — slower than 100% of runs" would
// include the run itself.
func fmtPercentile(p float64) string {
	return fmt.Sprintf("p%.0f", math.Floor(p))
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

type oscillatingJob struct {
	name     string
	shifts   int
	was, now analyze.Duration // before the first shift, at the end of the window
	first    int              // series position of that first shift
}

func (j *oscillatingJob) trend() string {
	switch {
	case j.now > j.was+j.was/10:
		return "trending up"
	case j.now < j.was-j.was/10:
		return "trending down"
	}
	return "stable"
}

// oscillatingJobs folds oscillating change points into one entry per job.
func oscillatingJobs(changepoints []analyze.Finding) []*oscillatingJob {
	bySeries := make(map[wfJobKey]*oscillatingJob)
	var jobs []*oscillatingJob
	for _, f := range changepoints {
		d, ok := f.Detail.(analyze.ChangePointDetail)
		if !ok || d.Category != analyze.CategoryOscillating {
			continue
		}
		key := wfJobKey{d.WorkflowName, d.JobName}
		j := bySeries[key]
		if j == nil {
			j = &oscillatingJob{name: jobLabel(d.WorkflowName, d.JobName), first: d.ChangeIdx, was: d.BeforeMean, now: d.CurrentLevel}
			bySeries[key] = j
			jobs = append(jobs, j)
		}
		j.shifts++
		if d.ChangeIdx < j.first {
			j.first, j.was = d.ChangeIdx, d.BeforeMean
		}
	}
	return jobs
}
