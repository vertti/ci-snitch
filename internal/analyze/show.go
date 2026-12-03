package analyze

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/vertti/ci-snitch/internal/diag"
	"github.com/vertti/ci-snitch/internal/model"
	"github.com/vertti/ci-snitch/internal/preprocess"
)

// View is what `show` prints: a WorkflowView or a JobView.
type View interface {
	Diags() []diag.Diagnostic
}

// WorkflowView is one workflow as `show` prints it.
type WorkflowView struct {
	Kind     string `json:"kind"`
	Workflow string `json:"workflow"`
	Path     string `json:"path"`
	// Jobs is the workflow's own overview: it holds all of its job time, so
	// its rows are job groups.
	Jobs       *Overview  `json:"jobs"`
	TypicalRun *Waterfall `json:"typical_run,omitempty"`
	Weeks      []WeekRow  `json:"weeks"`
	WhatIf     []WhatIf   `json:"what_if"`
	Links      []RunLink  `json:"links"`
	// WaitingUnavailable says why WhatIf has no waiting, when it has none.
	WaitingUnavailable string            `json:"waiting_unavailable,omitempty"`
	Meta               ResultMeta        `json:"meta"`
	Diagnostics        []diag.Diagnostic `json:"diagnostics"`
}

// Waterfall is one run with each job's start measured from the run's.
type Waterfall struct {
	RunID      int64          `json:"run_id"`
	CreatedAt  time.Time      `json:"created_at"`
	HeadBranch string         `json:"head_branch"`
	WallClock  Duration       `json:"wall_clock"`
	Jobs       []WaterfallJob `json:"jobs"`
}

// WaterfallJob is a job of a Waterfall.
type WaterfallJob struct {
	Name     string   `json:"name"`
	Start    Duration `json:"start"`
	Duration Duration `json:"duration"`
}

// WeekRow is a week of the window, counted from since; the last one ends
// with the window and can be shorter.
type WeekRow struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
	// Runs counts every run that executed; Typical and Slow are the median
	// and p95 wall-clock of the successful ones.
	Runs        int      `json:"runs"`
	Typical     Duration `json:"typical"`
	Slow        Duration `json:"slow"`
	RunnerHours float64  `json:"runner_hours"`
}

// BuildWorkflowView describes wf from its runs created from since up to
// until: successful as the analyzers time them, all as every run selected.
func BuildWorkflowView(wf model.Workflow, successful, all []model.RunDetail, since, until time.Time, pw *PushWait) *WorkflowView {
	v := &WorkflowView{
		Kind: "workflow", Workflow: wf.Name, Path: wf.Path,
		Jobs:       BuildOverview(successful, all, map[int64]string{wf.ID: wf.Name}, since, until),
		TypicalRun: typicalRun(successful, since, until),
	}
	for start := since; start.Before(until); start = start.AddDate(0, 0, 7) {
		end := start.AddDate(0, 0, 7)
		if end.After(until) {
			end = until
		}
		v.Weeks = append(v.Weeks, weekRow(wf.ID, successful, all, start, end))
	}
	var runnerHours float64
	typicalIn := make(map[int64]time.Duration)
	if v.Jobs != nil {
		runnerHours = v.Jobs.RunnerHoursPerWeek
	}
	if v.TypicalRun != nil {
		typicalIn[wf.ID] = time.Duration(v.TypicalRun.WallClock)
	}
	v.WhatIf = whatIf(runnerHours, typicalIn, nil, pw, weeksIn(since, until))
	var samples []runSample
	for _, d := range timedRuns(successful, since, until) {
		samples = append(samples, runSample{took: d.Duration(), run: d.Run.ID, created: d.Run.CreatedAt})
	}
	v.Links = runLinks(samples)
	return v
}

func weeksIn(since, until time.Time) float64 {
	return until.Sub(since).Hours() / (7 * 24)
}

func weekRow(workflowID int64, successful, all []model.RunDetail, start, end time.Time) WeekRow {
	inWeek := func(run *model.WorkflowRun) bool {
		return !run.CreatedAt.Before(start) && run.CreatedAt.Before(end)
	}
	sums := sumJobTime(all, inWeek)
	wallClock, _ := overviewWallClock(successful, nil, inWeek)
	durations := wallClock[overviewKey{workflowID: workflowID}]
	slices.Sort(durations)
	row := WeekRow{
		Start: start, End: end,
		Typical: Duration(percentile(durations, 50)), Slow: Duration(percentile(durations, 95)),
		RunnerHours: sums.total.Hours(),
	}
	if w := sums.workflows[workflowID]; w != nil {
		row.Runs = w.runs
	}
	return row
}

