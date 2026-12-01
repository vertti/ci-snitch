package analyze

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vertti/ci-snitch/internal/model"
)

// Failure trend directions.
const (
	FailureTrendImproving = "improving"
	FailureTrendWorsening = "worsening"
	FailureTrendStable    = "stable"
)

const (
	criticalFailureRate = 0.20
	warningFailureRate  = 0.05
)

// Failure kind classifications.
const (
	FailureKindSystematic = "systematic" // >90% of failures hit the same root-cause step
	FailureKindFlaky      = "flaky"      // re-runs that passed outnumber the runs that stayed failed
	FailureKindMixed      = "mixed"      // failures spread across multiple steps
	FailureKindUnknown    = "unknown"    // no failing-step data to judge from
)

// Failure category classifications based on step name heuristics.
const (
	FailureCategoryInfra = "infra" // setup, runner, environment steps
	FailureCategoryBuild = "build" // compile, lint, build steps
	FailureCategoryTest  = "test"  // test, e2e, integration steps
	FailureCategoryOther = "other"
)

// FailureDetail contains reliability information for a workflow.
type FailureDetail struct {
	Workflow          string         `json:"workflow"`
	TotalRuns         int            `json:"total_runs"`
	FailureCount      int            `json:"failure_count"`
	FailureRate       float64        `json:"failure_rate"`
	FailureKind       string         `json:"failure_kind"`
	Trend             string         `json:"trend"`               // improving, worsening, stable
	RecentFailureRate float64        `json:"recent_failure_rate"` // failure rate in last 7 days
	CancellationCount int            `json:"cancellation_count"`
	CancellationRate  float64        `json:"cancellation_rate"`
	ByConclusion      map[string]int `json:"by_conclusion"`
	ByCategory        map[string]int `json:"by_category,omitempty"`
	FailingSteps      []FailingStep  `json:"failing_steps,omitempty"`
	// LaterFailingSteps are the steps that failed in jobs started after another
	// failed job of their run had finished. FailingSteps leaves those jobs out.
	LaterFailingSteps []FailingStep `json:"later_failing_steps,omitempty"`
	RetriedRuns       int           `json:"retried_runs"`
	PassedOnRetry     int           `json:"passed_on_retry"`
	ExtraAttempts     int           `json:"extra_attempts"`
	RerunRate         float64       `json:"rerun_rate"`
}

const (
	conclusionSuccess   = "success"
	conclusionSkipped   = "skipped"
	conclusionFailure   = "failure"
	conclusionCancelled = "cancelled"
)

// FailingStep identifies a step that frequently causes job failures.
type FailingStep struct {
	JobName  string `json:"job_name"`
	StepName string `json:"step_name"`
	Count    int    `json:"count"`
	Category string `json:"category"`
}

// DetailType implements FindingDetail.
func (FailureDetail) DetailType() string { return TypeFailure }

// FailureAnalyzer analyzes failure rates across workflows.
// Uses AllDetails (unfiltered) from AnalysisContext.
type FailureAnalyzer struct{}

// Name implements Analyzer.
func (FailureAnalyzer) Name() string { return TypeFailure }

type failureStepKey struct {
	job  string
	step string
}

type workflowFailureStat struct {
	total          int
	failures       int
	cancellations  int
	recentTotal    int
	recentFailures int
	byConclusion   map[string]int
	failingSteps   map[failureStepKey]int
	laterSteps     map[failureStepKey]int
}

// Analyze implements Analyzer.
func (FailureAnalyzer) Analyze(_ context.Context, ac *AnalysisContext) ([]Finding, error) {
	if len(ac.AllDetails) == 0 {
		return nil, nil
	}

	wfStats := collectFailureStats(ac.AllDetails)

	const minRunsForFailureRate = 5
	var findings []Finding
	for wfID, s := range wfStats {
		if (s.failures == 0 && s.cancellations == 0) || s.total < minRunsForFailureRate {
			continue
		}
		finding := buildFailureFinding(ac, wfID, s)
		findings = append(findings, finding)
	}

	slices.SortFunc(findings, func(a, b Finding) int {
		ad, _ := a.Detail.(FailureDetail)
		bd, _ := b.Detail.(FailureDetail)
		return cmp.Or(cmp.Compare(bd.FailureRate, ad.FailureRate), byTitle(&a, &b))
	})

	return findings, nil
}

