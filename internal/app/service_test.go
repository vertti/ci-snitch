package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/analyze"
	"github.com/vertti/ci-snitch/internal/diag"
	"github.com/vertti/ci-snitch/internal/github"
	"github.com/vertti/ci-snitch/internal/model"
	"github.com/vertti/ci-snitch/internal/output"
	"github.com/vertti/ci-snitch/internal/preprocess"
)

var testBase = time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)

type fakeFetcher struct {
	workflows       []model.Workflow
	listWorkflowErr error
	runs            map[int64][]model.WorkflowRun
	listWarnings    []diag.Diagnostic
	details         []model.RunDetail
	hydrateWarnings []diag.Diagnostic
	coreRemaining   int // 0 means "plenty" (5000)
	gqlRemaining    int // 0 means "plenty" (5000)
	rateErr         error
	commitInfo      github.CommitInfo
	commitInfoErr   error
	// cancelDuringHydration simulates Ctrl+C arriving mid-hydration.
	cancelDuringHydration context.CancelFunc

	defaultBranch    string
	defaultBranchErr error

	// earlier holds, per workflow, the runs FetchRunsBefore serves, newest first.
	earlier map[int64][]model.WorkflowRun

	mu          sync.Mutex
	hydratedIDs []int64 // run IDs requested via FetchRunDetailsGraphQL
	topUps      []topUp
}

// topUp is one FetchRunsBefore call.
type topUp struct {
	workflowID int64
	before     time.Time
	n          int
}

func (f *fakeFetcher) ListWorkflows(context.Context) ([]model.Workflow, error) {
	return f.workflows, f.listWorkflowErr
}

func (f *fakeFetcher) FetchRuns(_ context.Context, workflowID int64, _ time.Time, _ string) ([]model.WorkflowRun, []diag.Diagnostic, error) {
	return f.runs[workflowID], f.listWarnings, nil
}

func (f *fakeFetcher) DefaultBranch(context.Context) (string, error) {
	return f.defaultBranch, f.defaultBranchErr
}

func (f *fakeFetcher) FetchRunsBefore(_ context.Context, workflowID int64, before time.Time, n int, _ string) ([]model.WorkflowRun, error) {
	f.mu.Lock()
	f.topUps = append(f.topUps, topUp{workflowID, before, n})
	f.mu.Unlock()
	runs := f.earlier[workflowID]
	return runs[:min(n, len(runs))], nil
}

// FetchRunDetailsGraphQL records the requested run IDs and returns the
// configured details for exactly those runs.
func (f *fakeFetcher) FetchRunDetailsGraphQL(_ context.Context, runs []model.WorkflowRun) ([]model.RunDetail, []diag.Diagnostic) {
	if f.cancelDuringHydration != nil {
		f.cancelDuringHydration()
	}
	requested := make(map[int64]bool, len(runs))
	f.mu.Lock()
	for i := range runs {
		f.hydratedIDs = append(f.hydratedIDs, runs[i].ID)
		requested[runs[i].ID] = true
	}
	f.mu.Unlock()

	var out []model.RunDetail
	for i := range f.details {
		if requested[f.details[i].Run.ID] {
			out = append(out, f.details[i])
		}
	}
	return out, f.hydrateWarnings
}

func (f *fakeFetcher) GetCommitInfo(context.Context, string) (github.CommitInfo, error) {
	if f.commitInfoErr != nil {
		return github.CommitInfo{}, f.commitInfoErr
	}
	return f.commitInfo, nil
}

func (f *fakeFetcher) RateLimit(context.Context) (github.RateLimitStatus, error) {
	if f.rateErr != nil {
		return github.RateLimitStatus{}, f.rateErr
	}
	pool := func(remaining int) github.RatePool {
		if remaining == 0 {
			remaining = 5000
		}
		return github.RatePool{Remaining: remaining, Limit: 5000, ResetAt: testBase.Add(time.Hour)}
	}
	return github.RateLimitStatus{
		Core:    pool(f.coreRemaining),
		GraphQL: pool(f.gqlRemaining),
	}, nil
}

type fakeStore struct {
	saveErr       error
	cachedRuns    []model.WorkflowRun
	cachedDetails map[int64]*model.RunDetail

	mu    sync.Mutex
	saved []model.RunDetail
}

func (s *fakeStore) RunsSince(_ int64, since time.Time) ([]model.WorkflowRun, error) {
	var runs []model.WorkflowRun
	for i := range s.cachedRuns {
		if !s.cachedRuns[i].CreatedAt.Before(since) {
			runs = append(runs, s.cachedRuns[i])
		}
	}
	return runs, nil
}
func (s *fakeStore) IncompleteRunIDs() ([]int64, error) { return nil, nil }
func (s *fakeStore) LoadRunDetailsByIDs(ids []int64) ([]model.RunDetail, error) {
	var out []model.RunDetail
	for _, id := range ids {
		if d, ok := s.cachedDetails[id]; ok {
			out = append(out, *d)
		}
	}
	return out, nil
}

func (s *fakeStore) SaveRunDetails(details []model.RunDetail) error {
	s.mu.Lock()
	s.saved = append(s.saved, details...)
	s.mu.Unlock()
	return s.saveErr
}

func fakeRunDetail(id int64, conclusion string) model.RunDetail {
	created := testBase.Add(time.Duration(id) * time.Minute)
	return model.RunDetail{
		Run: model.WorkflowRun{
			ID: id, WorkflowID: 1, WorkflowName: "CI", Name: "push",
			Event: "push", Status: "completed", Conclusion: conclusion,
			HeadBranch: "main", HeadSHA: "abc123", RunAttempt: 1,
			CreatedAt: created, StartedAt: created.Add(5 * time.Second),
			UpdatedAt: created.Add(3 * time.Minute),
		},
		Jobs: []model.Job{{
			ID: 1000 + id, RunID: id, Name: "build", Status: "completed", Conclusion: conclusion,
			StartedAt: created.Add(10 * time.Second), CompletedAt: created.Add(2 * time.Minute),
			Labels: []string{"ubuntu-latest"},
		}},
	}
}