// timedRuns is the successful runs of the window that can be timed in full.
func timedRuns(successful []model.RunDetail, since, until time.Time) []*model.RunDetail {
	var runs []*model.RunDetail
	for i := range successful {
		d := &successful[i]
		if d.Run.Conclusion == conclusionSuccess && !d.Truncated && d.Duration() > 0 &&
			!d.Run.CreatedAt.Before(since) && d.Run.CreatedAt.Before(until) {
			runs = append(runs, d)
		}
	}
	return runs
}

// typicalRun is the successful run with the median wall-clock, the later of
// the two middle ones when their number is even.
func typicalRun(successful []model.RunDetail, since, until time.Time) *Waterfall {
	runs := timedRuns(successful, since, until)
	if len(runs) == 0 {
		return nil
	}
	slices.SortFunc(runs, func(a, b *model.RunDetail) int {
		return cmp.Or(cmp.Compare(a.Duration(), b.Duration()), a.Run.CreatedAt.Compare(b.Run.CreatedAt), cmp.Compare(a.Run.ID, b.Run.ID))
	})
	d := runs[len(runs)/2]
	w := &Waterfall{RunID: d.Run.ID, CreatedAt: d.Run.CreatedAt, HeadBranch: d.Run.HeadBranch, WallClock: Duration(d.Duration())}
	for i := range d.Jobs {
		job := &d.Jobs[i]
		if job.Duration() > 0 {
			w.Jobs = append(w.Jobs, WaterfallJob{Name: job.Name, Start: Duration(job.StartedAt.Sub(d.Run.StartedAt)), Duration: Duration(job.Duration())})
		}
	}
	slices.SortStableFunc(w.Jobs, func(a, b WaterfallJob) int {
		return cmp.Or(cmp.Compare(a.Start, b.Start), cmp.Compare(a.Name, b.Name))
	})
	return w
}

// Diags implements View.
func (v *WorkflowView) Diags() []diag.Diagnostic { return v.Diagnostics }

// JobView is one job of a workflow, its matrix shards together, as `show`
// prints it.
type JobView struct {
	Kind     string `json:"kind"`
	Workflow string `json:"workflow"`
	// Job is the job's name without matrix values.
	Job    string     `json:"job"`
	Shards []ShardRow `json:"shards"`
	Steps  []StepRow  `json:"steps"`
	Weeks  []WeekRow  `json:"weeks"`
	WhatIf []WhatIf   `json:"what_if"`
	Links  []RunLink  `json:"links"`
	// WaitingUnavailable says why WhatIf has no waiting, when it has none.
	WaitingUnavailable string            `json:"waiting_unavailable,omitempty"`
	Meta               ResultMeta        `json:"meta"`
	Diagnostics        []diag.Diagnostic `json:"diagnostics"`
}

// Diags implements View.
func (v *JobView) Diags() []diag.Diagnostic { return v.Diagnostics }

// ShardRow is one matrix variant of a job. Runs counts every run it executed
// in; Typical and Slow time it in successful runs.
type ShardRow struct {
	Name               string   `json:"name"`
	Runs               int      `json:"runs"`
	Typical            Duration `json:"typical"`
	Slow               Duration `json:"slow"`
	RunnerHoursPerWeek float64  `json:"runner_hours_per_week"`
}

// StepRow is one step name over every shard of a job in successful runs.
type StepRow struct {
	Name         string   `json:"name"`
	Runs         int      `json:"runs"`
	Typical      Duration `json:"typical"`
	Slow         Duration `json:"slow"`
	PctOfJobTime float64  `json:"pct_of_job_time"`
}

// JobBase is a job's name without its matrix values, taken from the caller
// and the called job of a reusable workflow alike; a name made of matrix
// values alone stays.
func JobBase(name string) string {
	parts := callPath(name)
	for i, part := range parts {
		if base, _ := preprocess.ParseMatrixJobName(part); base != "" {
			parts[i] = base
		}
	}
	return strings.Join(parts, " / ")
}

