package analyze

import (
	"context"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/vertti/ci-snitch/internal/model"
	"github.com/vertti/ci-snitch/internal/stats"
)

// ChangePointDetail contains information about a detected performance shift.
type ChangePointDetail struct {
	WorkflowName string   `json:"workflow_name"`
	JobName      string   `json:"job_name"`
	StepName     string   `json:"step_name,omitempty"`
	ChangeIdx    int      `json:"change_idx"`
	BeforeMean   Duration `json:"before_mean"`   // median of the segment before the change
	AfterMean    Duration `json:"after_mean"`    // median of the segment after it
	PriorLevel   Duration `json:"prior_level"`   // median of up to levelWindow runs before the change
	CurrentLevel Duration `json:"current_level"` // median of the last currentWindow runs
	PctChange    float64  `json:"pct_change"`
	Direction    string   `json:"direction"`
	PValue       float64  `json:"p_value"`
	QValue       float64  `json:"q_value"` // BH-adjusted p across all CPs in the analysis
	// CommitSHA is the head commit of the run where the shift starts. When the
	// default branch is known it is that of the first run on the branch at or
	// after the shift, CommitBranch names the branch, and both are empty when
	// the job did not run on it again.
	CommitSHA      string    `json:"commit_sha"`
	CommitBranch   string    `json:"commit_branch,omitempty"`
	Date           time.Time `json:"date"`
	PostChangeRuns int       `json:"post_change_runs"`
	PostChangeCV   float64   `json:"post_change_cv"`
	Persistence    string    `json:"persistence"`
	OverlapRatio   float64   `json:"overlap_ratio"` // fraction of after-points within before-segment's IQR (0-1)
	Category       string    `json:"category,omitempty"`
	// Slowdowns is set on a regression that stands for several consecutive
	// slowdowns: the levels span them all, the commit is the largest one's.
	Slowdowns int `json:"slowdowns,omitempty"`
	// OtherJobs is set on a step regression that stands for the same step
	// getting slower in other jobs at about the same time.
	OtherJobs []JobRef `json:"other_jobs,omitempty"`
	// Commit context, enriched post-analysis for regressions (F2/F5):
	CommitFilesChanged int    `json:"commit_files_changed,omitempty"`
	CommitAdditions    int    `json:"commit_additions,omitempty"`
	CommitDeletions    int    `json:"commit_deletions,omitempty"`
	CommitKind         string `json:"commit_kind,omitempty"` // "ci-config" or "code"

	workflowID int64
}

// JobRef names a job by its workflow.
type JobRef struct {
	WorkflowName string `json:"workflow_name"`
	JobName      string `json:"job_name"`
}

// DetailType implements FindingDetail.
func (ChangePointDetail) DetailType() string { return TypeChangepoint }

// datedCommit is the date of a change point followed by the commit it names,
// if any.
func datedCommit(date time.Time, commit, branch string) string {
	at := date.Format("2006-01-02")
	switch {
	case commit == "":
		return at
	case branch != "":
		return fmt.Sprintf("%s (first on %s at %s)", at, branch, commit[:min(8, len(commit))])
	}
	return fmt.Sprintf("%s (commit %s)", at, commit[:min(8, len(commit))])
}

// firstCommitOn is the head commit of the first of the runs made on the
// branch, or "" when none was. A pull request's run carries the name of the
// branch it comes from, which in a fork is often the default branch's.
func firstCommitOn(runs []*model.WorkflowRun, branch string) string {
	for _, run := range runs {
		if run.HeadBranch == branch && run.Event != "pull_request" && run.Event != "pull_request_target" {
			return run.HeadSHA
		}
	}
	return ""
}

// ChangePointAnalyzer detects the runs at which a job's or a step's duration shifted.
type ChangePointAnalyzer struct {
	// MinSegment is the fewest runs on either side of a change point (default: 5)
	MinSegment int
	// notableOnly drops shifts under the absolute floor before the
	// significance test, which is the costly part and cannot rescue them.
	notableOnly bool
}

// Name implements Analyzer.
func (ChangePointAnalyzer) Name() string { return TypeChangepoint }

const (
	minRunsForChangePoint = 10
	significanceAlpha     = 0.05
	highSignificanceAlpha = 0.01
	largeEffectPct        = 20.0
	meaningfulEffectPct   = 10.0
	// minAbsDeltaSeconds is the minimum absolute change in seconds for a
	// changepoint to be considered notable. A 5s→6s job is 20% slower but
	// not worth investigating.
	minAbsDeltaSeconds = 10.0
	// levelWindow is how many runs back a level is read from.
	levelWindow = 30
	// currentWindow is how many of the latest runs give the level a series
	// ends at.
	currentWindow = 10
)