// fetcherFor builds a single-workflow ("CI", ID 1) fetcher serving the given
// details — the setup clump every orchestration test repeated by hand.
func fetcherFor(details ...model.RunDetail) *fakeFetcher {
	runs := make([]model.WorkflowRun, len(details))
	for i := range details {
		runs[i] = details[i].Run
	}
	return &fakeFetcher{
		workflows: []model.Workflow{{ID: 1, Name: "CI"}},
		runs:      map[int64][]model.WorkflowRun{1: runs},
		details:   details,
	}
}

func baseFetcher() *fakeFetcher {
	return fetcherFor(fakeRunDetail(1, "success"), fakeRunDetail(2, "success"))
}

func runService(t *testing.T, f *fakeFetcher, store RunStore) (analyze.AnalysisResult, error) {
	t.Helper()
	svc := &Service{Client: f, Store: store, Prog: output.NewProgress()}
	return svc.Run(context.Background(), &Options{
		Repo:  "example-org/example-repo",
		Since: testBase.Add(-24 * time.Hour),
	})
}

func assertHasDiagnostic(t *testing.T, diags []diag.Diagnostic, kind diag.Kind, substr string) {
	t.Helper()
	for _, d := range diags {
		if d.Kind == kind && strings.Contains(d.Message, substr) {
			return
		}
	}
	t.Errorf("no %s diagnostic containing %q in %v", kind, substr, diags)
}

func TestRun_ListWarningsSurfaceInDiagnostics(t *testing.T) {
	f := baseFetcher()
	f.listWarnings = []diag.Diagnostic{diag.New(
		diag.Warn, diag.KindPartialData, "workflow-1",
		"has 1500 runs in window, results may be truncated (GitHub API cap is 1000)",
	)}

	res, err := runService(t, f, nil)
	require.NoError(t, err)
	assertHasDiagnostic(t, res.Diagnostics, diag.KindPartialData, "truncated")
}

func TestRun_HydrationWarningsSurfaceInDiagnostics(t *testing.T) {
	f := baseFetcher()
	f.hydrateWarnings = []diag.Diagnostic{diag.New(
		diag.Warn, diag.KindNetwork, "run-2",
		"failed to fetch run 2: boom",
	)}

	res, err := runService(t, f, nil)
	require.NoError(t, err)
	assertHasDiagnostic(t, res.Diagnostics, diag.KindNetwork, "failed to fetch run 2")
}

func TestRun_WorkflowsMissingRunDetailsAreRecordedInMetaMostMissingFirst(t *testing.T) {
	ci := []model.RunDetail{fakeRunDetail(1, "success"), fakeRunDetail(2, "success"), fakeRunDetail(3, "success")}
	deploy := []model.RunDetail{fakeRunDetail(4, "success"), fakeRunDetail(5, "success"), fakeRunDetail(6, "success")}
	runsOf := func(details []model.RunDetail, workflowID int64) []model.WorkflowRun {
		runs := make([]model.WorkflowRun, len(details))
		for i := range details {
			details[i].Run.WorkflowID = workflowID
			runs[i] = details[i].Run
		}
		return runs
	}
	f := &fakeFetcher{
		workflows: []model.Workflow{{ID: 1, Name: "CI"}, {ID: 2, Name: "Deploy"}},
		runs:      map[int64][]model.WorkflowRun{1: runsOf(ci, 1), 2: runsOf(deploy, 2)},
		details:   []model.RunDetail{ci[0], ci[1], deploy[0]},
	}

	res, err := runService(t, f, nil)
	require.NoError(t, err)
	require.Equal(t, []analyze.IncompleteWorkflow{
		{WorkflowID: 2, Workflow: "Deploy", Hydrated: 1, Listed: 3},
		{WorkflowID: 1, Workflow: "CI", Hydrated: 2, Listed: 3},
	}, res.Meta.Incomplete)
}

func TestRun_TruncatedRunsCountAsMissingRunDetails(t *testing.T) {
	f := fetcherFor(fakeRunDetail(1, "success"), fakeRunDetail(2, "success"), fakeRunDetail(3, "success"))
	f.details[2].Truncated = true

	res, err := runService(t, f, nil)
	require.NoError(t, err)
	require.Equal(t, []analyze.IncompleteWorkflow{{WorkflowID: 1, Workflow: "CI", Hydrated: 2, Listed: 3}}, res.Meta.Incomplete)
}

func TestRun_CompletenessIsJudgedWithinTheSelectedBranchCategory(t *testing.T) {
	pr := fakeRunDetail(3, "success")
	pr.Run.Event = "pull_request"
	runMain := func(hydrated ...int) analyze.AnalysisResult {
		f := fetcherFor(fakeRunDetail(1, "success"), fakeRunDetail(2, "success"), pr)
		all := f.details
		f.details = nil
		for _, i := range hydrated {
			f.details = append(f.details, all[i])
		}
		svc := &Service{Client: f, Prog: output.NewProgress()}
		res, err := svc.Run(context.Background(), &Options{
			Repo: "example-org/example-repo", Since: testBase.Add(-24 * time.Hour),
			BranchCategory: preprocess.CategoryMain,
		})
		require.NoError(t, err)
		return res
	}

	require.Empty(t, runMain(0, 1).Meta.Incomplete, "a missing pull_request run is outside a main-category report")
	require.Equal(t, []analyze.IncompleteWorkflow{{WorkflowID: 1, Workflow: "CI", Hydrated: 1, Listed: 2}}, runMain(0, 2).Meta.Incomplete)
}