// callPath splits a job's name at the " / " between a reusable workflow's
// caller and the job it calls, but not inside matrix values.
func callPath(name string) []string {
	var parts []string
	depth, from := 0, 0
	for i := 0; i < len(name); i++ {
		switch {
		case name[i] == '(':
			depth++
		case name[i] == ')' && depth > 0:
			depth--
		case depth == 0 && strings.HasPrefix(name[i:], " / "):
			parts = append(parts, name[from:i])
			from = i + len(" / ")
			i = from - 1
		}
	}
	return append(parts, name[from:])
}

// BuildJobView describes the jobs of wf whose name without matrix values is
// job, from the runs created from since up to until.
func BuildJobView(wf model.Workflow, job string, successful, all []model.RunDetail, since, until time.Time, pw *PushWait) *JobView {
	v := &JobView{Kind: "job", Workflow: wf.Name, Job: job}
	inWindow := func(run *model.WorkflowRun) bool {
		return run.WorkflowID == wf.ID && !run.CreatedAt.Before(since) && run.CreatedAt.Before(until)
	}
	shardRuns := make(map[string]int)
	shardTime := make(map[string]time.Duration)
	for _, jobs := range jobsOf(all, job, inWindow) {
		for _, j := range jobs {
			shardRuns[j.Name]++
			shardTime[j.Name] += j.Duration()
		}
	}
	shardTimed := make(map[string][]time.Duration)
	steps := make(map[string][]time.Duration)
	// A step's share compares its time in timed jobs with theirs.
	timedSteps := make(map[string]time.Duration)
	var jobTime time.Duration
	for _, jobs := range jobsOf(successful, job, succeededIn(inWindow)) {
		for _, j := range jobs {
			if timed(j) {
				shardTimed[j.Name] = append(shardTimed[j.Name], j.Duration())
				jobTime += j.Duration()
			}
			for k := range j.Steps {
				if st := &j.Steps[k]; !st.StartedAt.IsZero() && st.Conclusion != conclusionSkipped {
					steps[st.Name] = append(steps[st.Name], st.Duration())
					if timed(j) {
						timedSteps[st.Name] += st.Duration()
					}
				}
			}
		}
	}
	weeks := until.Sub(since).Hours() / (7 * 24)
	for _, name := range slices.Sorted(maps.Keys(shardRuns)) {
		timed := shardTimed[name]
		slices.Sort(timed)
		v.Shards = append(v.Shards, ShardRow{
			Name: name, Runs: shardRuns[name], Typical: Duration(percentile(timed, 50)), Slow: Duration(percentile(timed, 95)),
			RunnerHoursPerWeek: shardTime[name].Hours() / weeks,
		})
	}
	v.Steps = jobStepRows(steps, timedSteps, jobTime)
	for start := since; start.Before(until); start = start.AddDate(0, 0, 7) {
		end := start.AddDate(0, 0, 7)
		if end.After(until) {
			end = until
		}
		v.Weeks = append(v.Weeks, jobWeekRow(job, successful, all, start, end, wf.ID))
	}
	window := jobWeekRow(job, successful, all, since, until, wf.ID)
	ran := make(map[int64]bool)
	for i := range all {
		d := &all[i]
		for k := range d.Jobs {
			if j := &d.Jobs[k]; started(j) && JobBase(j.Name) == job {
				ran[d.Run.ID] = true
			}
		}
	}
	v.WhatIf = whatIf(window.RunnerHours/weeks, map[int64]time.Duration{wf.ID: time.Duration(window.Typical)},
		func(run int64) bool { return ran[run] }, pw, weeks)
	v.Links = runLinks(jobSamples(job, successful, since, until, wf.ID))
	return v
}

// jobsOf is, per run that passes keep, its jobs named job without matrix
// values that started; runs where none started are left out.
func jobsOf(details []model.RunDetail, job string, keep func(*model.WorkflowRun) bool) [][]*model.Job {
	var out [][]*model.Job
	for i := range details {
		if !keep(&details[i].Run) {
			continue
		}
		var jobs []*model.Job
		for k := range details[i].Jobs {
			j := &details[i].Jobs[k]
			if started(j) && JobBase(j.Name) == job {
				jobs = append(jobs, j)
			}
		}
		if len(jobs) > 0 {
			out = append(out, jobs)
		}
	}
	return out
}

// started reports a job that was not skipped and has a start, its own or
// one of its steps'.
func started(j *model.Job) bool {
	if j.Conclusion == conclusionSkipped {
		return false
	}
	if !j.StartedAt.IsZero() {
		return true
	}
	for k := range j.Steps {
		if !j.Steps[k].StartedAt.IsZero() && j.Steps[k].Conclusion != conclusionSkipped {
			return true
		}
	}
	return false
}

