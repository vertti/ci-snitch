package analyze

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/vertti/ci-snitch/internal/stats"
)

// postProcess transforms raw findings from analyzers into curated findings
// that all formatters can render without reimplementing filtering logic.
func postProcess(findings []Finding) []Finding {
	var result []Finding
	for _, f := range findings {
		switch f.Type {
		case TypeChangepoint, TypeStepChangepoint:
			// Handled in batch below
		case TypeOutlier:
			// Handled in batch below
		case TypeFailure:
			d, ok := f.Detail.(FailureDetail)
			if ok && d.FailureRate < warningFailureRate && d.CancellationRate < warningFailureRate {
				continue // drop workflows with negligible failure and cancellation rates
			}
			result = append(result, f)
		default:
			result = append(result, f)
		}
	}

	result = append(result, categorizeChangePoints(findings, TypeChangepoint)...)
	result = append(result, stepRegressions(findings)...)
	result = append(result, groupOutliers(findings)...)

	return result
}

// categorizeChangePoints assigns a Category to each change point:
//   - oscillating: job has 3+ notable change points that reverse direction at
//     least twice (too volatile); a job that only keeps getting slower is not,
//     and neither is a shift such a job never went back on
//   - regression: a (workflow, job)'s slowdowns that still hold, folded into one
//   - reverted: shift that left no lasting effect: the job ends the window
//     about where it was before it
//   - speedup: improvements that still hold
//   - minor: severity=info
//
// Jobs routinely share names across workflows ("build", "test"), so both
// the oscillation count and the regression dedup key on (workflow, job) —
// the same identity the analyzer itself uses.
func categorizeChangePoints(findings []Finding, findingType string) []Finding {
	var changepoints []Finding
	for _, f := range findings {
		if f.Type == findingType {
			changepoints = append(changepoints, f)
		}
	}

	applyMultipleComparisonCorrection(changepoints)
	volatile := volatileJobs(changepoints)
	levels, at := jobLevels(changepoints)

	regressions := make(map[seriesName][]int) // series -> indexes in result, in series order

	var result []Finding
	for i, f := range changepoints {
		d, ok := f.Detail.(ChangePointDetail)
		if !ok {
			result = append(result, f)
			continue
		}
		key := seriesName{d.workflowID, d.WorkflowName, d.JobName, d.StepName}
		d.Category = changePointCategory(f.Severity, &d, volatile[key], levels[key], at[i])
		f.Detail = d
		result = append(result, f)

		if d.Category == CategoryRegression {
			regressions[key] = append(regressions[key], len(result)-1)
		}
	}
	for _, chain := range regressions {
		foldRegressionChain(result, chain)
	}

	return result
}

// volatileJobs names the series with 3+ notable change points that reverse
// direction at least twice.
func volatileJobs(changepoints []Finding) map[seriesName]bool {
	type shiftTally struct {
		notable       int
		reversals     int
		lastDirection string
	}
	tallies := make(map[seriesName]*shiftTally)
	volatile := make(map[seriesName]bool)
	for _, f := range changepoints {
		d, ok := f.Detail.(ChangePointDetail)
		if !ok || f.Severity == SeverityInfo {
			continue
		}
		key := seriesName{d.workflowID, d.WorkflowName, d.JobName, d.StepName}
		tally := tallies[key]
		if tally == nil {
			tally = &shiftTally{}
			tallies[key] = tally
		}
		tally.notable++
		if tally.lastDirection != "" && tally.lastDirection != d.Direction {
			tally.reversals++
		}
		tally.lastDirection = d.Direction
		volatile[key] = tally.notable >= 3 && tally.reversals >= 2
	}
	return volatile
}

// jobLevels lists each series' levels in order: the one before its first
// change point, then the one after each. at[i] is change point i's place.
func jobLevels(changepoints []Finding) (levels map[seriesName][]Duration, at []int) {
	levels = make(map[seriesName][]Duration)
	at = make([]int, len(changepoints))
	for i, f := range changepoints {
		d, ok := f.Detail.(ChangePointDetail)
		if !ok {
			continue
		}
		key := seriesName{d.workflowID, d.WorkflowName, d.JobName, d.StepName}
		if levels[key] == nil {
			levels[key] = []Duration{d.BeforeMean}
		}
		at[i] = len(levels[key])
		levels[key] = append(levels[key], d.AfterMean)
	}
	return levels, at
}

func changePointCategory(severity string, d *ChangePointDetail, volatile bool, levels []Duration, at int) string {
	switch {
	case severity == SeverityInfo:
		return CategoryMinor
	case volatile && !neverWentBack(levels, at, d.Direction):
		return CategoryOscillating
	case volatile && d.Direction == DirectionSpeedup:
		return CategorySpeedup
	case volatile:
		return CategoryRegression
	case d.OverlapRatio > 0.5:
		// >50% of after-points fall within the before-segment's IQR.
		// The "shift" is likely driven by outliers, not a level change.
		return CategoryMinor
	case !lasting(d):
		return CategoryReverted
	case d.Direction == DirectionSpeedup:
		return CategorySpeedup
	}
	return CategoryRegression
}

