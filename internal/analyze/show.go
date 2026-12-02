package analyze

import (
	"cmp"
	"slices"
	"time"

	"github.com/vertti/ci-snitch/internal/diag"
	"github.com/vertti/ci-snitch/internal/model"
)

// WorkflowView is one workflow as `show` prints it.
type WorkflowView struct {
	Workflow string `json:"workflow"`
	Path     string `json:"path"`
	// Jobs is the workflow's own overview: it holds all of its job time, so
	// its rows are job groups.
	Jobs        *Overview         `json:"jobs"`
	TypicalRun  *Waterfall        `json:"typical_run,omitempty"`
	Weeks       []WeekRow         `json:"weeks"`
	Meta        ResultMeta        `json:"meta"`
	Diagnostics []diag.Diagnostic `json:"diagnostics"`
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
	Days  int       `json:"days"`
	// Runs counts every run that executed; Typical and Slow are the median
	// and p95 wall-clock of the successful ones.
	Runs        int      `json:"runs"`
	Typical     Duration `json:"typical"`
	Slow        Duration `json:"slow"`
	RunnerHours float64  `json:"runner_hours"`
}

// BuildWorkflowView describes wf from its runs created from since up to
// until: successful as the analyzers time them, all as every run selected.
func BuildWorkflowView(wf model.Workflow, successful, all []model.RunDetail, since, until time.Time) *WorkflowView {
	v := &WorkflowView{
		Workflow: wf.Name, Path: wf.Path,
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
	return v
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
		Start: start, Days: int(end.Sub(start).Round(24*time.Hour) / (24 * time.Hour)),
		Typical: Duration(percentile(durations, 50)), Slow: Duration(percentile(durations, 95)),
		RunnerHours: sums.total.Hours(),
	}
	if w := sums.workflows[workflowID]; w != nil {
		row.Runs = w.runs
	}
	return row
}

// typicalRun is the successful run with the median wall-clock, the later of
// the two middle ones when their number is even.
func typicalRun(successful []model.RunDetail, since, until time.Time) *Waterfall {
	var runs []*model.RunDetail
	for i := range successful {
		d := &successful[i]
		if d.Run.Conclusion == conclusionSuccess && !d.Truncated && d.Duration() > 0 &&
			!d.Run.CreatedAt.Before(since) && d.Run.CreatedAt.Before(until) {
			runs = append(runs, d)
		}
	}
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
