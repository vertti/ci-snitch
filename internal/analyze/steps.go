package analyze

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/vertti/ci-snitch/internal/preprocess"
)

// StepTimingDetail contains step-level timing for a job.
type StepTimingDetail struct {
	WorkflowName string        `json:"workflow_name"`
	JobName      string        `json:"job_name"`
	TotalRuns    int           `json:"total_runs"`
	Steps        []StepSummary `json:"steps"`
}

// StepSummary holds timing stats for a single step.
type StepSummary struct {
	Name       string   `json:"name"`
	Runs       int      `json:"runs"`
	Median     Duration `json:"median"`
	P95        Duration `json:"p95"`
	PctOfJob   float64  `json:"pct_of_job"`
	Volatility float64  `json:"volatility"`
}

// DetailType implements FindingDetail.
func (StepTimingDetail) DetailType() string { return TypeSteps }

// StepAnalyzer identifies the slowest and most variable steps per job.
type StepAnalyzer struct {
	// TopN is the max number of steps to report per job (default: 3).
	TopN int
}

// Name implements Analyzer.
func (StepAnalyzer) Name() string { return TypeSteps }

const (
	minRunsForSteps   = 3
	defaultTopNSteps  = 3
	minStepDurationMs = 500 // ignore steps shorter than 500ms median
)

type stepAccum struct {
	durations []time.Duration
}

// Analyze implements Analyzer.
func (s StepAnalyzer) Analyze(_ context.Context, ac *AnalysisContext) ([]Finding, error) {
	if len(ac.Details) == 0 {
		return nil, nil
	}

	topN := s.TopN
	if topN == 0 {
		topN = defaultTopNSteps
	}

	// Collect step durations per (workflow, job, step)
	jobSteps := make(map[JobKey]map[string]*stepAccum)
	jobMedians := make(map[JobKey]time.Duration) // for pct-of-job calculation
	jobRuns := make(map[JobKey]int)

	for i := range ac.Details {
		wfID := ac.Details[i].Run.WorkflowID
		for j := range ac.Details[i].Jobs {
			jk := JobKey{wfID, ac.Details[i].Jobs[j].Name}
			jobRuns[jk]++

			if jobSteps[jk] == nil {
				jobSteps[jk] = make(map[string]*stepAccum)
			}
			for st := range ac.Details[i].Jobs[j].Steps {
				dur := ac.Details[i].Jobs[j].Steps[st].Duration()
				if dur <= 0 {
					continue
				}
				sa := jobSteps[jk][ac.Details[i].Jobs[j].Steps[st].Name]
				if sa == nil {
					sa = &stepAccum{}
					jobSteps[jk][ac.Details[i].Jobs[j].Steps[st].Name] = sa
				}
				sa.durations = append(sa.durations, dur)
			}
		}
	}

	// Collect job-level durations and compute medians
	jobDurs := make(map[JobKey][]time.Duration)
	for i := range ac.Details {
		for j := range ac.Details[i].Jobs {
			dur := ac.Details[i].Jobs[j].Duration()
			if dur > 0 {
				jk := JobKey{ac.Details[i].Run.WorkflowID, ac.Details[i].Jobs[j].Name}
				jobDurs[jk] = append(jobDurs[jk], dur)
			}
		}
	}
	for jk, durs := range jobDurs {
		slices.Sort(durs)
		jobMedians[jk] = percentile(durs, 50)
	}

	var findings []Finding
	for jk, steps := range jobSteps {
		if jobRuns[jk] < minRunsForSteps {
			continue
		}
		wfName := ac.WorkflowName(jk.WorkflowID)
		jobMed := jobMedians[jk]

		summaries := summarizeSteps(steps, jobMed)

		if len(summaries) == 0 {
			continue
		}

		// Sort by median descending (slowest first)
		slices.SortFunc(summaries, func(a, b StepSummary) int {
			return cmp.Or(cmp.Compare(b.Median, a.Median), cmp.Compare(a.Name, b.Name))
		})

		// Keep top N
		if len(summaries) > topN {
			summaries = summaries[:topN]
		}

		findings = append(findings, Finding{
			Type:     TypeSteps,
			Severity: SeverityInfo,
			Title:    fmt.Sprintf("Slowest steps in %s / %s", wfName, jk.Job),
			Description: fmt.Sprintf("Top %d steps by duration (of %d runs)",
				len(summaries), jobRuns[jk]),
			Detail: StepTimingDetail{
				WorkflowName: wfName,
				JobName:      jk.Job,
				TotalRuns:    jobRuns[jk],
				Steps:        summaries,
			},
		})
	}

	// Precompute median per (workflow, job) for O(1) sort comparisons —
	// same-named jobs in different workflows must not share an entry.
	medianByJob := make(map[wfJobName]time.Duration)
	for jk, med := range jobMedians {
		medianByJob[wfJobName{ac.WorkflowName(jk.WorkflowID), jk.Job}] = med
	}

	// Sort findings by job median descending (slowest jobs first)
	slices.SortFunc(findings, func(a, b Finding) int {
		ad, _ := a.Detail.(StepTimingDetail)
		bd, _ := b.Detail.(StepTimingDetail)
		return cmp.Or(cmp.Compare(
			medianByJob[wfJobName{bd.WorkflowName, bd.JobName}],
			medianByJob[wfJobName{ad.WorkflowName, ad.JobName}]), byTitle(&a, &b))
	})

	return findings, nil
}