// Analyze implements Analyzer.
func (c ChangePointAnalyzer) Analyze(_ context.Context, ac *AnalysisContext) ([]Finding, error) {
	// With a lead, the series start before the window; without one they are
	// the shared chronological series (see AnalysisContext.JobSeries).
	full := ac
	if len(ac.Lead.Details) > 0 {
		full = &AnalysisContext{Details: slices.Concat(ac.Lead.Details, ac.Details)}
	}
	if len(full.Details) < minRunsForChangePoint {
		return nil, nil
	}

	var findings []Finding

	series := full.JobSeries()
	for _, jk := range sortedJobKeys(series) {
		js := series[jk]
		runs := make([]*model.WorkflowRun, len(js.Refs))
		for i, ref := range js.Refs {
			runs[i] = &full.Details[ref.DetailIdx].Run
		}
		findings = append(findings, c.detect(TypeChangepoint, ac.WorkflowName(jk.WorkflowID),
			&changeSeries{workflowID: jk.WorkflowID, job: jk.Job, durations: js.Durations, runs: runs, since: ac.Lead.Since, defaultBranch: ac.DefaultBranch})...)
	}

	return findings, nil
}

// changeSeries is one job's or step's durations in run order; runs[i] is the
// run sample i came from.
type changeSeries struct {
	workflowID int64
	job, step  string
	durations  []float64 // seconds
	runs       []*model.WorkflowRun
	// since is where the window starts; a change point before it is found,
	// so the levels of later ones are right, and not reported.
	since time.Time
	// defaultBranch, when known, is where a change point's commit is taken from.
	defaultBranch string
}

func (s *changeSeries) title(direction string) string {
	if s.step != "" {
		return fmt.Sprintf("Performance %s in step %q of job %q", direction, s.step, s.job)
	}
	return fmt.Sprintf("Performance %s in job %q", direction, s.job)
}

func (c ChangePointAnalyzer) detect(findingType, wfName string, s *changeSeries) []Finding {
	minSeg := c.MinSegment
	if minSeg == 0 {
		minSeg = 5
	}
	if len(s.durations) < 2*minSeg {
		return nil
	}

	var findings []Finding

	cps := stats.DetectShifts(s.durations, minSeg)
	// A shift that was undone goes unseen until enough runs follow, so the
	// level the series ends at is read from its latest runs, not from the
	// last change point on.
	currentLevel := stats.Median(s.durations[max(0, len(s.durations)-currentWindow):])
	for cpIdx, cp := range cps {
		// The run where the change surfaced, for commit/date context
		run := s.runs[cp.Index]
		if run.CreatedAt.Before(s.since) {
			continue
		}
		commit, commitBranch := run.HeadSHA, ""
		if s.defaultBranch != "" {
			commit = firstCommitOn(s.runs[cp.Index:], s.defaultBranch)
			if commit != "" {
				commitBranch = s.defaultBranch
			}
		}

		// Both segments are bounded by the neighboring change points:
		// comparing the full prefix/suffix would mix levels from other
		// segments (a 5m→8m→5m series would report the speedup against a
		// 6.5m average instead of the 8m plateau) and make the p-value
		// test the wrong hypothesis. The level before reads at most
		// levelWindow runs back, so older history cannot move it.
		segStart := max(0, cp.Index-levelWindow)
		if cpIdx > 0 {
			segStart = max(segStart, cps[cpIdx-1].Index)
		}
		postChangeEnd := len(s.durations)
		if cpIdx+1 < len(cps) {
			postChangeEnd = cps[cpIdx+1].Index
		}
		before := s.durations[segStart:cp.Index]
		after := s.durations[cp.Index:postChangeEnd]

		// Segment levels are medians of the raw values. A mean would let
		// one extreme outlier manufacture a large "% change" out of a
		// flat level.
		beforeMean := stats.Median(before)
		afterMean := stats.Median(after)
		if c.notableOnly && math.Abs(afterMean-beforeMean) < minAbsDeltaSeconds {
			continue
		}

		// Significance on raw values: Mann-Whitney is rank-based, so a
		// single outlier has bounded influence. The RNG is seeded from
		// stable inputs so the Monte-Carlo permutation path yields the
		// same p-value on every invocation — unseeded, p-values near the
		// 0.05 boundary drifted ~5% between runs on identical data.
		_, pValue := stats.MannWhitneyURand(before, after, seededRNG(s.workflowID, s.job+s.step, cp.Index))
		pctChange := 0.0
		if beforeMean != 0 {
			pctChange = (afterMean - beforeMean) / beforeMean * 100
		}
		direction := DirectionSlowdown
		if pctChange < 0 {
			direction = DirectionSpeedup
		}

		// Persistence: how many runs after the change, how stable, did it revert?
		postSegment := after
		postChangeRuns := len(postSegment)
		postChangeCV := coefficientOfVariation(postSegment)
		persistence := classifyPersistence(postChangeRuns, minSeg, cps, cpIdx)

		// Overlap ratio: what fraction of after-points fall within the
		// before-segment's IQR? High overlap suggests the "shift" is
		// driven by a few outliers, not a genuine level change.
		overlapRatio := computeOverlapRatio(before, after)

		absDelta := math.Abs(afterMean - beforeMean)
		severity := classifyChangePoint(pValue, pctChange, absDelta)

		findings = append(findings, Finding{
			Type:     findingType,
			Severity: severity,
			Title:    s.title(direction),
			Description: fmt.Sprintf("%.0f%% change at %s, before: %s, after: %s (p=%.4f)",
				pctChange,
				datedCommit(run.CreatedAt, commit, commitBranch),
				(time.Duration(beforeMean * float64(time.Second))).Round(time.Second),
				(time.Duration(afterMean * float64(time.Second))).Round(time.Second),
				pValue),
			Detail: ChangePointDetail{
				workflowID:     s.workflowID,
				WorkflowName:   wfName,
				JobName:        s.job,
				StepName:       s.step,
				ChangeIdx:      cp.Index,
				BeforeMean:     Duration(beforeMean * float64(time.Second)),
				AfterMean:      Duration(afterMean * float64(time.Second)),
				PriorLevel:     Duration(priorLevel(s.durations, cp.Index, direction) * float64(time.Second)),
				CurrentLevel:   Duration(currentLevel * float64(time.Second)),
				PctChange:      pctChange,
				Direction:      direction,
				PValue:         pValue,
				CommitSHA:      commit,
				CommitBranch:   commitBranch,
				Date:           run.CreatedAt,
				PostChangeRuns: postChangeRuns,
				PostChangeCV:   postChangeCV,
				Persistence:    persistence,
				OverlapRatio:   overlapRatio,
			},
		})
	}

	return findings
}