func workflowReliability(ac *AnalysisContext) []WorkflowReliability {
	var reliability []WorkflowReliability
	for wfID, s := range collectFailureStats(ac.AllDetails) {
		reliability = append(reliability, WorkflowReliability{
			Workflow:     ac.WorkflowName(wfID),
			TotalRuns:    s.total,
			FailureCount: s.failures,
			FailureRate:  float64(s.failures) / float64(s.total),
		})
	}
	slices.SortFunc(reliability, func(a, b WorkflowReliability) int {
		return cmp.Compare(a.Workflow, b.Workflow)
	})
	return reliability
}

func collectFailureStats(details []model.RunDetail) map[int64]*workflowFailureStat {
	var latest time.Time
	for i := range details {
		if details[i].Run.CreatedAt.After(latest) {
			latest = details[i].Run.CreatedAt
		}
	}
	recentCutoff := latest.AddDate(0, 0, -7)

	wfStats := make(map[int64]*workflowFailureStat)
	for i := range details {
		// Runs that never executed belong in neither the failure count nor
		// the denominator (path-filtered workflows produce many skipped ones).
		if neverRan(&details[i]) {
			continue
		}
		wfID := details[i].Run.WorkflowID
		if wfStats[wfID] == nil {
			wfStats[wfID] = &workflowFailureStat{
				byConclusion: make(map[string]int),
				failingSteps: make(map[failureStepKey]int),
				laterSteps:   make(map[failureStepKey]int),
			}
		}
		s := wfStats[wfID]
		s.total++
		isRecent := details[i].Run.CreatedAt.After(recentCutoff)
		if isRecent {
			s.recentTotal++
		}
		switch details[i].Run.Conclusion {
		case conclusionSuccess, "neutral":
			// not a failure ("neutral" is a deliberate non-failing conclusion)
		case conclusionCancelled:
			s.cancellations++
			s.byConclusion[details[i].Run.Conclusion]++
		default:
			s.failures++
			if isRecent {
				s.recentFailures++
			}
			s.byConclusion[details[i].Run.Conclusion]++
			for j := range details[i].Jobs {
				if details[i].Jobs[j].Conclusion != conclusionFailure {
					continue
				}
				counts := s.failingSteps
				if startedAfterAnotherFailure(details[i].Jobs, j) {
					counts = s.laterSteps
				}
				for st := range details[i].Jobs[j].Steps {
					if details[i].Jobs[j].Steps[st].Conclusion == conclusionFailure {
						counts[failureStepKey{details[i].Jobs[j].Name, details[i].Jobs[j].Steps[st].Name}]++
						break
					}
				}
			}
		}
	}
	return wfStats
}

// neverRan reports a run that executed nothing: a skipped one, or one that
// ended as failed or waiting for approval without a single job, which is what
// a fork's pull request leaves when nobody approves its workflows. A run
// whose jobs could not be read is not known to have run nothing.
func neverRan(d *model.RunDetail) bool {
	switch d.Run.Conclusion {
	case conclusionSkipped:
		return true
	case conclusionFailure, "action_required":
		return len(d.Jobs) == 0 && !d.Truncated
	}
	return false
}

// startedAfterAnotherFailure reports whether a failed job of the run that
// started before job j had finished by the time j started.
func startedAfterAnotherFailure(jobs []model.Job, j int) bool {
	for k := range jobs {
		if jobs[k].Conclusion == conclusionFailure && jobs[k].StartedAt.Before(jobs[j].StartedAt) &&
			!jobs[k].CompletedAt.IsZero() && !jobs[k].CompletedAt.After(jobs[j].StartedAt) {
			return true
		}
	}
	return false
}

// rankedSteps lists the counted steps, the most frequent first.
func rankedSteps(counts map[failureStepKey]int) []FailingStep {
	var steps []FailingStep
	for k, count := range counts {
		steps = append(steps, FailingStep{JobName: k.job, StepName: k.step, Count: count, Category: categorizeStep(k.step)})
	}
	slices.SortFunc(steps, func(a, b FailingStep) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.JobName, b.JobName), cmp.Compare(a.StepName, b.StepName))
	})
	return steps
}

