package analyze

import (
	"cmp"
	"slices"
	"time"
)

// ShortlistKind says what a shortlist row costs runner time on.
type ShortlistKind string

const (
	ShortlistStep          ShortlistKind = "step"
	ShortlistLastToFinish  ShortlistKind = "last_to_finish"
	ShortlistFailedRuns    ShortlistKind = "failed_runs"
	ShortlistCancelledRuns ShortlistKind = "cancelled_runs"
	ShortlistRegression    ShortlistKind = "regression"
)

// ShortlistRow is one thing that costs runner time now. Rows overlap: a
// step's time is also its workflow's.
type ShortlistRow struct {
	Kind               ShortlistKind `json:"kind"`
	Workflow           string        `json:"workflow,omitempty"`
	Job                string        `json:"job,omitempty"`
	Step               string        `json:"step,omitempty"`
	RunnerHoursPerWeek float64       `json:"runner_hours_per_week"`
	// WaitingHoursPerWeek is the most waiting on pushes that speeding up the
	// workflow that ends last could save: its lead over the next one.
	WaitingHoursPerWeek float64 `json:"waiting_hours_per_week,omitempty"`
	SlowerSince         *Slower `json:"slower_since,omitempty"`
}

// Slower dates the regression that made a step slower.
type Slower struct {
	Date         time.Time `json:"date"`
	CommitSHA    string    `json:"commit_sha,omitempty"`
	CommitBranch string    `json:"commit_branch,omitempty"`
	Gained       Duration  `json:"gained"`
}

const (
	// shortlistFloor is the share of all runner time a row must cost.
	shortlistFloor = 0.01
	shortlistSteps = 5
)

// BuildShortlist ranks what costs runner time now, the most first, from a
// result that holds its overview.
func BuildShortlist(result *AnalysisResult) []ShortlistRow {
	o := result.Overview
	if o == nil {
		return nil
	}
	end := result.Meta.TimeRange[1]
	rows := slices.Concat(
		stepRows(result.StepTotals, result.Findings, o.Weeks),
		lastToFinishRows(result.PushWait, o),
		failedRows(o),
		regressionRows(result.Findings, end),
	)
	if o.Cancelled.RunnerHoursPerWeek > 0 {
		rows = append(rows, ShortlistRow{Kind: ShortlistCancelledRuns, RunnerHoursPerWeek: o.Cancelled.RunnerHoursPerWeek})
	}
	rows = slices.DeleteFunc(rows, func(r ShortlistRow) bool {
		return r.RunnerHoursPerWeek < shortlistFloor*o.RunnerHoursPerWeek
	})
	slices.SortStableFunc(rows, func(a, b ShortlistRow) int {
		return cmp.Compare(b.RunnerHoursPerWeek, a.RunnerHoursPerWeek)
	})
	return rows
}

func stepRows(totals []StepTotal, findings []Finding, weeks float64) []ShortlistRow {
	var rows []ShortlistRow
	for _, st := range totals[:min(len(totals), shortlistSteps)] {
		rows = append(rows, ShortlistRow{
			Kind: ShortlistStep, Step: st.Name,
			RunnerHoursPerWeek: time.Duration(st.Total).Hours() / weeks,
			SlowerSince:        slowerSince(st.Name, findings),
		})
	}
	return rows
}

// slowerSince is the largest step regression of the step name, if any.
func slowerSince(step string, findings []Finding) *Slower {
	var slower *Slower
	for _, f := range findings {
		d, ok := f.Detail.(ChangePointDetail)
		if !ok || f.Type != TypeStepChangepoint || d.StepName != step || d.Category != CategoryRegression {
			continue
		}
		if gained := d.CurrentLevel - d.PriorLevel; slower == nil || gained > slower.Gained {
			slower = &Slower{Date: d.Date, CommitSHA: d.CommitSHA, CommitBranch: d.CommitBranch, Gained: gained}
		}
	}
	return slower
}

// lastToFinishRows is the workflow that ends last on the most pushes.
func lastToFinishRows(wait *PushWait, o *Overview) []ShortlistRow {
	if wait == nil || len(wait.Last) == 0 {
		return nil
	}
	last := wait.Last[0]
	var hours float64
	for _, row := range o.Rows {
		if row.Workflow == last.Workflow {
			hours += row.RunnerHoursPerWeek
		}
	}
	return []ShortlistRow{{
		Kind: ShortlistLastToFinish, Workflow: last.Workflow, RunnerHoursPerWeek: hours,
		WaitingHoursPerWeek: float64(last.Pushes) / o.Weeks * time.Duration(last.Lead).Hours(),
	}}
}

func failedRows(o *Overview) []ShortlistRow {
	var rows []ShortlistRow
	for _, f := range o.failed {
		rows = append(rows, ShortlistRow{Kind: ShortlistFailedRuns, Workflow: f.workflow, RunnerHoursPerWeek: f.hoursPerWeek})
	}
	return rows
}

// regressionRows are the job regressions, at what each costs a week: the time
// gained over the runs a week since it.
func regressionRows(findings []Finding, end time.Time) []ShortlistRow {
	var rows []ShortlistRow
	for _, f := range findings {
		d, ok := f.Detail.(ChangePointDetail)
		if !ok || f.Type != TypeChangepoint || d.Category != CategoryRegression {
			continue
		}
		weeks := max(end.Sub(d.Date), 24*time.Hour).Hours() / (7 * 24)
		rows = append(rows, ShortlistRow{
			Kind: ShortlistRegression, Workflow: d.WorkflowName, Job: d.JobName,
			RunnerHoursPerWeek: time.Duration(d.CurrentLevel-d.PriorLevel).Hours() * float64(d.PostChangeRuns) / weeks,
		})
	}
	return rows
}
