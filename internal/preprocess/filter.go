// Package preprocess provides filters and transformations for workflow run data
// that must be applied before any statistical analysis.
package preprocess

import (
	"fmt"
	"strings"

	"github.com/vertti/ci-snitch/internal/diag"
	"github.com/vertti/ci-snitch/internal/model"
)

// Options controls which preprocessing steps are applied.
type Options struct {
	Branch          string // filter to this branch (empty = no filter)
	IncludeFailures bool   // if false, exclude non-success conclusions
}

// Run applies all preprocessing steps in order and returns the filtered results.
func Run(details []model.RunDetail, opts Options) (result []model.RunDetail, warnings []diag.Diagnostic) {
	result = DeduplicateRetries(details)
	if len(result) < len(details) {
		warnings = append(warnings, diag.New(
			diag.Info, diag.KindPreprocess, "global",
			fmt.Sprintf("deduplicated %d retried runs", len(details)-len(result)),
		))
	}

	if opts.Branch != "" {
		before := len(result)
		result = FilterByBranch(result, opts.Branch)
		if len(result) == 0 && before > 0 {
			warnings = append(warnings, diag.New(
				diag.Warn, diag.KindPreprocess, "global",
				fmt.Sprintf("no runs found for branch %q (had %d runs on other branches)", opts.Branch, before),
			))
		}
	}

	if !opts.IncludeFailures {
		before := len(result)
		result = ExcludeFailures(result)
		if len(result) < before {
			warnings = append(warnings, diag.New(
				diag.Info, diag.KindPreprocess, "global",
				fmt.Sprintf("excluded %d non-success runs from duration analysis", before-len(result)),
			))
		}
	}

	// Re-run attempts survive dedup as the latest attempt, but a partial
	// re-run's wall clock covers only the re-run subset — a 40-minute
	// workflow can contribute a 6-minute "duration". They stay in AllDetails
	// for failure/rerun/cost analysis; only the duration series drops them.
	before := len(result)
	result = ExcludeRerunAttempts(result)
	if dropped := before - len(result); dropped > 0 {
		warnings = append(warnings, diag.New(
			diag.Info, diag.KindPreprocess, "global",
			fmt.Sprintf("excluded %d re-run attempts from duration analysis (their wall clock covers only the re-run subset)", dropped),
		))
	}

	return result, warnings
}

// ExcludeRerunAttempts keeps only first attempts.
func ExcludeRerunAttempts(details []model.RunDetail) []model.RunDetail {
	var out []model.RunDetail
	for i := range details {
		if details[i].Run.RunAttempt <= 1 {
			out = append(out, details[i])
		}
	}
	return out
}

// Run trigger categories for FilterByEventCategory — the shared vocabulary
// of the app layer's BranchCategory option and the CLI's --branch-category
// flag.
const (
	CategoryPR   = "pr"
	CategoryMain = "main"
	CategoryAll  = "all"
)

// InEventCategory reports whether a run belongs to a trigger category:
// CategoryPR is pull_request-event runs, CategoryMain everything else (pushes,
// schedules, manual dispatches — the default-branch style of traffic). Any
// other category selects every run.
func InEventCategory(run *model.WorkflowRun, category string) bool {
	isPR := run.Event == "pull_request"
	switch category {
	case CategoryPR:
		return isPR
	case CategoryMain:
		return !isPR
	default:
		return true
	}
}

// FilterByEventCategory keeps the runs in the given trigger category.
func FilterByEventCategory(details []model.RunDetail, category string) []model.RunDetail {
	var out []model.RunDetail
	for i := range details {
		if InEventCategory(&details[i].Run, category) {
			out = append(out, details[i])
		}
	}
	return out
}

// FilterByBranch keeps only runs from the specified branch.
func FilterByBranch(details []model.RunDetail, branch string) []model.RunDetail {
	var out []model.RunDetail
	for i := range details {
		if details[i].Run.HeadBranch == branch {
			out = append(out, details[i])
		}
	}
	return out
}

// ExcludeFailures keeps only runs with conclusion "success".
func ExcludeFailures(details []model.RunDetail) []model.RunDetail {
	var out []model.RunDetail
	for i := range details {
		if details[i].Run.Conclusion == "success" {
			out = append(out, details[i])
		}
	}
	return out
}

// DeduplicateRetries keeps only the latest attempt for each run ID.
// GitHub Actions creates new run_attempt numbers for re-runs but keeps the same run ID.
func DeduplicateRetries(details []model.RunDetail) []model.RunDetail {
	best := make(map[int64]model.RunDetail)
	for i := range details {
		existing, ok := best[details[i].Run.ID]
		if !ok || details[i].Run.RunAttempt > existing.Run.RunAttempt {
			best[details[i].Run.ID] = details[i]
		}
	}

	out := make([]model.RunDetail, 0, len(best))
	// Preserve original order
	seen := make(map[int64]bool)
	for i := range details {
		if !seen[details[i].Run.ID] {
			seen[details[i].Run.ID] = true
			out = append(out, best[details[i].Run.ID])
		}
	}
	return out
}

// RerunStats holds retry statistics for a workflow.
type RerunStats struct {
	UniqueRuns    int     // distinct run IDs
	RetriedRuns   int     // runs with more than 1 attempt
	PassedOnRetry int     // retried runs whose last attempt succeeded
	ExtraAttempts int     // total extra attempts (sum of max_attempt - 1 per retried run)
	RerunRate     float64 // fraction of unique runs that were retried
}

// ComputeRerunStats computes per-workflow retry statistics from unfiltered data.
// Must be called before DeduplicateRetries.
// Returns only workflows that had at least one retry.
func ComputeRerunStats(details []model.RunDetail) map[int64]RerunStats {
	type lastAttempt struct {
		attempt int
		passed  bool
	}
	byWorkflow := make(map[int64]map[int64]lastAttempt)

	for i := range details {
		run := &details[i].Run
		if byWorkflow[run.WorkflowID] == nil {
			byWorkflow[run.WorkflowID] = make(map[int64]lastAttempt)
		}
		if run.RunAttempt > byWorkflow[run.WorkflowID][run.ID].attempt {
			byWorkflow[run.WorkflowID][run.ID] = lastAttempt{run.RunAttempt, run.Conclusion == "success"}
		}
	}

	result := make(map[int64]RerunStats)
	for wfID, runs := range byWorkflow {
		var s RerunStats
		s.UniqueRuns = len(runs)
		for _, last := range runs {
			if last.attempt > 1 {
				s.RetriedRuns++
				s.ExtraAttempts += last.attempt - 1
				if last.passed {
					s.PassedOnRetry++
				}
			}
		}
		if s.RetriedRuns == 0 {
			continue
		}
		s.RerunRate = float64(s.RetriedRuns) / float64(s.UniqueRuns)
		result[wfID] = s
	}
	return result
}

// ParseMatrixJobName splits a job name like "test (ubuntu-latest, 20)" into
// base="test" and variant="ubuntu-latest, 20".
// If there are no parentheses, variant is empty.
func ParseMatrixJobName(name string) (base, variant string) {
	before, after, found := strings.Cut(name, "(")
	if !found {
		return name, ""
	}
	return strings.TrimSpace(before), strings.TrimSuffix(after, ")")
}