func summarizeSteps(steps map[string]*stepAccum, jobMed time.Duration) []StepSummary {
	var summaries []StepSummary
	for name, sa := range steps {
		if len(sa.durations) < minRunsForSteps {
			continue
		}
		slices.Sort(sa.durations)
		med := percentile(sa.durations, 50)
		if med.Milliseconds() < minStepDurationMs {
			continue
		}
		p95 := percentile(sa.durations, 95)

		pctOfJob := 0.0
		if jobMed > 0 {
			pctOfJob = float64(med) / float64(jobMed) * 100
		}
		vol := 0.0
		if med > 0 {
			vol = float64(p95) / float64(med)
		}

		summaries = append(summaries, StepSummary{
			Name:       name,
			Runs:       len(sa.durations),
			Median:     Duration(med),
			P95:        Duration(p95),
			PctOfJob:   pctOfJob,
			Volatility: vol,
		})
	}
	return summaries
}

// StepTotal is the time one step name took, summed over every workflow, job and conclusion.
type StepTotal struct {
	Name         string   `json:"name"`
	Total        Duration `json:"total"`
	Runs         int      `json:"runs"`
	Jobs         int      `json:"jobs"`
	Workflows    int      `json:"workflows"`
	PctOfJobTime float64  `json:"pct_of_job_time"`
}

const maxStepTotals = 10

func stepTotals(ac *AnalysisContext) []StepTotal {
	type accum struct {
		total     time.Duration
		runs      int
		jobs      map[JobKey]struct{}
		workflows map[int64]struct{}
	}
	steps := make(map[string]*accum)
	var jobTime time.Duration
	for i := range ac.AllDetails {
		wfID := ac.AllDetails[i].Run.WorkflowID
		for j := range ac.AllDetails[i].Jobs {
			job := &ac.AllDetails[i].Jobs[j]
			jobTime += max(job.Duration(), 0)
			baseJob, _ := preprocess.ParseMatrixJobName(job.Name)
			for st := range job.Steps {
				dur := job.Steps[st].Duration()
				if dur <= 0 {
					continue
				}
				a := steps[job.Steps[st].Name]
				if a == nil {
					a = &accum{jobs: make(map[JobKey]struct{}), workflows: make(map[int64]struct{})}
					steps[job.Steps[st].Name] = a
				}
				a.total += dur
				a.runs++
				a.jobs[JobKey{wfID, baseJob}] = struct{}{}
				a.workflows[wfID] = struct{}{}
			}
		}
	}

	totals := make([]StepTotal, 0, len(steps))
	for name, a := range steps {
		st := StepTotal{Name: name, Total: Duration(a.total), Runs: a.runs, Jobs: len(a.jobs), Workflows: len(a.workflows)}
		if jobTime > 0 {
			st.PctOfJobTime = float64(a.total) * 100 / float64(jobTime)
		}
		totals = append(totals, st)
	}
	slices.SortFunc(totals, func(a, b StepTotal) int {
		return cmp.Or(cmp.Compare(b.Total, a.Total), cmp.Compare(a.Name, b.Name))
	})
	return totals[:min(maxStepTotals, len(totals))]
}
