package analyze

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/vertti/ci-snitch/internal/model"
	"github.com/vertti/ci-snitch/internal/preprocess"
)

// Overview says where the job time of the window went, in runner hours per week.
type Overview struct {
	Weeks              float64       `json:"weeks"`
	RunnerHoursPerWeek float64       `json:"runner_hours_per_week"`
	Rows               []OverviewRow `json:"rows"`
	// Other folds the rows that each hold under 1% of the job time.
	Other     *OverviewShare `json:"other,omitempty"`
	Cancelled OverviewShare  `json:"cancelled"`
	Failed    OverviewShare  `json:"failed"`
}

// OverviewRow is one workflow, or one job group of a workflow that holds
// over half of all job time.
type OverviewRow struct {
	Workflow    string  `json:"workflow"`
	JobGroup    string  `json:"job_group,omitempty"`
	RunsPerWeek float64 `json:"runs_per_week"`
	// Typical and Slow are the median and p95 wall-clock of successful runs.
	Typical            Duration `json:"typical"`
	Slow               Duration `json:"slow"`
	RunnerHoursPerWeek float64  `json:"runner_hours_per_week"`
	PctOfJobTime       float64  `json:"pct_of_job_time"`
}

// OverviewShare is a part of the job time that is not a row of its own.
type OverviewShare struct {
	Rows               int     `json:"rows,omitempty"`
	RunnerHoursPerWeek float64 `json:"runner_hours_per_week"`
	PctOfJobTime       float64 `json:"pct_of_job_time"`
}

const (
	overviewSplitShare = 0.5
	overviewFoldShare  = 0.01
)

type overviewKey struct {
	workflowID int64
	jobGroup   string
}

// jobGroup is the calling job of a reusable workflow, otherwise the job
// name, in both cases without matrix values.
func jobGroup(jobName string) string {
	caller, _, _ := strings.Cut(jobName, " / ")
	base, _ := preprocess.ParseMatrixJobName(caller)
	return base
}

// BuildOverview ranks workflows by job time over every run in all; successful
// holds the runs whose wall-clock is typical of the workflow.
func BuildOverview(successful, all []model.RunDetail, workflowNames map[int64]string, since time.Time) *Overview {
	jobTime := make(map[overviewKey]time.Duration)
	runs := make(map[overviewKey]int)
	var total, cancelled, failed time.Duration
	var first, last time.Time
	for i := range all {
		run := &all[i].Run
		if first.IsZero() || run.CreatedAt.Before(first) {
			first = run.CreatedAt
		}
		if run.CreatedAt.After(last) {
			last = run.CreatedAt
		}
		workflow := overviewKey{workflowID: run.WorkflowID}
		var runTime time.Duration
		for group, span := range groupSpans(all[i].Jobs) {
			key := overviewKey{run.WorkflowID, group}
			jobTime[key] += span.jobTime
			runs[key]++
			runTime += span.jobTime
		}
		if runTime == 0 {
			continue
		}
		jobTime[workflow] += runTime
		runs[workflow]++
		total += runTime
		switch run.Conclusion {
		case conclusionSuccess, "neutral":
		case "cancelled":
			cancelled += runTime
		default:
			failed += runTime
		}
	}
	if total == 0 {
		return nil
	}

	if since.IsZero() || since.After(first) {
		since = first
	}
	weeks := max(last.Sub(since), 24*time.Hour).Hours() / (7 * 24)
	share := func(d time.Duration) OverviewShare {
		return OverviewShare{RunnerHoursPerWeek: d.Hours() / weeks, PctOfJobTime: 100 * float64(d) / float64(total)}
	}

	split := make(map[int64]bool)
	for key, d := range jobTime {
		if key.jobGroup == "" && float64(d) > overviewSplitShare*float64(total) {
			split[key.workflowID] = true
		}
	}
	wallClock := overviewWallClock(successful, split)

	o := &Overview{Weeks: weeks, RunnerHoursPerWeek: total.Hours() / weeks, Cancelled: share(cancelled), Failed: share(failed)}
	var folded time.Duration
	for key, d := range jobTime {
		if (key.jobGroup != "") != split[key.workflowID] {
			continue
		}
		if float64(d) < overviewFoldShare*float64(total) {
			if o.Other == nil {
				o.Other = &OverviewShare{}
			}
			o.Other.Rows++
			folded += d
			continue
		}
		durations := wallClock[key]
		slices.Sort(durations)
		s := share(d)
		o.Rows = append(o.Rows, OverviewRow{
			Workflow: overviewWorkflowName(workflowNames, key.workflowID), JobGroup: key.jobGroup,
			RunsPerWeek: float64(runs[key]) / weeks,
			Typical:     Duration(percentile(durations, 50)), Slow: Duration(percentile(durations, 95)),
			RunnerHoursPerWeek: s.RunnerHoursPerWeek, PctOfJobTime: s.PctOfJobTime,
		})
	}
	if o.Other != nil {
		s := share(folded)
		o.Other.RunnerHoursPerWeek, o.Other.PctOfJobTime = s.RunnerHoursPerWeek, s.PctOfJobTime
	}
	slices.SortFunc(o.Rows, func(a, b OverviewRow) int {
		return cmp.Or(cmp.Compare(b.RunnerHoursPerWeek, a.RunnerHoursPerWeek),
			cmp.Compare(a.Workflow, b.Workflow), cmp.Compare(a.JobGroup, b.JobGroup))
	})
	return o
}

func overviewWorkflowName(names map[int64]string, id int64) string {
	ac := AnalysisContext{WorkflowNames: names}
	return ac.WorkflowName(id)
}

type groupSpan struct {
	jobTime    time.Duration
	start, end time.Time
}

// groupSpans sums the jobs of one run per job group; jobs that never ran are left out.
func groupSpans(jobs []model.Job) map[string]groupSpan {
	spans := make(map[string]groupSpan)
	for i := range jobs {
		d := jobs[i].Duration()
		if d <= 0 {
			continue
		}
		group := jobGroup(jobs[i].Name)
		s := spans[group]
		s.jobTime += d
		if s.start.IsZero() || jobs[i].StartedAt.Before(s.start) {
			s.start = jobs[i].StartedAt
		}
		if jobs[i].CompletedAt.After(s.end) {
			s.end = jobs[i].CompletedAt
		}
		spans[group] = s
	}
	return spans
}

// overviewWallClock collects, per row, the wall-clock of each successful run:
// the run's own for a workflow, first job start to last job end for a job
// group of a split workflow.
func overviewWallClock(successful []model.RunDetail, split map[int64]bool) map[overviewKey][]time.Duration {
	wallClock := make(map[overviewKey][]time.Duration)
	for i := range successful {
		run := &successful[i].Run
		if !split[run.WorkflowID] {
			if d := run.Duration(); d > 0 {
				key := overviewKey{workflowID: run.WorkflowID}
				wallClock[key] = append(wallClock[key], d)
			}
			continue
		}
		for group, span := range groupSpans(successful[i].Jobs) {
			key := overviewKey{run.WorkflowID, group}
			wallClock[key] = append(wallClock[key], span.end.Sub(span.start))
		}
	}
	return wallClock
}