// timed reports a job whose start and end are both known.
func timed(j *model.Job) bool {
	return !j.StartedAt.IsZero() && !j.CompletedAt.IsZero()
}

func succeededIn(inWindow func(*model.WorkflowRun) bool) func(*model.WorkflowRun) bool {
	return func(run *model.WorkflowRun) bool { return run.Conclusion == conclusionSuccess && inWindow(run) }
}

// span is the time from the first of jobs' starts to the last of their
// ends, over the jobs that are timed; false when none is.
func span(jobs []*model.Job) (time.Duration, bool) {
	var start, end time.Time
	for _, j := range jobs {
		if !timed(j) {
			continue
		}
		if start.IsZero() || j.StartedAt.Before(start) {
			start = j.StartedAt
		}
		if j.CompletedAt.After(end) {
			end = j.CompletedAt
		}
	}
	return max(0, end.Sub(start)), !start.IsZero()
}

// jobSamples is the job's span in each successful run, with the shard that
// ended last.
func jobSamples(job string, successful []model.RunDetail, since, until time.Time, workflowID int64) []runSample {
	var samples []runSample
	for i := range successful {
		d := &successful[i]
		if d.Run.WorkflowID != workflowID || d.Run.Conclusion != conclusionSuccess || d.Run.CreatedAt.Before(since) || !d.Run.CreatedAt.Before(until) {
			continue
		}
		var jobs []*model.Job
		for k := range d.Jobs {
			if j := &d.Jobs[k]; started(j) && JobBase(j.Name) == job {
				jobs = append(jobs, j)
			}
		}
		took, ok := span(jobs)
		if !ok {
			continue
		}
		var lastJob *model.Job
		for _, j := range jobs {
			if timed(j) && (lastJob == nil || cmp.Or(j.CompletedAt.Compare(lastJob.CompletedAt), cmp.Compare(j.ID, lastJob.ID)) > 0) {
				lastJob = j
			}
		}
		samples = append(samples, runSample{took: took, run: d.Run.ID, job: lastJob.ID, created: d.Run.CreatedAt})
	}
	return samples
}

func jobWeekRow(job string, successful, all []model.RunDetail, start, end time.Time, workflowID int64) WeekRow {
	inWeek := func(run *model.WorkflowRun) bool {
		return run.WorkflowID == workflowID && !run.CreatedAt.Before(start) && run.CreatedAt.Before(end)
	}
	row := WeekRow{Start: start, End: end}
	var runnerTime time.Duration
	for _, jobs := range jobsOf(all, job, inWeek) {
		row.Runs++
		for _, j := range jobs {
			runnerTime += j.Duration()
		}
	}
	var spans []time.Duration
	for _, jobs := range jobsOf(successful, job, succeededIn(inWeek)) {
		if d, ok := span(jobs); ok {
			spans = append(spans, d)
		}
	}
	slices.Sort(spans)
	row.Typical, row.Slow, row.RunnerHours = Duration(percentile(spans, 50)), Duration(percentile(spans, 95)), runnerTime.Hours()
	return row
}

// share is part as a percentage of whole, and 0 of nothing.
func share(part, whole time.Duration) float64 {
	if whole == 0 {
		return 0
	}
	return 100 * float64(part) / float64(whole)
}

// jobStepRows ranks step names by their total time, each with its time in
// timed jobs as a share of jobTime.
func jobStepRows(steps map[string][]time.Duration, timedSteps map[string]time.Duration, jobTime time.Duration) []StepRow {
	totals := make(map[string]time.Duration, len(steps))
	rows := make([]StepRow, 0, len(steps))
	for name, durations := range steps {
		slices.Sort(durations)
		for _, d := range durations {
			totals[name] += d
		}
		rows = append(rows, StepRow{
			Name: name, Runs: len(durations), Typical: Duration(percentile(durations, 50)), Slow: Duration(percentile(durations, 95)),
			PctOfJobTime: share(timedSteps[name], jobTime),
		})
	}
	slices.SortFunc(rows, func(a, b StepRow) int {
		return cmp.Or(cmp.Compare(totals[b.Name], totals[a.Name]), cmp.Compare(a.Name, b.Name))
	})
	return rows
}
