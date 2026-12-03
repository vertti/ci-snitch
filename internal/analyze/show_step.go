package analyze

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/vertti/ci-snitch/internal/diag"
	"github.com/vertti/ci-snitch/internal/model"
)

// StepView is one step name in every job it runs in, as `show` prints it.
type StepView struct {
	Kind string `json:"kind"`
	Step string `json:"step"`
	// Runs counts the runs the step executed in; a job row counts executions.
	Runs   int          `json:"runs"`
	Jobs   []StepJobRow `json:"jobs"`
	Total  StepJobRow   `json:"total"`
	WhatIf []WhatIf     `json:"what_if"`
	Links  []RunLink    `json:"links"`
	// WaitingUnavailable says why WhatIf has no waiting, when it has none.
	WaitingUnavailable string            `json:"waiting_unavailable,omitempty"`
	Meta               ResultMeta        `json:"meta"`
	Diagnostics        []diag.Diagnostic `json:"diagnostics"`
}

// Diags implements View.
func (v *StepView) Diags() []diag.Diagnostic { return v.Diagnostics }

// StepJobRow is a step in one job, its matrix shards together, or in all of
// them for the total. Runs counts every execution; Typical, Slow and the
// share over twice the typical come from successful runs.
type StepJobRow struct {
	WorkflowID          int64    `json:"-"`
	Workflow            string   `json:"workflow,omitempty"`
	Job                 string   `json:"job,omitempty"`
	Runs                int      `json:"runs"`
	Typical             Duration `json:"typical"`
	Slow                Duration `json:"slow"`
	PctOverTwiceTypical float64  `json:"pct_over_twice_typical"`
	RunnerHoursPerWeek  float64  `json:"runner_hours_per_week"`
}

type stepSamples struct {
	runs      int
	time      time.Duration
	durations []time.Duration
}

// BuildStepView describes the step named step in every job of the runs
// created from since up to until.
func BuildStepView(step string, workflowNames map[int64]string, successful, all []model.RunDetail, since, until time.Time, pw *PushWait) *StepView {
	inWindow := func(run *model.WorkflowRun) bool {
		return !run.CreatedAt.Before(since) && run.CreatedAt.Before(until)
	}
	perJob := make(map[JobKey]*stepSamples)
	var total stepSamples
	runs := make(map[int64]bool)
	sample := func(details []model.RunDetail, keep func(*model.WorkflowRun) bool, add func(*stepSamples, time.Duration), ran map[int64]bool) {
		for i := range details {
			d := &details[i]
			if !keep(&d.Run) {
				continue
			}
			for k := range d.Jobs {
				j := &d.Jobs[k]
				if j.Conclusion == conclusionSkipped {
					continue
				}
				for n := range j.Steps {
					st := &j.Steps[n]
					if st.Name != step || st.StartedAt.IsZero() || st.Conclusion == conclusionSkipped {
						continue
					}
					key := JobKey{WorkflowID: d.Run.WorkflowID, Job: JobBase(j.Name)}
					if perJob[key] == nil {
						perJob[key] = &stepSamples{}
					}
					add(perJob[key], st.Duration())
					add(&total, st.Duration())
					ran[d.Run.ID] = true
				}
			}
		}
	}
	sample(all, inWindow, func(s *stepSamples, d time.Duration) { s.runs++; s.time += d }, runs)
	sample(successful, succeededIn(inWindow), func(s *stepSamples, d time.Duration) { s.durations = append(s.durations, d) }, map[int64]bool{})
	weeks := until.Sub(since).Hours() / (7 * 24)
	v := &StepView{Kind: "step", Step: step, Runs: len(runs), Total: total.row(weeks)}
	for key, s := range perJob {
		row := s.row(weeks)
		row.WorkflowID, row.Workflow, row.Job = key.WorkflowID, workflowNames[key.WorkflowID], key.Job
		v.Jobs = append(v.Jobs, row)
	}
	slices.SortFunc(v.Jobs, func(a, b StepJobRow) int {
		return cmp.Or(cmp.Compare(b.RunnerHoursPerWeek, a.RunnerHoursPerWeek), cmp.Compare(a.Workflow, b.Workflow), cmp.Compare(a.Job, b.Job), cmp.Compare(a.WorkflowID, b.WorkflowID))
	})
	// A step cut in every job of a workflow shortens the workflow by at most
	// its longest typical time there.
	typicalIn := make(map[int64]time.Duration)
	for _, row := range v.Jobs {
		typicalIn[row.WorkflowID] = max(typicalIn[row.WorkflowID], time.Duration(row.Typical))
	}
	v.WhatIf = whatIf(v.Total.RunnerHoursPerWeek, typicalIn, func(run int64) bool { return runs[run] }, pw, weeks)
	v.Links = runLinks(stepExecutions(step, successful, succeededIn(inWindow)))
	return v
}

func (s *stepSamples) row(weeks float64) StepJobRow {
	slices.Sort(s.durations)
	typical := percentile(s.durations, 50)
	over := 0
	for _, d := range s.durations {
		if d > 2*typical {
			over++
		}
	}
	row := StepJobRow{
		Runs: s.runs, Typical: Duration(typical), Slow: Duration(percentile(s.durations, 95)),
		RunnerHoursPerWeek: s.time.Hours() / weeks,
	}
	if len(s.durations) > 0 {
		row.PctOverTwiceTypical = 100 * float64(over) / float64(len(s.durations))
	}
	return row
}

// WorkflowIDs is the workflows the step ran in.
func (v *StepView) WorkflowIDs() []int64 {
	set := make(map[int64]bool)
	for _, row := range v.Jobs {
		set[row.WorkflowID] = true
	}
	return slices.Sorted(maps.Keys(set))
}

// stepExecutions is each execution of the step in the runs keep passes, with
// its run and job.
func stepExecutions(step string, details []model.RunDetail, keep func(*model.WorkflowRun) bool) []runSample {
	var executions []runSample
	for i := range details {
		d := &details[i]
		if !keep(&d.Run) {
			continue
		}
		for k := range d.Jobs {
			j := &d.Jobs[k]
			for n := range j.Steps {
				if st := &j.Steps[n]; j.Conclusion != conclusionSkipped && st.Name == step && !st.StartedAt.IsZero() && st.Conclusion != conclusionSkipped {
					executions = append(executions, runSample{took: st.Duration(), run: d.Run.ID, job: j.ID, created: d.Run.CreatedAt})
				}
			}
		}
	}
	return executions
}
