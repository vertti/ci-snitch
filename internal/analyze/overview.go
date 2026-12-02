package analyze

import (
	"cmp"
	"maps"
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

	// workflows holds every workflow's time before rows are split or folded,
	// and until is where the window ends; the shortlist reads both.
	workflows []workflowHours
	until     time.Time
}

// workflowHours is one workflow's runner time, and its time in failed runs.
type workflowHours struct {
	id                          int64
	workflow                    string
	hoursPerWeek, failedPerWeek float64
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
	// Queue is how long the workflow's successful first attempts waited for
	// their first job. Rows that stand for a job group have none.
	Queue *QueueStats `json:"queue,omitempty"`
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
	jobTime, failed time.Duration
	runs            int
}

// BuildOverview ranks workflows by job time over every run in all that
// executed and was created from since up to until, as rates over that
// window. The wall-clock of a row comes from the successful runs among
// successful. A zero since stands for the earliest run.
func BuildOverview(successful, all []model.RunDetail, workflowNames map[int64]string, since, until time.Time) *Overview {
	if since.IsZero() {
		for i := range all {
			if created := all[i].Run.CreatedAt; since.IsZero() || created.Before(since) {
				since = created
			}
		}
	}
	inWindow := func(run *model.WorkflowRun) bool {
		return !run.CreatedAt.Before(since) && run.CreatedAt.Before(until)
	}

	sums := sumJobTime(all, inWindow)
	weeks := until.Sub(since).Hours() / (7 * 24)
	if sums.total == 0 || weeks <= 0 {
		return nil
	}
	share := func(d time.Duration) OverviewShare {
		return OverviewShare{RunnerHoursPerWeek: d.Hours() / weeks, PctOfJobTime: 100 * float64(d) / float64(sums.total)}
	}

	rows := make(map[overviewKey]*overviewTotals)
	split := make(map[int64]bool)
	for id, workflow := range sums.workflows {
		if float64(workflow.jobTime) > overviewSplitShare*float64(sums.total) {
			split[id] = true
			continue
		}
		rows[overviewKey{workflowID: id}] = workflow
	}
	for key, group := range sums.groups {
		if split[key.workflowID] {
			rows[key] = group
		}
	}
	wallClock, waits := overviewWallClock(successful, split, inWindow)

	o := &Overview{Weeks: weeks, RunnerHoursPerWeek: sums.total.Hours() / weeks, Cancelled: share(sums.cancelled), Failed: share(sums.failed)}
	var folded time.Duration
	for _, key := range slices.SortedFunc(maps.Keys(rows), func(a, b overviewKey) int {
		return cmp.Or(cmp.Compare(a.workflowID, b.workflowID), cmp.Compare(a.jobGroup, b.jobGroup))
	}) {
		row := rows[key]
		if float64(row.jobTime) < overviewFoldShare*float64(sums.total) {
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
		var queue *QueueStats
		if waited := waits[key]; len(waited) > 0 {
			slices.Sort(waited)
			queue = &QueueStats{Median: Duration(percentile(waited, 50)), P95: Duration(percentile(waited, 95))}
		}
		o.Rows = append(o.Rows, OverviewRow{
			Workflow: overviewWorkflowName(workflowNames, key.workflowID), JobGroup: key.jobGroup,
			RunsPerWeek: float64(row.runs) / weeks,
			Typical:     Duration(percentile(durations, 50)), Slow: Duration(percentile(durations, 95)),
			RunnerHoursPerWeek: s.RunnerHoursPerWeek, PctOfJobTime: s.PctOfJobTime,
			Queue: queue,
		})
	}
	o.until = until
	for _, id := range slices.Sorted(maps.Keys(sums.workflows)) {
		w := sums.workflows[id]
		o.workflows = append(o.workflows, workflowHours{id, overviewWorkflowName(workflowNames, id), w.jobTime.Hours() / weeks, w.failed.Hours() / weeks})
	}
	if o.Other != nil {
		s := share(folded)
		o.Other.RunnerHoursPerWeek, o.Other.PctOfJobTime = s.RunnerHoursPerWeek, s.PctOfJobTime
	}
	// Stable, so rows that tie on all three keep the order of their workflow ids.
	slices.SortStableFunc(o.Rows, func(a, b OverviewRow) int {
		return cmp.Or(cmp.Compare(b.RunnerHoursPerWeek, a.RunnerHoursPerWeek),
			cmp.Compare(a.Workflow, b.Workflow), cmp.Compare(a.JobGroup, b.JobGroup))
	})
	return o
}

type overviewSums struct {
	workflows                map[int64]*overviewTotals
	groups                   map[overviewKey]*overviewTotals
	total, cancelled, failed time.Duration
}

// sumJobTime adds up the runs that executed inside the window, per workflow
// and per job group.
func sumJobTime(all []model.RunDetail, inWindow func(*model.WorkflowRun) bool) overviewSums {
	sums := overviewSums{workflows: make(map[int64]*overviewTotals), groups: make(map[overviewKey]*overviewTotals)}
	for i := range all {
		run := &all[i].Run
		if neverRan(&all[i]) || !inWindow(run) {
			continue
		}
		workflow := sums.workflows[run.WorkflowID]
		if workflow == nil {
			workflow = &overviewTotals{}
			sums.workflows[run.WorkflowID] = workflow
		}
		workflow.runs++
		var runTime time.Duration
		for name, span := range groupSpans(all[i].Jobs) {
			key := overviewKey{run.WorkflowID, name}
			group := sums.groups[key]
			if group == nil {
				group = &overviewTotals{}
				sums.groups[key] = group
			}
			group.runs++
			group.jobTime += span.jobTime
			runTime += span.jobTime
		}
		workflow.jobTime += runTime
		sums.total += runTime
		switch run.Conclusion {
		case conclusionSuccess, "neutral":
		case conclusionCancelled:
			sums.cancelled += runTime
		default:
			sums.failed += runTime
			workflow.failed += runTime
		}
	}
	return sums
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
// group of a split workflow. For whole workflows it also collects how long
// each first attempt waited for its first job; on a re-run created_at stays
// at the first attempt, so its wait would measure something else.
func overviewWallClock(successful []model.RunDetail, split map[int64]bool, inWindow func(*model.WorkflowRun) bool) (wallClock, waits map[overviewKey][]time.Duration) {
	wallClock = make(map[overviewKey][]time.Duration)
	waits = make(map[overviewKey][]time.Duration)
	for i := range successful {
		run := &successful[i].Run
		if run.Conclusion != conclusionSuccess || !inWindow(run) {
			continue
		}
		if !split[run.WorkflowID] {
			key := overviewKey{workflowID: run.WorkflowID}
			if d := successful[i].Duration(); d > 0 {
				wallClock[key] = append(wallClock[key], d)
			}
			if wait, ok := queueTime(&successful[i]); ok && run.RunAttempt <= 1 {
				waits[key] = append(waits[key], wait)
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
	return wallClock, waits
}