func TestRun_FullyHydratedScanRecordsNoIncompleteWorkflows(t *testing.T) {
	res, err := runService(t, baseFetcher(), nil)
	require.NoError(t, err)
	require.Empty(t, res.Meta.Incomplete)
}

func TestRun_NothingHydratedErrorSaysSoAndWhy(t *testing.T) {
	f := baseFetcher()
	f.details = nil
	f.hydrateWarnings = []diag.Diagnostic{diag.New(diag.Warn, diag.KindRateLimit, "graphql",
		"GitHub rate limit hit (API rate limit already exceeded); skipped hydration of 2 runs")}

	_, err := runService(t, f, nil)
	require.ErrorContains(t, err, "none of the 2 listed runs could be fetched")
	require.ErrorContains(t, err, "GitHub rate limit hit")
}

func TestRun_PreprocessWarningsSurfaceInDiagnostics(t *testing.T) {
	f := baseFetcher()
	// One failed run: with IncludeFailures=false preprocess excludes it and warns.
	f.details = append(f.details, fakeRunDetail(3, "failure"))
	f.runs[1] = append(f.runs[1], f.details[2].Run)

	res, err := runService(t, f, nil)
	require.NoError(t, err)
	assertHasDiagnostic(t, res.Diagnostics, diag.KindPreprocess, "excluded 1 non-success runs")
}

func TestRun_BranchFilterAppliesToFailureAnalysis(t *testing.T) {
	// 6 successes on main, 4 failures on a feature branch. With --branch main
	// the failure analyzer must not see the feature-branch failures.
	var details []model.RunDetail
	for i := int64(1); i <= 6; i++ {
		details = append(details, fakeRunDetail(i, "success"))
	}
	for i := int64(7); i <= 10; i++ {
		d := fakeRunDetail(i, "failure")
		d.Run.HeadBranch = "feature"
		details = append(details, d)
	}
	f := fetcherFor(details...)

	svc := &Service{Client: f, Store: nil, Prog: output.NewProgress()}
	res, err := svc.Run(context.Background(), &Options{
		Repo:   "example-org/example-repo",
		Since:  testBase.Add(-24 * time.Hour),
		Branch: "main",
	})
	require.NoError(t, err)

	for _, finding := range res.Findings {
		if finding.Type == analyze.TypeFailure {
			t.Errorf("failure finding %q leaked from a filtered-out branch: %s",
				finding.Title, finding.Description)
		}
	}
}

func TestRun_BranchCategoryFiltersByEvent(t *testing.T) {
	// PR-branch failures (expected during development) and default-branch
	// failures (incidents) carry different signal. --branch-category pr
	// keeps pull_request runs; main keeps everything else.
	var details []model.RunDetail
	for i := int64(1); i <= 4; i++ {
		d := fakeRunDetail(i, "success")
		details = append(details, d) // Event: "push"
	}
	for i := int64(5); i <= 10; i++ {
		d := fakeRunDetail(i, "failure")
		d.Run.Event = "pull_request"
		d.Run.HeadBranch = "feature"
		details = append(details, d)
	}
	mkSvc := func() *Service {
		return &Service{Client: fetcherFor(details...), Store: nil, Prog: output.NewProgress()}
	}

	// main: the six PR failures must not reach failure analysis.
	svc := mkSvc()
	res, err := svc.Run(context.Background(), &Options{
		Repo: "example-org/example-repo", Since: testBase.Add(-24 * time.Hour),
		BranchCategory: "main",
	})
	require.NoError(t, err)
	for _, finding := range res.Findings {
		if finding.Type == analyze.TypeFailure {
			t.Errorf("PR-branch failures leaked into --branch-category main: %s", finding.Description)
		}
	}
	require.Equal(t, "main", res.Meta.BranchCategory, "filter context must be recorded")

	// pr: only pull_request runs; the failure finding appears (6/6 failures).
	svc = mkSvc()
	res, err = svc.Run(context.Background(), &Options{
		Repo: "example-org/example-repo", Since: testBase.Add(-24 * time.Hour),
		BranchCategory: "pr", IncludeFailures: true,
	})
	require.NoError(t, err)
	sawFailureFinding := false
	for _, finding := range res.Findings {
		if finding.Type == analyze.TypeFailure {
			sawFailureFinding = true
		}
	}
	require.True(t, sawFailureFinding, "pr category must analyze the PR runs")
}

func TestRun_BranchWithNoRuns_ErrorNamesTheBranch(t *testing.T) {
	f := baseFetcher() // all runs on main

	svc := &Service{Client: f, Store: nil, Prog: output.NewProgress()}
	_, err := svc.Run(context.Background(), &Options{
		Repo:   "example-org/example-repo",
		Since:  testBase.Add(-24 * time.Hour),
		Branch: "nope",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), `branch "nope"`,
		"error must name the branch filter instead of a generic preprocessing message")
}

// manyRunsFetcher builds a fetcher with n success runs for workflow 1.
func manyRunsFetcher(n int) *fakeFetcher {
	details := make([]model.RunDetail, n)
	runs := make([]model.WorkflowRun, n)
	for i := range n {
		details[i] = fakeRunDetail(int64(i+1), "success")
		runs[i] = details[i].Run
	}
	return &fakeFetcher{
		workflows: []model.Workflow{{ID: 1, Name: "CI"}},
		runs:      map[int64][]model.WorkflowRun{1: runs},
		details:   details,
	}
}