// seriesName identifies the series a change point belongs to; step is empty
// for a job's own series.
type seriesName struct {
	wfID          int64
	wf, job, step string
}

// stepRegressions keeps the step change points that are regressions. Steps are
// categorized apart from jobs, so their many series do not weigh on the jobs'
// multiple-comparison correction.
func stepRegressions(findings []Finding) []Finding {
	var regressions []Finding
	for _, f := range categorizeChangePoints(findings, TypeStepChangepoint) {
		if d, ok := f.Detail.(ChangePointDetail); ok && d.Category == CategoryRegression {
			regressions = append(regressions, f)
		}
	}
	return foldSameStep(regressions)
}

// foldWindow is how long after a step's first regression the same step's
// regressions in other jobs still count as the same cause.
const foldWindow = 48 * time.Hour

// foldSameStep turns the regressions of one step name that start within
// foldWindow of the first into one finding: the job where the step gained the
// most time carries it and lists the others.
// ponytail: a step name does not identify a cause, so two unrelated
// regressions of a same-named step within two days read as one.
func foldSameStep(regressions []Finding) []Finding {
	details := make([]ChangePointDetail, len(regressions))
	byDate := make([]int, len(regressions))
	for i := range regressions {
		details[i], _ = regressions[i].Detail.(ChangePointDetail)
		byDate[i] = i
	}
	slices.SortStableFunc(byDate, func(a, b int) int { return details[a].Date.Compare(details[b].Date) })

	var groups [][]int
	for _, i := range byDate {
		g := slices.IndexFunc(groups, func(g []int) bool {
			first := &details[g[0]]
			return first.StepName == details[i].StepName && details[i].Date.Sub(first.Date) <= foldWindow
		})
		if g < 0 {
			groups = append(groups, []int{i})
			continue
		}
		groups[g] = append(groups[g], i)
	}

	var folded []Finding
	for _, g := range groups {
		carrier := slices.MaxFunc(g, func(a, b int) int {
			return cmp.Compare(details[a].AfterMean-details[a].BeforeMean, details[b].AfterMean-details[b].BeforeMean)
		})
		d := details[carrier]
		for _, i := range g {
			if i != carrier {
				d.OtherJobs = append(d.OtherJobs, JobRef{details[i].WorkflowName, details[i].JobName})
			}
		}
		f := regressions[carrier]
		f.Detail = d
		folded = append(folded, f)
	}
	return folded
}

// neverWentBack reports whether the change point at position at splits a
// volatile job's levels in two: every level after it is notably past every
// level before it, in the shift's direction.
func neverWentBack(levels []Duration, at int, direction string) bool {
	before, after := levels[:at], levels[at:]
	low, high := slices.Max(before), slices.Min(after)
	if direction == DirectionSpeedup {
		low, high = slices.Max(after), slices.Min(before)
	}
	gap := time.Duration(high - low).Seconds()
	return gap >= minAbsDeltaSeconds && gap/time.Duration(low).Seconds()*100 >= meaningfulEffectPct
}

// lasting reports whether the job ends the window notably past its level over
// every run before the shift, in the shift's direction, with at least half of
// what the shift put past that level left. A shift that was undone, or that
// only returned the job from a short spell at another level, leaves it where
// it was.
func lasting(d *ChangePointDetail) bool {
	sign := 1.0
	if d.Direction == DirectionSpeedup {
		sign = -1
	}
	remains := sign * time.Duration(d.CurrentLevel-d.PriorLevel).Seconds()
	step := sign * time.Duration(d.AfterMean-d.PriorLevel).Seconds()
	return remains >= minAbsDeltaSeconds &&
		remains/time.Duration(d.PriorLevel).Seconds()*100 >= meaningfulEffectPct &&
		remains >= step/2
}

