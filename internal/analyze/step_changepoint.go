package analyze

import (
	"cmp"
	"context"
	"slices"

	"github.com/vertti/ci-snitch/internal/model"
)

// StepChangePointAnalyzer reports steps that got slower and stayed slower.
// It reads every run, whatever its conclusion, and keeps the samples where
// the step itself succeeded: some steps only run in jobs that fail.
type StepChangePointAnalyzer struct{}

// Name implements Analyzer.
func (StepChangePointAnalyzer) Name() string { return TypeStepChangepoint }

type stepKey struct {
	workflowID int64
	job, step  string
}

// Analyze implements Analyzer.
func (StepChangePointAnalyzer) Analyze(_ context.Context, ac *AnalysisContext) ([]Finding, error) {
	series := stepSeries(slices.Concat(ac.Lead.AllDetails, ac.AllDetails))
	keys := make([]stepKey, 0, len(series))
	for k := range series {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b stepKey) int {
		return cmp.Or(cmp.Compare(a.workflowID, b.workflowID), cmp.Compare(a.job, b.job), cmp.Compare(a.step, b.step))
	})

	var findings []Finding
	for _, k := range keys {
		series[k].since = ac.Lead.Since
		series[k].defaultBranch = ac.DefaultBranch
		findings = append(findings, ChangePointAnalyzer{notableOnly: true}.detect(TypeStepChangepoint, ac.WorkflowName(k.workflowID), series[k])...)
	}
	return findings, nil
}

// stepSeries collects, per (workflow, job, step name), the time the step took
// in each job run where it succeeded, in run order. Steps that share a name
// within a job count as one.
func stepSeries(details []model.RunDetail) map[stepKey]*changeSeries {
	order := make([]int, len(details))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return details[a].Run.CreatedAt.Compare(details[b].Run.CreatedAt)
	})

	series := make(map[stepKey]*changeSeries)
	for _, di := range order {
		run := &details[di].Run
		for j := range details[di].Jobs {
			job := &details[di].Jobs[j]
			seconds := make(map[string]float64)
			for st := range job.Steps {
				step := &job.Steps[st]
				if step.Conclusion != conclusionSuccess {
					seconds[step.Name] = -1
				}
				if seconds[step.Name] >= 0 {
					seconds[step.Name] += step.Duration().Seconds()
				}
			}
			for name, dur := range seconds {
				if dur <= 0 {
					continue
				}
				k := stepKey{run.WorkflowID, job.Name, name}
				s := series[k]
				if s == nil {
					s = &changeSeries{workflowID: run.WorkflowID, job: job.Name, step: name}
					series[k] = s
				}
				s.durations = append(s.durations, dur)
				s.runs = append(s.runs, run)
			}
		}
	}
	return series
}