func TestRun_RateBudgetAbortsBeforeHydration(t *testing.T) {
	f := manyRunsFetcher(25) // 13 points: a full batch and a batch of five
	f.gqlRemaining = 1       // hydration is GraphQL: 0.8 * 1 leaves no points to spend

	svc := &Service{Client: f, Store: nil, Prog: output.NewProgress()}
	_, err := svc.Run(context.Background(), &Options{
		Repo:    "example-org/example-repo",
		Since:   testBase.Add(-24 * time.Hour),
		Verbose: true, // also exercises the budget log line
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "rate limit budget")
	require.Contains(t, err.Error(), "--since 7d", "abort message must be actionable")

	f.mu.Lock()
	defer f.mu.Unlock()
	require.Empty(t, f.hydratedIDs, "no hydration calls may be spent after a budget abort")
}

func TestRun_BudgetChecksGraphQLPoolNotCore(t *testing.T) {
	// Hydration spends GraphQL points; a depleted core pool (used only for
	// listing, which has already happened) must not abort the run.
	f := manyRunsFetcher(25)
	f.coreRemaining = 1

	svc := &Service{Client: f, Store: nil, Prog: output.NewProgress()}
	_, err := svc.Run(context.Background(), &Options{
		Repo:  "example-org/example-repo",
		Since: testBase.Add(-24 * time.Hour),
	})
	require.NoError(t, err, "low core pool must not abort GraphQL hydration")
}

func TestRun_BudgetAbortNamesGraphQLPool(t *testing.T) {
	f := manyRunsFetcher(25)
	f.gqlRemaining = 1

	svc := &Service{Client: f, Store: nil, Prog: output.NewProgress()}
	_, err := svc.Run(context.Background(), &Options{
		Repo:  "example-org/example-repo",
		Since: testBase.Add(-24 * time.Hour),
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "GraphQL", "abort message must name the exhausted pool")
}

func TestRun_RateLimitReadErrorIsNonFatal(t *testing.T) {
	f := baseFetcher()
	f.rateErr = errors.New("rate limit endpoint down")

	_, err := runService(t, f, nil)
	require.NoError(t, err, "an unreadable rate limit must not block analysis")
}

func TestRun_WorkflowWhoseRunsAllFailedStillGetsItsFailureReport(t *testing.T) {
	var details []model.RunDetail
	for id := int64(1); id <= 10; id++ {
		details = append(details, fakeRunDetail(id, "failure")) // IncludeFailures defaults to false
	}

	res, err := runService(t, fetcherFor(details...), nil)
	require.NoError(t, err)

	var failures []analyze.FailureDetail
	for _, f := range res.Findings {
		if d, ok := f.Detail.(analyze.FailureDetail); ok {
			failures = append(failures, d)
		}
	}
	require.Len(t, failures, 1)
	require.Equal(t, 10, failures[0].FailureCount)
	require.InDelta(t, 1.0, failures[0].FailureRate, 0.0001)

	require.Equal(t, 10, res.Meta.TotalRuns, "the report counts the runs it covers")
	require.False(t, res.Meta.TimeRange[0].IsZero())
	assertHasDiagnostic(t, res.Diagnostics, diag.KindPreprocess, "duration analysis is empty")
}

func TestRun_CacheLoadErrorFallsBackToFetch(t *testing.T) {
	// The run is listed as cached but its detail row cannot be loaded:
	// hydration must fetch it rather than dropping it.
	f := baseFetcher()
	st := &fakeStore{
		cachedRuns:    []model.WorkflowRun{f.details[0].Run},
		cachedDetails: nil, // LoadRunDetail errors for every ID
	}

	res, err := runService(t, f, st)
	require.NoError(t, err)
	require.Equal(t, 2, res.Meta.TotalRuns)

	f.mu.Lock()
	defer f.mu.Unlock()
	require.Contains(t, f.hydratedIDs, f.details[0].Run.ID,
		"a cached-but-unloadable run must be re-fetched")
}

func TestRun_RerunStatsReachFailureDetail(t *testing.T) {
	// Six unique runs: four successes, one genuine failure (so a failure
	// finding exists), and one run with two attempts. The failure detail
	// must carry a non-zero rerun rate computed from all attempts.
	var details []model.RunDetail
	for i := int64(1); i <= 4; i++ {
		details = append(details, fakeRunDetail(i, "success"))
	}
	details = append(details, fakeRunDetail(5, "failure"))
	attempt1 := fakeRunDetail(6, "failure")
	attempt2 := fakeRunDetail(6, "success")
	attempt2.Run.RunAttempt = 2
	attempt2.Run.UpdatedAt = attempt1.Run.UpdatedAt.Add(30 * time.Minute)
	details = append(details, attempt1, attempt2)

	f := fetcherFor(details...)

	res, err := runService(t, f, nil)
	require.NoError(t, err)

	var failure *analyze.FailureDetail
	for _, finding := range res.Findings {
		if d, ok := finding.Detail.(analyze.FailureDetail); ok {
			failure = &d
			break
		}
	}
	require.NotNil(t, failure, "expected a failure finding")
	require.Positive(t, failure.RerunRate,
		"rerun stats computed from all attempts must reach the failure detail")
}

func TestRun_MissingRunnerLabelsAggregatedIntoOneDiagnostic(t *testing.T) {
	f := baseFetcher()
	for i := range f.details {
		f.details[i].Jobs[0].Labels = nil
	}

	res, err := runService(t, f, nil)
	require.NoError(t, err)

	var labelDiags int
	for _, d := range res.Diagnostics {
		if strings.Contains(d.Message, "runner labels unavailable") {
			labelDiags++
			require.Contains(t, d.Message, "2 jobs", "count must aggregate across all runs")
		}
	}
	require.Equal(t, 1, labelDiags, "one aggregated diagnostic, not one per job/workflow: %v", res.Diagnostics)
}

func TestRun_CancellationMidHydrationReturnsError(t *testing.T) {
	// Ctrl+C lands while a workflow is hydrating. Run must return the
	// context error — not a normal-looking analysis built from whatever
	// subset happened to hydrate before the cancel.
	f := baseFetcher()
	ctx, cancel := context.WithCancel(context.Background())
	f.cancelDuringHydration = cancel

	svc := &Service{Client: f, Store: nil, Prog: output.NewProgress()}
	_, err := svc.Run(ctx, &Options{
		Repo:  "example-org/example-repo",
		Since: testBase.Add(-24 * time.Hour),
	})
	require.Error(t, err, "a cancelled run must not produce a normal-looking result")
	require.ErrorIs(t, err, context.Canceled)
}

func TestRun_TruncatedRunsAreNotCached(t *testing.T) {
	// A truncated detail (jobs/steps beyond the GraphQL per-query limit)
	// must be analyzed but never cached — a cached row would serve the
	// incomplete data forever.
	f := baseFetcher()
	f.details[1].Truncated = true

	st := &fakeStore{}
	_, err := runService(t, f, st)
	require.NoError(t, err)

	st.mu.Lock()
	defer st.mu.Unlock()
	savedIDs := make([]int64, 0, len(st.saved))
	for i := range st.saved {
		savedIDs = append(savedIDs, st.saved[i].Run.ID)
	}
	require.Contains(t, savedIDs, f.details[0].Run.ID, "complete run must be cached")
	require.NotContains(t, savedIDs, f.details[1].Run.ID, "truncated run must not be cached")
}

func TestRun_FilterContextRecordedInMeta(t *testing.T) {
	// A JSON/LLM consumer comparing two reports must be able to tell whether
	// one of them was filtered — otherwise a --branch main report and an
	// all-branches report look interchangeable.
	f := baseFetcher()

	svc := &Service{Client: f, Store: nil, Prog: output.NewProgress()}
	res, err := svc.Run(context.Background(), &Options{
		Repo:     "example-org/example-repo",
		Since:    testBase.Add(-24 * time.Hour),
		Branch:   "main",
		Workflow: "CI",
	})
	require.NoError(t, err)
	require.Equal(t, "main", res.Meta.Branch)
	require.Equal(t, "CI", res.Meta.Workflow)
	require.Equal(t, testBase.Add(-24*time.Hour), res.Meta.Since)
}

func TestRun_WorkflowFilterMatchingNothingListsAvailable(t *testing.T) {
	f := baseFetcher()
	f.workflows = append(f.workflows, model.Workflow{ID: 2, Name: "Deploy"})

	svc := &Service{Client: f, Store: nil, Prog: output.NewProgress()}
	_, err := svc.Run(context.Background(), &Options{
		Repo:     "example-org/example-repo",
		Since:    testBase.Add(-24 * time.Hour),
		Workflow: "Depoy", // typo
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), `"Depoy"`, "the typo'd filter must be named")
	require.Contains(t, err.Error(), "Deploy", "available workflow names help fix the typo")
	require.Contains(t, err.Error(), "CI")
}

func TestRun_NoRunsErrorMentionsWorkflowFilter(t *testing.T) {
	f := baseFetcher()
	f.runs = map[int64][]model.WorkflowRun{} // workflow exists, no runs

	svc := &Service{Client: f, Store: nil, Prog: output.NewProgress()}
	_, err := svc.Run(context.Background(), &Options{
		Repo:     "example-org/example-repo",
		Since:    testBase.Add(-24 * time.Hour),
		Workflow: "CI",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), `workflow "CI"`,
		"an active filter that produced zero runs must be visible in the error")
}

func TestRun_RegressionsEnrichedWithCommitContext(t *testing.T) {
	// 20 runs at ~2min then 10 at ~5min: a confirmed regression whose
	// commit context (files, +/-, ci-config vs code) must be attached.
	var details []model.RunDetail
	for i := int64(1); i <= 30; i++ {
		d := fakeRunDetail(i, "success")
		dur := 2 * time.Minute
		if i > 20 {
			dur = 5 * time.Minute
			d.Run.HeadSHA = "regress-sha"
		}
		d.Run.CreatedAt = testBase.Add(time.Duration(i) * time.Hour)
		d.Run.StartedAt = d.Run.CreatedAt
		d.Run.UpdatedAt = d.Run.CreatedAt.Add(dur)
		d.Jobs[0].StartedAt = d.Run.CreatedAt
		d.Jobs[0].CompletedAt = d.Run.CreatedAt.Add(dur)
		// deterministic jitter so stats aren't degenerate
		d.Jobs[0].CompletedAt = d.Jobs[0].CompletedAt.Add(time.Duration(i%3) * time.Second)
		details = append(details, d)
	}
	f := fetcherFor(details...)
	f.commitInfo = github.CommitInfo{FilesChanged: 3, Additions: 42, Deletions: 7, CIConfigChange: true}

	svc := &Service{Client: f, Store: nil, Prog: output.NewProgress()}
	res, err := svc.Run(context.Background(), &Options{
		Repo:  "example-org/example-repo",
		Since: testBase.Add(-24 * time.Hour),
	})
	require.NoError(t, err)

	enriched := false
	for _, finding := range res.Findings {
		d, ok := finding.Detail.(analyze.ChangePointDetail)
		if ok && d.Category == analyze.CategoryRegression {
			enriched = true
			require.Equal(t, "ci-config", d.CommitKind)
			require.Equal(t, 3, d.CommitFilesChanged)
			require.Equal(t, 42, d.CommitAdditions)
		}
	}
	require.True(t, enriched, "expected an enriched regression finding")
}

func TestRun_ListWorkflowsErrorNotDoubleWrapped(t *testing.T) {
	// The client already wraps its error with "list workflows:"; the service
	// must not add the same prefix again.
	f := baseFetcher()
	f.listWorkflowErr = errors.New(`list workflows: GET "https://api.github.com/...": 404`)

	_, err := runService(t, f, nil)
	require.Error(t, err)
	require.Equal(t, 1, strings.Count(err.Error(), "list workflows:"),
		"error prefix duplicated: %v", err)
}

func TestRun_StaleCachedRunIsRefetched(t *testing.T) {
	// Run 1 was cached at attempt 1; it has since been re-run (newer
	// UpdatedAt, attempt 2). The listing's fresh metadata must win over
	// bare ID membership in the cache.
	f := baseFetcher()
	stale := f.details[0]
	stale.Run.UpdatedAt = stale.Run.UpdatedAt.Add(-time.Hour) // cached copy is older
	stale.Run.Conclusion = "failure"

	st := &fakeStore{
		cachedRuns:    []model.WorkflowRun{stale.Run},
		cachedDetails: map[int64]*model.RunDetail{stale.Run.ID: &stale},
	}

	_, err := runService(t, f, st)
	require.NoError(t, err)

	f.mu.Lock()
	defer f.mu.Unlock()
	require.True(t, slices.Contains(f.hydratedIDs, stale.Run.ID),
		"run with newer UpdatedAt in the listing must be re-fetched, got hydrated IDs %v", f.hydratedIDs)
}

func TestRun_FreshCachedRunServedFromCache(t *testing.T) {
	// Cached copy has the same UpdatedAt as the listing: serve from cache,
	// no hydration call for it.
	f := baseFetcher()
	cached := f.details[0]

	st := &fakeStore{
		cachedRuns:    []model.WorkflowRun{cached.Run},
		cachedDetails: map[int64]*model.RunDetail{cached.Run.ID: &cached},
	}

	_, err := runService(t, f, st)
	require.NoError(t, err)

	f.mu.Lock()
	defer f.mu.Unlock()
	require.False(t, slices.Contains(f.hydratedIDs, cached.Run.ID),
		"up-to-date cached run must not be re-fetched, got hydrated IDs %v", f.hydratedIDs)
}

func TestCountRuns_CountsStaleRunsAsUncached(t *testing.T) {
	fresh := fakeRunDetail(1, "success").Run
	staleCached := fakeRunDetail(2, "failure").Run
	staleListed := staleCached
	staleListed.UpdatedAt = staleListed.UpdatedAt.Add(time.Hour) // re-run since caching
	staleListed.RunAttempt = 2

	st := &fakeStore{cachedRuns: []model.WorkflowRun{fresh, staleCached}}
	svc := &Service{Store: st, Prog: output.NewProgress()}

	wfRuns := []workflowRuns{
		{wf: model.Workflow{ID: 1, Name: "CI"}, runs: []model.WorkflowRun{fresh, staleListed}},
	}
	total, uncached, _ := countRuns(wfRuns, svc.buildCacheIndex(wfRuns, testBase.Add(-24*time.Hour)))

	require.Equal(t, 2, total)
	require.Equal(t, 1, uncached, "the re-run run must be counted as needing a fetch")
}

func TestRun_CacheSaveFailureSurfacesInDiagnostics(t *testing.T) {
	f := baseFetcher()
	st := &fakeStore{saveErr: errors.New("disk full")}

	res, err := runService(t, f, st)
	require.NoError(t, err)
	assertHasDiagnostic(t, res.Diagnostics, diag.KindCache, "failed to cache")
}

func TestRun_LatestRateLimitRetryTimeReachesMeta(t *testing.T) {
	sooner := testBase.Add(10 * time.Minute)
	later := testBase.Add(25 * time.Minute)
	limited := func(retryAt time.Time) diag.Diagnostic {
		d := diag.New(diag.Warn, diag.KindRateLimit, "graphql", "GitHub rate limit hit")
		d.RetryAt = retryAt
		return d
	}
	f := baseFetcher()
	f.hydrateWarnings = []diag.Diagnostic{limited(later), limited(sooner)}

	res, err := runService(t, f, nil)
	require.NoError(t, err)
	require.True(t, later.Equal(res.Meta.RetryAt), "got %s", res.Meta.RetryAt)
}

func TestRun_NoRetryTimeWithoutARateLimit(t *testing.T) {
	res, err := runService(t, baseFetcher(), nil)
	require.NoError(t, err)
	require.True(t, res.Meta.RetryAt.IsZero())
}

func TestRun_SkippedRunsAreNotHydrated(t *testing.T) {
	f := fetcherFor(
		fakeRunDetail(1, "success"), fakeRunDetail(2, "success"),
		fakeRunDetail(3, "skipped"), fakeRunDetail(4, "skipped"),
	)

	res, err := runService(t, f, nil)
	require.NoError(t, err)

	slices.Sort(f.hydratedIDs)
	require.Equal(t, []int64{1, 2}, f.hydratedIDs, "a skipped run has no timed jobs to fetch")
	require.Empty(t, res.Meta.Incomplete, "a run that never ran is not missing run details")
}

func TestCountRuns_SkippedRunsNeedNoFetch(t *testing.T) {
	wfRuns := []workflowRuns{{
		wf:   model.Workflow{ID: 1, Name: "CI"},
		runs: []model.WorkflowRun{fakeRunDetail(1, "success").Run, fakeRunDetail(2, "skipped").Run},
	}}
	total, uncached, _ := countRuns(wfRuns, nil)

	require.Equal(t, 2, total)
	require.Equal(t, 1, uncached, "the rate budget must not pay for runs that are never fetched")
}

func TestRun_BudgetCountsPointsNotBatches(t *testing.T) {
	// 400 uncached runs are 20 batches, and GitHub charges 10 points for each.
	f := manyRunsFetcher(400)
	f.gqlRemaining = 150

	_, err := runService(t, f, nil)
	require.ErrorContains(t, err, "~200 GraphQL points")
	require.ErrorContains(t, err, "rate limit budget")

	f.mu.Lock()
	defer f.mu.Unlock()
	require.Empty(t, f.hydratedIDs)
}

func TestCountRuns_PricesEachWorkflowsBatchesSeparately(t *testing.T) {
	one := func(wfID, runID int64) workflowRuns {
		run := fakeRunDetail(runID, "success").Run
		run.WorkflowID = wfID
		return workflowRuns{wf: model.Workflow{ID: wfID}, runs: []model.WorkflowRun{run}}
	}
	var thirtyWorkflows []workflowRuns
	for i := int64(1); i <= 30; i++ {
		thirtyWorkflows = append(thirtyWorkflows, one(i, i))
	}
	_, uncached, points := countRuns(thirtyWorkflows, nil)

	require.Equal(t, 30, uncached)
	require.Equal(t, 30, points, "a batch costs at least one point, however small")
}

func TestRun_BranchCategoryWhoseRunsAllFailedToHydrateSaysSo(t *testing.T) {
	pr := fakeRunDetail(3, "success")
	pr.Run.Event = "pull_request"
	f := fetcherFor(fakeRunDetail(1, "success"), fakeRunDetail(2, "success"), pr)
	f.details = f.details[:2] // the pull_request run is listed but never hydrated
	f.hydrateWarnings = []diag.Diagnostic{diag.New(diag.Warn, diag.KindRateLimit, "graphql",
		"GitHub rate limit hit (API rate limit already exceeded); skipped hydration of 1 runs")}

	svc := &Service{Client: f, Prog: output.NewProgress()}
	_, err := svc.Run(context.Background(), &Options{
		Repo: "example-org/example-repo", Since: testBase.Add(-24 * time.Hour),
		BranchCategory: preprocess.CategoryPR,
	})
	require.ErrorContains(t, err, "none of the 1 listed runs could be fetched")
	require.ErrorContains(t, err, "GitHub rate limit hit")
}

func runDetailAt(id, workflowID int64, created time.Time) model.RunDetail {
	d := fakeRunDetail(id, "success")
	d.Run.WorkflowID = workflowID
	d.Run.CreatedAt, d.Run.StartedAt, d.Run.UpdatedAt = created, created.Add(5*time.Second), created.Add(3*time.Minute)
	d.Jobs[0].StartedAt, d.Jobs[0].CompletedAt = created.Add(10*time.Second), created.Add(2*time.Minute)
	return d
}

func TestRun_ReadsTheFiftyRunsBeforeTheWindowOfEachWorkflowThatRanInIt(t *testing.T) {
	since := testBase
	f := &fakeFetcher{
		workflows: []model.Workflow{{ID: 1, Name: "Busy"}, {ID: 2, Name: "Sparse"}, {ID: 3, Name: "Idle"}, {ID: 4, Name: "New"}},
		runs:      make(map[int64][]model.WorkflowRun),
		earlier:   make(map[int64][]model.WorkflowRun),
	}
	id := int64(0)
	add := func(into map[int64][]model.WorkflowRun, workflowID int64, n int, from time.Time) {
		for i := range n {
			id++
			d := runDetailAt(id, workflowID, from.Add(time.Duration(i)*time.Minute))
			f.details = append(f.details, d)
			into[workflowID] = append(into[workflowID], d.Run)
		}
	}
	earlierThatDay := since.Add(-6 * time.Hour)
	add(f.runs, 1, 60, earlierThatDay)
	add(f.runs, 1, 30, since)
	add(f.runs, 2, 5, earlierThatDay)
	add(f.runs, 2, 10, since)
	add(f.runs, 3, 4, earlierThatDay)
	add(f.runs, 4, 10, since)
	add(f.earlier, 2, 80, since.AddDate(0, 0, -40))

	svc := &Service{Client: f, Prog: output.NewProgress()}
	res, err := svc.Run(context.Background(), &Options{Repo: "example-org/example-repo", Since: since, Now: since.Add(48 * time.Hour)})
	require.NoError(t, err)

	assert.ElementsMatch(t, []topUp{{workflowID: 2, before: since, n: 45}, {workflowID: 4, before: since, n: 50}}, f.topUps,
		"a workflow that ran in the window is asked for what its listing lacks of fifty runs before it")
	assert.Equal(t, 50, res.Meta.TotalRuns, "the window's runs; the lead is not counted")
	assert.Len(t, f.hydratedIDs, 60+30+5+10+4+10+45)
	require.NotNil(t, res.Overview)
	for _, row := range res.Overview.Rows {
		assert.NotEqual(t, "Idle", row.Workflow, "a workflow with runs before the window only has no job time in it")
	}
}

func TestRun_CachedRunFromBeforeTheWindowIsNotFetchedAgain(t *testing.T) {
	since := testBase
	window := runDetailAt(1, 1, since.Add(time.Hour))
	old := runDetailAt(2, 1, since.AddDate(0, 0, -40))
	f := fetcherFor(window)
	f.details = append(f.details, old)
	f.earlier = map[int64][]model.WorkflowRun{1: {old.Run}}
	st := &fakeStore{
		cachedRuns:    []model.WorkflowRun{old.Run},
		cachedDetails: map[int64]*model.RunDetail{2: &old},
	}

	svc := &Service{Client: f, Store: st, Prog: output.NewProgress()}
	_, err := svc.Run(context.Background(), &Options{Repo: "example-org/example-repo", Since: since, Now: since.Add(48 * time.Hour)})
	require.NoError(t, err)

	assert.Equal(t, []int64{1}, f.hydratedIDs)
}

func TestRun_WindowWithoutRunsIsStillAnErrorWhenTheLeadHasSome(t *testing.T) {
	since := testBase
	lead := runDetailAt(1, 1, since.AddDate(0, 0, -2))
	f := fetcherFor(lead)

	svc := &Service{Client: f, Prog: output.NewProgress()}
	_, err := svc.Run(context.Background(), &Options{Repo: "example-org/example-repo", Since: since})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "no runs found")
}

// shiftOffTheDefaultBranch is sixty hourly runs whose job gets slower at run
// 30; every fourth run is a push to trunk and the rest are pull-request runs.
func shiftOffTheDefaultBranch(since time.Time) []model.RunDetail {
	details := make([]model.RunDetail, 60)
	for i := range details {
		d := runDetailAt(int64(i+1), 1, since.Add(time.Duration(i)*time.Hour))
		if i >= 30 {
			d.Jobs[0].CompletedAt = d.Jobs[0].CompletedAt.Add(time.Minute)
			d.Run.UpdatedAt = d.Run.UpdatedAt.Add(time.Minute)
		}
		d.Run.Event, d.Run.HeadBranch, d.Run.HeadSHA = "pull_request", "feature", fmt.Sprintf("pr-%02d", i)
		if i%4 == 0 {
			d.Run.Event, d.Run.HeadBranch, d.Run.HeadSHA = "push", "trunk", fmt.Sprintf("trunk-%02d", i)
		}
		details[i] = d
	}
	return details
}

func changePointOf(t *testing.T, res *analyze.AnalysisResult) analyze.ChangePointDetail {
	t.Helper()
	for _, f := range res.Findings {
		if d, ok := f.Detail.(analyze.ChangePointDetail); ok && f.Type == analyze.TypeChangepoint {
			return d
		}
	}
	require.Fail(t, "no change point found")
	return analyze.ChangePointDetail{}
}

func TestRun_AChangePointNamesACommitOnTheDefaultBranch(t *testing.T) {
	since := testBase
	f := fetcherFor(shiftOffTheDefaultBranch(since)...)
	f.defaultBranch = "trunk"

	svc := &Service{Client: f, Prog: output.NewProgress()}
	res, err := svc.Run(context.Background(), &Options{Repo: "example-org/example-repo", Since: since, Now: since.Add(72 * time.Hour)})
	require.NoError(t, err)

	point := changePointOf(t, &res)
	assert.Equal(t, "trunk-32", point.CommitSHA)
	assert.Equal(t, "trunk", point.CommitBranch)
}

func TestRun_WithoutTheDefaultBranchAChangePointNamesTheRunWhereItStarts(t *testing.T) {
	since := testBase
	f := fetcherFor(shiftOffTheDefaultBranch(since)...)
	f.defaultBranchErr = errors.New("boom")

	svc := &Service{Client: f, Prog: output.NewProgress()}
	res, err := svc.Run(context.Background(), &Options{Repo: "example-org/example-repo", Since: since, Now: since.Add(72 * time.Hour)})
	require.NoError(t, err)

	point := changePointOf(t, &res)
	assert.Equal(t, "pr-30", point.CommitSHA)
	assert.Empty(t, point.CommitBranch)
	require.NotEmpty(t, res.Diagnostics)
	assert.Contains(t, res.Diagnostics[len(res.Diagnostics)-1].Message+res.Diagnostics[0].Message, "default branch")
}

func TestRun_CancelledWhileReadingTheDefaultBranchIsAnError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := fetcherFor(shiftOffTheDefaultBranch(testBase)...)
	f.defaultBranchErr = context.Canceled
	f.cancelDuringHydration = nil
	svc := &Service{Client: cancelOnDefaultBranch{f, cancel}, Prog: output.NewProgress()}

	_, err := svc.Run(ctx, &Options{Repo: "example-org/example-repo", Since: testBase, Now: testBase.Add(72 * time.Hour)})

	require.ErrorIs(t, err, context.Canceled)
}