func buildFailureFinding(ac *AnalysisContext, wfID int64, s *workflowFailureStat) Finding {
	wfName := ac.WorkflowName(wfID)
	failRate := float64(s.failures) / float64(s.total)
	cancelRate := float64(s.cancellations) / float64(s.total)

	severity := SeverityInfo
	switch {
	case failRate >= criticalFailureRate:
		severity = SeverityCritical
	case failRate >= warningFailureRate:
		severity = SeverityWarning
	}

	failingSteps := rankedSteps(s.failingSteps)
	byCategory := make(map[string]int)
	for _, step := range failingSteps {
		byCategory[step.Category] += step.Count
	}

	rerun := ac.RerunStats[wfID]
	kind := FailureKindUnknown
	switch {
	case rerun.PassedOnRetry > s.failures:
		kind = FailureKindFlaky
	case len(failingSteps) == 0 || s.failures == 0:
	case float64(failingSteps[0].Count)/float64(s.failures) >= 0.9:
		kind = FailureKindSystematic
	default:
		kind = FailureKindMixed
	}

	// Trend compares the recent window against the PRIOR period only —
	// comparing against the overall rate (which contains the recent window)
	// dilutes the signal, and with --since 7d it degenerates to always
	// "stable" because the windows are identical.
	var recentRate float64
	trend := FailureTrendStable
	priorTotal := s.total - s.recentTotal
	priorFailures := s.failures - s.recentFailures
	if s.recentTotal >= 5 {
		recentRate = float64(s.recentFailures) / float64(s.recentTotal)
	}
	if s.recentTotal >= 5 && priorTotal >= 5 {
		priorRate := float64(priorFailures) / float64(priorTotal)
		diff := recentRate - priorRate
		if diff <= -0.05 {
			trend = FailureTrendImproving
		} else if diff >= 0.05 {
			trend = FailureTrendWorsening
		}
	}

	detail := FailureDetail{
		Workflow:          wfName,
		TotalRuns:         s.total,
		FailureCount:      s.failures,
		FailureRate:       failRate,
		FailureKind:       kind,
		Trend:             trend,
		RecentFailureRate: recentRate,
		CancellationCount: s.cancellations,
		CancellationRate:  cancelRate,
		ByConclusion:      s.byConclusion,
		ByCategory:        byCategory,
		FailingSteps:      failingSteps,
		LaterFailingSteps: rankedSteps(s.laterSteps),
		RetriedRuns:       rerun.RetriedRuns,
		PassedOnRetry:     rerun.PassedOnRetry,
		ExtraAttempts:     rerun.ExtraAttempts,
		RerunRate:         rerun.RerunRate,
	}

	return Finding{
		Type:     TypeFailure,
		Severity: severity,
		Title:    fmt.Sprintf("Workflow %q failure rate", wfName),
		Description: fmt.Sprintf("%.0f%% failure rate (%d/%d runs)",
			failRate*100, s.failures, s.total),
		Detail: detail,
	}
}

// categorizeStep classifies a step name into infra/build/test/other.
func categorizeStep(name string) string {
	lower := strings.ToLower(name)
	// Check test first — more specific, avoids false infra matches on "runner" in "jest runner"
	switch {
	case strings.Contains(lower, "test") ||
		strings.Contains(lower, "e2e") ||
		strings.Contains(lower, "integration") ||
		strings.Contains(lower, "spec") ||
		strings.Contains(lower, "jest") ||
		strings.Contains(lower, "pytest"):
		return FailureCategoryTest
	case strings.Contains(lower, "compile") ||
		strings.Contains(lower, "lint") ||
		strings.Contains(lower, "build") ||
		strings.Contains(lower, "format"):
		return FailureCategoryBuild
	case strings.Contains(lower, "setup") ||
		strings.Contains(lower, "runner") ||
		strings.Contains(lower, "checkout") ||
		strings.Contains(lower, "cache") ||
		strings.Contains(lower, "install") ||
		strings.Contains(lower, "docker compose"):
		return FailureCategoryInfra
	default:
		return FailureCategoryOther
	}
}