// priorLevel is the median of up to levelWindow runs before idx. When two
// levels split those runs evenly, their mean is a level the series never
// had, so the middle run on the side the shift moves to is taken: a spell
// has to hold for over half the window to become the level.
func priorLevel(durations []float64, idx int, direction string) float64 {
	before := slices.Sorted(slices.Values(durations[max(0, idx-levelWindow):idx]))
	if len(before) == 0 {
		return 0
	}
	if direction == DirectionSlowdown {
		return before[len(before)/2]
	}
	return before[(len(before)-1)/2]
}

// seededRNG returns an RNG deterministically derived from the change point's
// identity, so permutation p-values are reproducible across invocations.
func seededRNG(workflowID int64, jobName string, cpIndex int) *rand.Rand {
	h := fnv.New64a()
	_, _ = h.Write([]byte(jobName))
	//nolint:gosec // deterministic seeding for reproducible statistics, not crypto
	return rand.New(rand.NewPCG(uint64(workflowID)^h.Sum64(), uint64(cpIndex)+1))
}

// computeOverlapRatio returns the fraction of after-segment points that fall
// within the before-segment's IQR (Q1 to Q3). A high ratio (>0.5) suggests
// the detected shift is driven by outliers, not a genuine level change.
func computeOverlapRatio(before, after []float64) float64 {
	if len(before) < 4 || len(after) == 0 {
		return 0
	}
	q1, q3, _ := stats.IQR(before)
	count := 0
	for _, v := range after {
		if v >= q1 && v <= q3 {
			count++
		}
	}
	return float64(count) / float64(len(after))
}

func coefficientOfVariation(data []float64) float64 {
	m := stats.Mean(data)
	if m == 0 {
		return 0
	}
	return stats.Stddev(data) / m
}

// classifyPersistence determines whether a change point is persistent, transient, or inconclusive.
//   - persistent: enough post-change runs and no subsequent revert detected
//   - transient: a subsequent change point reverses the direction
//   - inconclusive: too few post-change runs to tell
func classifyPersistence(postChangeRuns, minSeg int, cps []stats.ChangePoint, cpIdx int) string {
	if postChangeRuns < 2*minSeg {
		return "inconclusive"
	}
	// If there's a next change point that reverses direction, it's transient.
	if cpIdx+1 < len(cps) {
		current := cps[cpIdx]
		next := cps[cpIdx+1]
		if current.Direction != next.Direction {
			return "transient"
		}
	}
	return "persistent"
}

// classifyChangePoint determines severity based on statistical significance, effect size,
// and absolute duration delta. A 5s→6s job is 20% slower but not worth alerting on.
func classifyChangePoint(pValue, pctChange, absDeltaSeconds float64) string {
	if absDeltaSeconds < minAbsDeltaSeconds {
		return SeverityInfo
	}

	significant := pValue < significanceAlpha
	largeEffect := math.Abs(pctChange) >= largeEffectPct
	meaningfulEffect := math.Abs(pctChange) >= meaningfulEffectPct

	switch {
	case pValue < highSignificanceAlpha && largeEffect:
		return SeverityCritical
	case significant && meaningfulEffect:
		return SeverityWarning
	default:
		return SeverityInfo
	}
}