type cancelOnDefaultBranch struct {
	*fakeFetcher
	cancel context.CancelFunc
}

func (c cancelOnDefaultBranch) DefaultBranch(context.Context) (string, error) {
	c.cancel()
	return "", context.Canceled
}

func TestRun_TheResultCarriesAShortlistBuiltFromItsOverview(t *testing.T) {
	f := fetcherFor(shiftOffTheDefaultBranch(testBase)...)

	svc := &Service{Client: f, Prog: output.NewProgress()}
	res, err := svc.Run(context.Background(), &Options{Repo: "example-org/example-repo", Since: testBase, Now: testBase.Add(72 * time.Hour)})
	require.NoError(t, err)

	require.NotNil(t, res.Overview)
	require.NotEmpty(t, res.Shortlist)
	assert.Equal(t, analyze.BuildShortlist(&res), res.Shortlist)
}

type cancelOnCommitLookup struct {
	*fakeFetcher
	cancel context.CancelFunc
}

func (f cancelOnCommitLookup) GetCommitInfo(ctx context.Context, _ string) (github.CommitInfo, error) {
	f.cancel()
	return github.CommitInfo{}, ctx.Err()
}

func TestServiceRun_CancelledAfterFetchingIsAnError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := cancelOnCommitLookup{fetcherFor(shiftOffTheDefaultBranch(testBase)...), cancel}
	f.defaultBranch = "trunk"
	svc := Service{Client: f, Prog: output.NewProgressQuiet()}

	_, err := svc.Run(ctx, &Options{Repo: "example-org/example-repo", Since: testBase, Now: testBase.Add(7 * 24 * time.Hour)})

	require.ErrorIs(t, err, context.Canceled)
}