// foldRegressionChain turns a job's consecutive slowdowns into one regression.
// The largest slowdown carries it, because its commit is the one to look at:
// it gets the level before the first slowdown, the level after the last, and
// how that last level has held. The other slowdowns become minor.
func foldRegressionChain(result []Finding, chain []int) {
	if len(chain) < 2 {
		return
	}
	details := make([]ChangePointDetail, len(chain))
	largest := 0
	for i, idx := range chain {
		details[i], _ = result[idx].Detail.(ChangePointDetail)
		if details[i].AfterMean-details[i].BeforeMean > details[largest].AfterMean-details[largest].BeforeMean {
			largest = i
		}
	}
	first, last := details[0], details[len(details)-1]
	for i, idx := range chain {
		d := details[i]
		if i != largest {
			d.Category = CategoryMinor
			result[idx].Detail = d
			continue
		}
		d.BeforeMean = first.BeforeMean
		d.AfterMean = last.AfterMean
		d.PriorLevel = first.PriorLevel
		d.PctChange = 0
		if first.BeforeMean != 0 {
			d.PctChange = float64(last.AfterMean-first.BeforeMean) / float64(first.BeforeMean) * 100
		}
		d.Persistence = last.Persistence
		d.PostChangeRuns = last.PostChangeRuns
		d.PostChangeCV = last.PostChangeCV
		d.Slowdowns = len(chain)
		result[idx].Detail = d
		result[idx].Description = fmt.Sprintf("%.0f%% change over %d slowdowns, the largest at %s, before: %s, after: %s (p=%.4f)",
			d.PctChange, d.Slowdowns, datedCommit(d.Date, d.CommitSHA, d.CommitBranch),
			time.Duration(d.BeforeMean).Round(time.Second), time.Duration(d.AfterMean).Round(time.Second), d.PValue)
	}
}

// applyMultipleComparisonCorrection converts the change points' p-values into
// Benjamini-Hochberg q-values and demotes findings whose q exceeds alpha to
// info severity. One Mann-Whitney test per change point across dozens of jobs
// at alpha=0.05 would otherwise surface ~1 false "significant regression"
// per 20 stable jobs. Runs before oscillation counting and regression dedup
// so statistically insignificant shifts feed neither.
func applyMultipleComparisonCorrection(changepoints []Finding) {
	var ps []float64
	var idxs []int
	for i := range changepoints {
		if d, ok := changepoints[i].Detail.(ChangePointDetail); ok {
			ps = append(ps, d.PValue)
			idxs = append(idxs, i)
		}
	}
	qs := stats.BenjaminiHochberg(ps)
	for j, i := range idxs {
		d, ok := changepoints[i].Detail.(ChangePointDetail)
		if !ok {
			continue
		}
		d.QValue = qs[j]
		changepoints[i].Detail = d
		if changepoints[i].Severity != SeverityInfo && d.QValue > significanceAlpha {
			changepoints[i].Severity = SeverityInfo
		}
	}
}

// groupOutliers collapses individual outlier findings into one finding per (workflow, job).
func groupOutliers(findings []Finding) []Finding {
	type group struct {
		key         wfJobName
		count       int
		excess      Duration
		worstDur    Duration
		worstPct    float64
		worstCommit string
		maxSeverity string
	}

	groups := make(map[wfJobName]*group)
	var order []wfJobName
	for _, f := range findings {
		if f.Type != TypeOutlier {
			continue
		}
		d, ok := f.Detail.(OutlierDetail)
		if !ok {
			continue
		}
		k := wfJobName{d.WorkflowName, d.JobName}
		g, ok := groups[k]
		if !ok {
			g = &group{key: k, maxSeverity: SeverityInfo}
			groups[k] = g
			order = append(order, k)
		}
		g.count++
		g.excess += d.Excess
		if d.Duration > g.worstDur {
			g.worstDur = d.Duration
			g.worstPct = d.Percentile
			g.worstCommit = d.CommitSHA
		}
		if f.Severity == SeverityCritical || (f.Severity == SeverityWarning && g.maxSeverity != SeverityCritical) {
			g.maxSeverity = f.Severity
		}
	}

	// Collapse job-level groups that duplicate a workflow-level group
	// (same count, same worst commit). When an incident affects all matrix
	// variants, the workflow-level row already tells the story.
	wfGroups := make(map[string]*group)
	for _, k := range order {
		if k.job == "" {
			wfGroups[k.wf] = groups[k]
		}
	}
	isDuplicate := func(k wfJobName) bool {
		if k.job == "" {
			return false
		}
		wfg := wfGroups[k.wf]
		if wfg == nil {
			return false
		}
		return wfg.count == groups[k].count && wfg.worstCommit == groups[k].worstCommit
	}

	var result []Finding
	for _, k := range order {
		if isDuplicate(k) {
			continue
		}
		g := groups[k]
		subject := k.wf
		if k.job != "" {
			subject += " / " + k.job
		}
		result = append(result, Finding{
			Type:     TypeOutlier,
			Severity: g.maxSeverity,
			Title:    "Outliers in " + subject,
			Description: fmt.Sprintf("%dx, worst %s (p%.0f)",
				g.count, g.worstDur.Round(time.Second), g.worstPct),
			Detail: OutlierGroupDetail{
				WorkflowName:    k.wf,
				JobName:         k.job,
				Count:           g.count,
				ExcessTotal:     g.excess,
				WorstDuration:   g.worstDur,
				WorstPercentile: g.worstPct,
				WorstCommitSHA:  g.worstCommit,
				MaxSeverity:     g.maxSeverity,
			},
		})
	}

	return result
}
