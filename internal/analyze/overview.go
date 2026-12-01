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
// name, in both cases without matrix values. A job named by its matrix
// values alone keeps its name.
func jobGroup(jobName string) string {
	caller, _, _ := strings.Cut(jobName, " / ")
	if base, _ := preprocess.ParseMatrixJobName(caller); base != "" {
		return base
	}
	return caller
}

// overviewTotals is the job time and the number of runs behind one row.
type overviewTotals struct {
	jobTime time.Duration
	runs    int
}

// BuildOverview ranks workflows by job time over every run in all that
// executed, as rates over the window from since to until. The wall-clock of
// a row comes from the successful runs among successful.
func BuildOverview(successful, all []model.RunDetail, workflowNames map[int64]string, since, until time.Time) *Overview {
	workflows := make(map[int64]*overviewTotals)
	groups := make(map[overviewKey]*overviewTotals)
	var total, cancelled, failed time.Duration
	for i := range all {
		run := &all[i].Run
		if run.Conclusion == conclusionSkipped {
			continue
		}
		if since.IsZero() || run.CreatedAt.Before(since) {
			since = run.CreatedAt
		}
		workflow := workflows[run.WorkflowID]
		if workflow == nil {
			workflow = &overviewTotals{}
			workflows[run.WorkflowID] = workflow
		}
		workflow.runs++
		var runTime time.Duration
		for name, span := range groupSpans(all[i].Jobs) {
			key := overviewKey{run.WorkflowID, name}
			group := groups[key]
			if group == nil {
				group = &overviewTotals{}
				groups[key] = group
			}
			group.runs++
			group.jobTime += span.jobTime
			runTime += span.jobTime
		}
		workflow.jobTime += runTime
		total += runTime
		switch run.Conclusion {
		case conclusionSuccess, "neutral":
		case "cancelled":
			cancelled += runTime
		default:
			failed += runTime
		}
	}
	weeks := until.Sub(since).Hours() / (7 * 24)
	if total == 0 || weeks <= 0 {
		return nil
	}
	share := func(d time.Duration) OverviewShare {
		return OverviewShare{RunnerHoursPerWeek: d.Hours() / weeks, PctOfJobTime: 100 * float64(d) / float64(total)}
	}

	rows := make(map[overviewKey]*overviewTotals)
	split := make(map[int64]bool)
	for id, workflow := range workflows {
		if float64(workflow.jobTime) > overviewSplitShare*float64(total) {
			split[id] = true
			continue
		}
		rows[overviewKey{workflowID: id}] = workflow
	}
	for key, group := range groups {
		if split[key.workflowID] {
			rows[key] = group
		}
	}
	wallClock := overviewWallClock(successful, split)

	o := &Overview{Weeks: weeks, RunnerHoursPerWeek: total.Hours() / weeks, Cancelled: share(cancelled), Failed: share(failed)}
	var folded time.Duration
	for key, row := range rows {
		if float64(row.jobTime) < overviewFoldShare*float64(total) {
			if o.Other == nil {
				o.Other = &OverviewShare{}
			}
			o.Other.Rows++
			folded += row.jobTime
			continue
		}
		durations := wallClock[key]
		slices.Sort(durations)
		s := share(row.jobTime)
		o.Rows = append(o.Rows, OverviewRow{
			Workflow: overviewWorkflowName(workflowNames, key.workflowID), JobGroup: key.jobGroup,
			RunsPerWeek: float64(row.runs) / weeks,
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

// groupSpans sums the jobs of one run per job group. A group whose jobs were
// all skipped is left out; one that ran without timestamps has no job time.
func groupSpans(jobs []model.Job) map[string]groupSpan {
	spans := make(map[string]groupSpan)
	for i := range jobs {
		if jobs[i].Conclusion == conclusionSkipped {
			continue
		}
		group := jobGroup(jobs[i].Name)
		s := spans[group]
		if d := jobs[i].Duration(); d > 0 {
			s.jobTime += d
			if s.start.IsZero() || jobs[i].StartedAt.Before(s.start) {
				s.start = jobs[i].StartedAt
			}
			if jobs[i].CompletedAt.After(s.end) {
				s.end = jobs[i].CompletedAt
			}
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
		if run.Conclusion != conclusionSuccess {
			continue
		}
		if !split[run.WorkflowID] {
			if d := successful[i].Duration(); d > 0 {
				key := overviewKey{workflowID: run.WorkflowID}
				wallClock[key] = append(wallClock[key], d)
			}
			continue
		}
		for group, span := range groupSpans(successful[i].Jobs) {
			if span.jobTime > 0 {
				key := overviewKey{run.WorkflowID, group}
				wallClock[key] = append(wallClock[key], span.end.Sub(span.start))
			}
		}
	}
	return wallClock
}
