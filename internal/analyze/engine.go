package analyze

import (
	"context"
	"slices"
	"time"

	"github.com/vertti/ci-snitch/internal/diag"
	"github.com/vertti/ci-snitch/internal/model"
	"github.com/vertti/ci-snitch/internal/preprocess"
)

// ResultMeta contains metadata about the analysis run, including any active
// filters — a consumer comparing two reports must be able to tell whether one
// of them was branch- or workflow-scoped.
type ResultMeta struct {
	Repo           string       `json:"repo"`
	TotalRuns      int          `json:"total_runs"`
	TimeRange      [2]time.Time `json:"time_range"`
	WorkflowIDs    []int64      `json:"workflow_ids"`
	Branch         string       `json:"branch,omitempty"`
	BranchCategory string       `json:"branch_category,omitempty"`
	Workflow       string       `json:"workflow,omitempty"`
	Since          time.Time    `json:"since"`
	// Incomplete lists the workflows that are missing run details, most missing first.
	Incomplete []IncompleteWorkflow `json:"incomplete,omitempty"`
	// RetryAt is when the rate limit that cut the scan short lifts, if GitHub said.
	RetryAt time.Time `json:"retry_at,omitzero"`
}

// IncompleteWorkflow is a workflow whose listed runs were not all hydrated.
type IncompleteWorkflow struct {
	WorkflowID int64  `json:"-"`
	Workflow   string `json:"workflow"`
	Hydrated   int    `json:"hydrated"`
	Listed     int    `json:"listed"`
}

// AnalysisResult is the output of the analysis engine.
type AnalysisResult struct {
	Findings    []Finding         `json:"findings"`
	Diagnostics []diag.Diagnostic `json:"diagnostics"`
	Meta        ResultMeta        `json:"meta"`
	// Reliability covers every workflow that ran. Failure findings are the
	// subset worth showing; a --fail-on gate must not inherit their thresholds.
	Reliability []WorkflowReliability `json:"reliability,omitempty"`
	// StepTotals ranks step names by summed time; a step shared by many jobs
	// is invisible in the per-job step findings.
	StepTotals []StepTotal `json:"step_totals,omitempty"`
	// Overview ranks workflows by job time, in runner hours per week.
	Overview *Overview `json:"overview,omitempty"`
	// PushWait is how long a pull-request push waits for its runs. It needs
	// the default branch.
	PushWait *PushWait `json:"push_wait,omitempty"`
	// Shortlist ranks what costs runner time now.
	Shortlist []ShortlistRow `json:"shortlist,omitempty"`
}

// WorkflowReliability is one workflow's failure count over the runs that executed.
type WorkflowReliability struct {
	Workflow     string  `json:"workflow"`
	TotalRuns    int     `json:"total_runs"`
	FailureCount int     `json:"failure_count"`
	FailureRate  float64 `json:"failure_rate"`
}

// Engine orchestrates running analyzers over a set of run details.
type Engine struct {
	analyzers []Analyzer
	// DefaultBranch, when set, is the branch a change point takes its commit from.
	DefaultBranch string
}

// DefaultAnalyzers returns the standard set of analyzers in their canonical order.
func DefaultAnalyzers() []Analyzer {
	return []Analyzer{
		SummaryAnalyzer{},
		StepAnalyzer{},
		PipelineAnalyzer{},
		RunnerAnalyzer{},
		OutlierAnalyzer{},
		ChangePointAnalyzer{},
		StepChangePointAnalyzer{},
		FailureAnalyzer{},
		CostAnalyzer{},
	}
}

// NewEngine creates an engine with the given analyzers.
func NewEngine(analyzers ...Analyzer) *Engine {
	return &Engine{analyzers: analyzers}
}

// Lead is what a scan read before its window. Only change-point detection
// reads it: a shift needs the runs before it to show.
type Lead struct {
	// Details and AllDetails are the runs before the window, filtered and
	// unfiltered as the window's own are.
	Details, AllDetails []model.RunDetail
	// Since is where the window starts. A change point before it is not reported.
	Since time.Time
}

// Run executes all analyzers sequentially and collects results.
// allDetails is optional unfiltered data for analyzers that need it (e.g. failure analysis).
// rerunStats is optional per-workflow retry stats (computed before dedup).
// workflowNames maps WorkflowID → canonical name from ListWorkflows.
func (e *Engine) Run(ctx context.Context, details, allDetails []model.RunDetail, rerunStats map[int64]preprocess.RerunStats, workflowNames map[int64]string) AnalysisResult {
	return e.RunWithLead(ctx, Lead{}, details, allDetails, rerunStats, workflowNames)
}

// RunWithLead is Run with the runs before the window handed to change-point detection.
func (e *Engine) RunWithLead(ctx context.Context, lead Lead, details, allDetails []model.RunDetail, rerunStats map[int64]preprocess.RerunStats, workflowNames map[int64]string) AnalysisResult {
	ac := &AnalysisContext{Details: details, AllDetails: allDetails, RerunStats: rerunStats, WorkflowNames: workflowNames, Lead: lead, DefaultBranch: e.DefaultBranch}

	var result AnalysisResult
	result.Meta = computeMeta(details)
	if len(details) == 0 {
		// No run qualified for duration analysis; the report still covers
		// the runs the failure and cost analyzers read.
		result.Meta = computeMeta(allDetails)
	}

	for _, a := range e.analyzers {
		// Analyzers are pure CPU work and ignore ctx themselves; checking
		// between them keeps Ctrl+C responsive on large result sets and
		// makes the interface's ctx parameter honest.
		if ctx.Err() != nil {
			result.Diagnostics = append(result.Diagnostics, diag.Errorf(
				diag.KindAnalyzer, "global", ctx.Err(), "analysis aborted: %v", ctx.Err(),
			))
			break
		}
		findings, err := a.Analyze(ctx, ac)
		if err != nil {
			result.Diagnostics = append(result.Diagnostics, diag.Errorf(
				diag.KindAnalyzer, "global", err, "analyzer %q failed: %v", a.Name(), err,
			))
			continue
		}
		result.Findings = append(result.Findings, findings...)
	}

	result.Findings = postProcess(result.Findings)
	result.Reliability = workflowReliability(ac)
	result.StepTotals = stepTotals(ac)
	result.PushWait = pushWait(ac)

	return result
}

func computeMeta(details []model.RunDetail) ResultMeta {
	meta := ResultMeta{TotalRuns: len(details)}
	wfSet := make(map[int64]bool)

	for i := range details {
		wfSet[details[i].Run.WorkflowID] = true
		t := details[i].Run.CreatedAt
		if meta.TimeRange[0].IsZero() || t.Before(meta.TimeRange[0]) {
			meta.TimeRange[0] = t
		}
		if t.After(meta.TimeRange[1]) {
			meta.TimeRange[1] = t
		}
	}

	for id := range wfSet {
		meta.WorkflowIDs = append(meta.WorkflowIDs, id)
	}
	slices.Sort(meta.WorkflowIDs)
	return meta
}
