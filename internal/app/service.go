// Package app contains the application-level orchestration for ci-snitch.
package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/vertti/ci-snitch/internal/analyze"
	"github.com/vertti/ci-snitch/internal/diag"
	"github.com/vertti/ci-snitch/internal/github"
	"github.com/vertti/ci-snitch/internal/model"
	"github.com/vertti/ci-snitch/internal/output"
	"github.com/vertti/ci-snitch/internal/preprocess"
)

// WorkflowFetcher abstracts the GitHub API client.
type WorkflowFetcher interface {
	ListWorkflows(ctx context.Context) ([]model.Workflow, error)
	FetchRuns(ctx context.Context, workflowID int64, since time.Time, branch string) ([]model.WorkflowRun, []diag.Diagnostic, error)
	FetchRunsBefore(ctx context.Context, workflowID int64, before time.Time, n int, branch string) ([]model.WorkflowRun, error)
	DefaultBranch(ctx context.Context) (string, error)
	FetchRunDetailsGraphQL(ctx context.Context, runs []model.WorkflowRun) ([]model.RunDetail, []diag.Diagnostic)
	RateLimit(ctx context.Context) (github.RateLimitStatus, error)
	GetCommitInfo(ctx context.Context, sha string) (github.CommitInfo, error)
}

// RunStore abstracts the SQLite store.
type RunStore interface {
	RunsSince(workflowID int64, since time.Time) ([]model.WorkflowRun, error)
	IncompleteRunIDs() ([]int64, error)
	LoadRunDetailsByIDs(ids []int64) ([]model.RunDetail, error)
	SaveRunDetails(details []model.RunDetail) error
}

// Options configures an analysis run.
type Options struct {
	Repo            string
	Branch          string
	BranchCategory  string // "pr", "main", or "" (all): selects runs by event
	Since           time.Time
	Workflow        string
	IncludeFailures bool
	Verbose         bool
	// Now is when the scan's window ends; zero means the time the scan starts.
	Now time.Time
}

// Service orchestrates the fetch → preprocess → analyze pipeline.
type Service struct {
	Client WorkflowFetcher
	Store  RunStore // nil to skip caching
	Prog   *output.Progress
}

// Change-point detection judges a shift from the runs before it, so a scan
// also reads the leadRuns runs before its window of each workflow that ran in
// it. Every other analyzer reads the window only.
const leadRuns = 50

// rateLimitSafetyMargin is the fraction of remaining rate limit we refuse to exceed.
const rateLimitSafetyMargin = 0.80

// Run executes the full analysis pipeline and returns the result.
func (s *Service) Run(ctx context.Context, opts *Options) (analyze.AnalysisResult, error) {
	// No return path may leave a dangling status line; Done is idempotent,
	// so the mid-run Done calls that end the fetch phase stay.
	defer s.Prog.Done()
	windowEnd := cmp.Or(opts.Now, time.Now())
	// Fetch workflows
	s.Prog.Status("Discovering workflows...")
	// The client wraps its own errors with context ("list workflows: ...").
	workflows, err := s.Client.ListWorkflows(ctx)
	if err != nil {
		return analyze.AnalysisResult{}, err
	}

	var targets []model.Workflow
	for _, wf := range workflows {
		if opts.Workflow == "" || wf.Name == opts.Workflow {
			targets = append(targets, wf)
		}
	}
	if opts.Workflow != "" && len(targets) == 0 {
		return analyze.AnalysisResult{}, unknownWorkflowError(workflows, opts.Workflow)
	}
	if opts.Verbose {
		s.Prog.Log("Found %d workflows (%d targeted)", len(workflows), len(targets))
	}

	sc, err := s.scan(ctx, targets, opts, true)
	if err != nil {
		return analyze.AnalysisResult{}, err
	}
	pipelineDiags, filtered, allDetails := sc.diags, sc.filtered, sc.all

	s.Prog.Status("Analyzing %d runs...", len(filtered))

	// Run analysis
	analyzeStart := time.Now()
	engine := analyze.NewEngine(analyze.DefaultAnalyzers()...)
	defaultBranch, branchDiags, err := s.defaultBranch(ctx)
	if err != nil {
		return analyze.AnalysisResult{}, err
	}
	pipelineDiags = append(pipelineDiags, branchDiags...)
	engine.DefaultBranch = defaultBranch
	workflowNames := make(map[int64]string, len(workflows))
	for _, wf := range workflows {
		workflowNames[wf.ID] = wf.Name
	}
	result := engine.RunWithLead(ctx, prepareLead(sc.lead, opts), filtered, allDetails, sc.rerunStats, workflowNames)
	result.Meta.Repo = opts.Repo
	result.Meta.Branch = opts.Branch
	result.Meta.BranchCategory = opts.BranchCategory
	result.Meta.Workflow = opts.Workflow
	result.Meta.Since = opts.Since
	result.Overview = analyze.BuildOverview(filtered, allDetails, workflowNames, opts.Since, windowEnd)
	result.Shortlist = analyze.BuildShortlist(&result)
	result.Meta.Incomplete = sc.incomplete
	result.Meta.RetryAt = latestRetryTime(pipelineDiags)
	result.Diagnostics = append(result.Diagnostics, pipelineDiags...)

	// Summarize any jobs missing runner labels (GraphQL doesn't expose them).
	// Emit a single aggregated diagnostic instead of one per workflow/batch.
	if missing := countJobsMissingLabels(allDetails); missing > 0 {
		result.Diagnostics = append(result.Diagnostics, diag.New(
			diag.Info, diag.KindPartialData, "global",
			fmt.Sprintf("runner labels unavailable for %d jobs (cost estimates use default 1x Linux rate)",
				missing),
		))
	}

	s.enrichRegressions(ctx, &result)
	if err := ctx.Err(); err != nil {
		return analyze.AnalysisResult{}, err
	}

	s.Prog.Done()
	if opts.Verbose {
		s.Prog.Log("Analyze: %s", time.Since(analyzeStart))
	}

	return result, nil
}

// scan is what the analyzers read: the window's runs, selected by the run
// filters and without retried attempts, and the lead before the window.
type scan struct {
	lead       []model.RunDetail
	all        []model.RunDetail
	filtered   []model.RunDetail // successful first attempts unless failures are included
	rerunStats map[int64]preprocess.RerunStats
	incomplete []analyze.IncompleteWorkflow
	diags      []diag.Diagnostic
}

// scan lists and hydrates the runs of workflows, and with withLead the runs
// before the window that change-point detection reads.
func (s *Service) scan(ctx context.Context, workflows []model.Workflow, opts *Options, withLead bool) (scan, error) {
	// Diagnostics from fetch/hydrate/preprocess are collected here and attached
	// to the result so every output format (JSON, LLM, ...) sees them — the CLI
	// prints result.Diagnostics to stderr after the run.
	var pipelineDiags []diag.Diagnostic

	// Phase 1: fetch run lists (cheap — paginated listing, no hydration)
	allWfRuns, listDiags, err := s.fetchRunLists(ctx, workflows, opts)
	if err != nil {
		return scan{}, err
	}
	pipelineDiags = append(pipelineDiags, listDiags...)
	if withLead {
		pipelineDiags = append(pipelineDiags, s.fetchLead(ctx, allWfRuns, opts)...)
	}

	// Cache state is read once and shared by the budget and hydration
	// phases — they previously each rebuilt it with repeated store queries.
	cache := s.buildCacheIndex(allWfRuns, opts.Since)
	totalRuns, uncachedRuns, points := countRuns(allWfRuns, cache)

	// Estimate API cost and check rate limit budget
	if err := s.checkRateBudget(ctx, totalRuns, uncachedRuns, points, opts); err != nil {
		return scan{}, err
	}

	// Phase 2: hydrate runs (expensive — 1 API call per uncached run)
	allDetails, hydrateDiags, err := s.hydrateAll(ctx, allWfRuns, cache, opts.Verbose)
	if err != nil {
		return scan{}, err
	}
	pipelineDiags = append(pipelineDiags, hydrateDiags...)
	leadDetails, allDetails := splitAt(allDetails, opts.Since)
	windowRuns := listedSince(allWfRuns, opts.Since)
	incomplete := incompleteWorkflows(windowRuns, allDetails, opts.BranchCategory)
	s.Prog.Done()

	if err := nothingToAnalyze(windowRuns, allDetails, hydrateDiags, opts); err != nil {
		return scan{}, err
	}

	// Apply run-selection filters (--branch-category, --branch) to the full
	// set so every consumer respects them: failure rates, rerun stats, and
	// cost all read allDetails, not just the duration series.
	allDetails, err = applyRunFilters(allDetails, opts)
	if err != nil {
		return scan{}, err
	}

	// Compute rerun stats before deduplication (needs to see all attempts)
	rerunStats := preprocess.ComputeRerunStats(allDetails)

	// Deduplicate retried runs for all downstream consumers.
	// This is separate from the dedup inside preprocess.Run — that one only applies
	// to its filtered output, but allDetails is passed directly to the engine.
	allDetails = preprocess.DeduplicateRetries(allDetails)

	// Preprocess: branch filter + failure exclusion
	ppStart := time.Now()
	filtered, ppWarnings := preprocess.Run(allDetails, preprocess.Options{
		Branch:          opts.Branch,
		IncludeFailures: opts.IncludeFailures,
	})
	if opts.Verbose {
		s.Prog.Log("Preprocess: %s", time.Since(ppStart))
	}
	pipelineDiags = append(pipelineDiags, ppWarnings...)

	if len(filtered) == 0 {
		// Nothing to time, but the failure and cost analyzers read allDetails.
		pipelineDiags = append(pipelineDiags, diag.New(
			diag.Warn, diag.KindPreprocess, "global",
			fmt.Sprintf("none of the %d selected runs is a successful first attempt: duration analysis is empty, failure and cost analysis cover all of them",
				len(allDetails)),
		))
	}
	return scan{
		lead: leadDetails, all: allDetails, filtered: filtered, rerunStats: rerunStats,
		incomplete: incomplete, diags: pipelineDiags,
	}, nil
}

// defaultBranch reads the repository's default branch. A failed request is
// a diagnostic, and a change point then names the commit of the run where it
// starts; a cancelled scan is an error.
func (s *Service) defaultBranch(ctx context.Context) (string, []diag.Diagnostic, error) {
	branch, err := s.Client.DefaultBranch(ctx)
	if ctx.Err() != nil {
		return "", nil, ctx.Err()
	}
	if err != nil {
		return "", []diag.Diagnostic{diag.Errorf(diag.KindNetwork, "global", err,
			"could not read the default branch, so a change point names the commit of the run where it starts: %v", err)}, nil
	}
	return branch, nil, nil
}

// fetchLead adds the runs before the window to the list of each workflow that
// ran in it: one request each. The listing is by day, so it already holds the
// runs from earlier on the window's first day. A request that fails costs
// that workflow its lead, not the scan.
func (s *Service) fetchLead(ctx context.Context, allWfRuns []workflowRuns, opts *Options) []diag.Diagnostic {
	if opts.Since.IsZero() {
		return nil
	}
	var (
		diags []diag.Diagnostic
		mu    sync.Mutex
	)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(4)
	for i := range allWfRuns {
		inWindow, inLead := 0, 0
		for j := range allWfRuns[i].runs {
			if allWfRuns[i].runs[j].CreatedAt.Before(opts.Since) {
				inLead++
			} else {
				inWindow++
			}
		}
		if inWindow == 0 || inLead >= leadRuns {
			continue
		}
		g.Go(func() error {
			wf := allWfRuns[i].wf
			earlier, err := s.Client.FetchRunsBefore(gctx, wf.ID, opts.Since, leadRuns-inLead, opts.Branch)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				diags = append(diags, diag.Errorf(diag.KindNetwork, wf.Name, err,
					"could not read the runs of %q before the window, so a shift at its start may be missed: %v", wf.Name, err))
				return nil
			}
			allWfRuns[i].runs = append(allWfRuns[i].runs, earlier...)
			return nil
		})
	}
	_ = g.Wait()
	return diags
}

// earliestRun is when the oldest of the runs was created, or fallback when
// none is older than it.
func earliestRun(runs []model.WorkflowRun, fallback time.Time) time.Time {
	earliest := fallback
	for i := range runs {
		if runs[i].CreatedAt.Before(earliest) {
			earliest = runs[i].CreatedAt
		}
	}
	return earliest
}

// splitAt separates the runs created before since, the lead, from the window's.
func splitAt(details []model.RunDetail, since time.Time) (lead, window []model.RunDetail) {
	for i := range details {
		if details[i].Run.CreatedAt.Before(since) {
			lead = append(lead, details[i])
		} else {
			window = append(window, details[i])
		}
	}
	return lead, window
}

// listedSince is the run lists without the runs created before since.
func listedSince(allWfRuns []workflowRuns, since time.Time) []workflowRuns {
	window := make([]workflowRuns, len(allWfRuns))
	for i := range allWfRuns {
		window[i].wf = allWfRuns[i].wf
		for j := range allWfRuns[i].runs {
			if !allWfRuns[i].runs[j].CreatedAt.Before(since) {
				window[i].runs = append(window[i].runs, allWfRuns[i].runs[j])
			}
		}
	}
	return window
}

// prepareLead selects and filters the lead as the window's runs are.
func prepareLead(details []model.RunDetail, opts *Options) analyze.Lead {
	selected, err := applyRunFilters(details, opts)
	if err != nil {
		return analyze.Lead{Since: opts.Since}
	}
	all := preprocess.DeduplicateRetries(selected)
	filtered, _ := preprocess.Run(all, preprocess.Options{Branch: opts.Branch, IncludeFailures: opts.IncludeFailures})
	return analyze.Lead{Details: filtered, AllDetails: all, Since: opts.Since}
}

// maxCommitLookups bounds the per-scan REST spend on change-point context.
const maxCommitLookups = 10

// enrichRegressions annotates confirmed regressions with their commit's
// changed-file stats and a ci-config vs code classification — a workflow-file
// change is the first suspect for a CI regression. Best-effort: lookup
// failures leave the finding unannotated.
func (s *Service) enrichRegressions(ctx context.Context, result *analyze.AnalysisResult) {
	infoBySHA := make(map[string]github.CommitInfo)
	lookups := 0
	for i := range result.Findings {
		if t := result.Findings[i].Type; t != analyze.TypeChangepoint && t != analyze.TypeStepChangepoint {
			continue
		}
		d, ok := result.Findings[i].Detail.(analyze.ChangePointDetail)
		if !ok || d.Category != analyze.CategoryRegression || d.CommitSHA == "" {
			continue
		}
		info, seen := infoBySHA[d.CommitSHA]
		if !seen {
			if lookups >= maxCommitLookups {
				continue
			}
			lookups++
			var err error
			info, err = s.Client.GetCommitInfo(ctx, d.CommitSHA)
			if err != nil {
				continue
			}
			infoBySHA[d.CommitSHA] = info
		}
		d.CommitFilesChanged = info.FilesChanged
		d.CommitAdditions = info.Additions
		d.CommitDeletions = info.Deletions
		d.CommitKind = analyze.CommitKindCode
		if info.CIConfigChange {
			d.CommitKind = analyze.CommitKindCIConfig
		}
		result.Findings[i].Detail = d
	}
}

// applyRunFilters narrows allDetails by --branch-category (PR failures are
// expected during development; default-branch failures are incidents) and
// --branch, erroring with the active filter's name when nothing remains.
func applyRunFilters(allDetails []model.RunDetail, opts *Options) ([]model.RunDetail, error) {
	if opts.BranchCategory != "" && opts.BranchCategory != preprocess.CategoryAll {
		before := len(allDetails)
		allDetails = preprocess.FilterByEventCategory(allDetails, opts.BranchCategory)
		if len(allDetails) == 0 {
			return nil, fmt.Errorf(
				"no runs found for --branch-category %q for %s since %s (%d runs in other categories)",
				opts.BranchCategory, opts.Repo, opts.Since.Format("2006-01-02"), before)
		}
	}
	if opts.Branch != "" {
		before := len(allDetails)
		allDetails = preprocess.FilterByBranch(allDetails, opts.Branch)
		if len(allDetails) == 0 {
			return nil, fmt.Errorf(
				"no runs found for branch %q for %s since %s (%d runs on other branches)",
				opts.Branch, opts.Repo, opts.Since.Format("2006-01-02"), before)
		}
	}
	return allDetails, nil
}

type workflowRuns struct {
	wf   model.Workflow
	runs []model.WorkflowRun
}

// unknownWorkflowError names the typo'd filter and lists what exists —
// silently matching nothing looked like an empty repository.
func unknownWorkflowError(workflows []model.Workflow, filter string) error {
	names := make([]string, 0, len(workflows))
	for _, wf := range workflows {
		names = append(names, wf.Name)
	}
	slices.Sort(names)
	if len(names) > 15 {
		names = append(names[:15], "…")
	}
	return fmt.Errorf("workflow %q not found; available workflows: %s", filter, strings.Join(names, ", "))
}

func latestRetryTime(diags []diag.Diagnostic) time.Time {
	var latest time.Time
	for _, d := range diags {
		if d.RetryAt.After(latest) {
			latest = d.RetryAt
		}
	}
	return latest
}

// nothingToAnalyze explains why there is no run to analyze: nothing was
// listed, or what was listed for the selected branch category could not be
// fetched. A category that is merely empty is left to applyRunFilters.
func nothingToAnalyze(listed []workflowRuns, details []model.RunDetail, hydrateDiags []diag.Diagnostic, opts *Options) error {
	listedTotal, listedSelected, hydratedSelected := 0, 0, 0
	for _, wr := range listed {
		listedTotal += len(wr.runs)
		for i := range wr.runs {
			if preprocess.InEventCategory(&wr.runs[i], opts.BranchCategory) {
				listedSelected++
			}
		}
	}
	for i := range details {
		if preprocess.InEventCategory(&details[i].Run, opts.BranchCategory) {
			hydratedSelected++
		}
	}

	switch {
	case hydratedSelected > 0:
		return nil
	case listedSelected > 0:
		return nothingHydratedError(listedSelected, hydrateDiags)
	case len(details) > 0:
		return nil
	case listedTotal > 0:
		return nothingHydratedError(listedTotal, hydrateDiags)
	}
	msg := fmt.Sprintf("no runs found for %s since %s", opts.Repo, opts.Since.Format("2006-01-02"))
	if opts.Workflow != "" {
		msg += fmt.Sprintf(" (workflow %q)", opts.Workflow)
	}
	return errors.New(msg)
}

// nothingHydratedError carries the first warning with it: this path returns
// before the diagnostics are printed, so the cause would otherwise be lost.
func nothingHydratedError(listed int, diags []diag.Diagnostic) error {
	msg := fmt.Sprintf("none of the %d listed runs could be fetched", listed)
	for _, d := range diags {
		if d.Severity != diag.Info {
			return fmt.Errorf("%s: %s", msg, d.Message)
		}
	}
	return errors.New(msg)
}

// incompleteWorkflows compares what was listed with what was hydrated in
// full, so it holds whatever the cause: a rate limit, a failed batch, a
// deleted run, a run left truncated. Listed runs outside the selected branch
// category never reach the report, so they are not compared.
func incompleteWorkflows(listed []workflowRuns, details []model.RunDetail, category string) []analyze.IncompleteWorkflow {
	hydrated := make(map[int64]bool, len(details))
	for i := range details {
		if !details[i].Truncated {
			hydrated[details[i].Run.ID] = true
		}
	}
	var incomplete []analyze.IncompleteWorkflow
	for _, wr := range listed {
		inScope, n := 0, 0
		for i := range wr.runs {
			if !preprocess.InEventCategory(&wr.runs[i], category) {
				continue
			}
			inScope++
			if hydrated[wr.runs[i].ID] {
				n++
			}
		}
		if n < inScope {
			incomplete = append(incomplete, analyze.IncompleteWorkflow{WorkflowID: wr.wf.ID, Workflow: wr.wf.Name, Hydrated: n, Listed: inScope})
		}
	}
	slices.SortFunc(incomplete, func(a, b analyze.IncompleteWorkflow) int {
		return cmp.Or(cmp.Compare(b.Listed-b.Hydrated, a.Listed-a.Hydrated), cmp.Compare(a.Workflow, b.Workflow))
	})
	return incomplete
}

func countJobsMissingLabels(details []model.RunDetail) int {
	n := 0
	for i := range details {
		for j := range details[i].Jobs {
			if len(details[i].Jobs[j].Labels) == 0 {
				n++
			}
		}
	}
	return n
}

func (s *Service) fetchRunLists(ctx context.Context, workflows []model.Workflow, opts *Options) ([]workflowRuns, []diag.Diagnostic, error) {
	var (
		result []workflowRuns
		diags  []diag.Diagnostic
		mu     sync.Mutex
	)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(4)
	for _, wf := range workflows {
		g.Go(func() error {
			s.Prog.Status("Listing %q...", wf.Name)
			runs, fetchWarnings, err := s.Client.FetchRuns(gctx, wf.ID, opts.Since, opts.Branch)
			if err != nil {
				return fmt.Errorf("fetch runs for %q: %w", wf.Name, err)
			}
			mu.Lock()
			result = append(result, workflowRuns{wf: wf, runs: runs})
			diags = append(diags, fetchWarnings...)
			mu.Unlock()
			return nil
		})
	}
	return result, diags, g.Wait()
}

func (s *Service) hydrateAll(ctx context.Context, allWfRuns []workflowRuns, cache *cacheIndex, verbose bool) ([]model.RunDetail, []diag.Diagnostic, error) {
	var (
		allDetails []model.RunDetail
		diags      []diag.Diagnostic
		mu         sync.Mutex
	)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(4)
	for i := range allWfRuns {
		wr := allWfRuns[i]
		g.Go(func() error {
			details, wfDiags := s.hydrateWorkflow(gctx, wr.wf, wr.runs, cache, verbose)
			// A cancelled hydration returns whatever subset it had fetched;
			// analyzing that silently would look like a normal result.
			if err := gctx.Err(); err != nil {
				return err
			}
			mu.Lock()
			allDetails = append(allDetails, details...)
			diags = append(diags, wfDiags...)
			mu.Unlock()
			return nil
		})
	}
	return allDetails, diags, g.Wait()
}

// cacheIndex is the cache state consulted when deciding whether a listed run
// needs an API fetch: per-workflow cached UpdatedAt plus the runs cached
// while still incomplete. Nil means caching is disabled.
type cacheIndex struct {
	updatedAt  map[int64]map[int64]time.Time // workflowID -> runID -> cached UpdatedAt
	incomplete map[int64]bool
}

// buildCacheIndex reads the cache state for every listed workflow once.
func (s *Service) buildCacheIndex(allWfRuns []workflowRuns, since time.Time) *cacheIndex {
	if s.Store == nil {
		return nil
	}
	idx := &cacheIndex{
		updatedAt:  make(map[int64]map[int64]time.Time, len(allWfRuns)),
		incomplete: make(map[int64]bool),
	}
	if incomplete, err := s.Store.IncompleteRunIDs(); err == nil {
		for _, id := range incomplete {
			idx.incomplete[id] = true
		}
	}
	for i := range allWfRuns {
		wfID := allWfRuns[i].wf.ID
		idx.updatedAt[wfID] = s.cachedUpdatedAt(wfID, earliestRun(allWfRuns[i].runs, since))
	}
	return idx
}

// servable reports whether a listed run can be served from the cache.
func (idx *cacheIndex) servable(wfID int64, run *model.WorkflowRun) bool {
	if idx == nil {
		return false
	}
	return servableFromCache(idx.updatedAt[wfID], idx.incomplete, run)
}

// countRuns returns (totalRuns, uncachedRuns) across all workflows.
// Uncached runs are those that will require an API fetch; cached completed
// runs are served from the local SQLite store.
// neverRan reports a run whose jobs were all skipped: it has no timed jobs or
// steps, so there is nothing to hydrate and the listing already says it all.
func neverRan(run *model.WorkflowRun) bool {
	return run.Conclusion == conclusionSkipped
}

// countRuns also prices the fetch in GraphQL points. Each workflow is batched
// on its own, and a batch costs at least a point, so the price is summed per
// workflow and not derived from the total.
func countRuns(allWfRuns []workflowRuns, cache *cacheIndex) (total, uncached, points int) {
	for i := range allWfRuns {
		wfID := allWfRuns[i].wf.ID
		runs := allWfRuns[i].runs
		total += len(runs)
		toFetch := 0
		for j := range runs {
			if !neverRan(&runs[j]) && !cache.servable(wfID, &runs[j]) {
				toFetch++
			}
		}
		uncached += toFetch
		points += toFetch / github.GraphQLBatchSize * github.BatchPoints(github.GraphQLBatchSize)
		points += github.BatchPoints(toFetch % github.GraphQLBatchSize)
	}
	return total, uncached, points
}

// cachedUpdatedAt returns run ID → cached UpdatedAt for a workflow's cached
// runs. Read errors degrade to "nothing cached" (a full re-fetch), matching
// the caching-is-best-effort behavior elsewhere.
func (s *Service) cachedUpdatedAt(workflowID int64, since time.Time) map[int64]time.Time {
	cachedAt := make(map[int64]time.Time)
	cached, err := s.Store.RunsSince(workflowID, since)
	if err != nil {
		// Degrades to a full re-fetch — say so instead of silently burning
		// the API budget with no hint why.
		s.Prog.Log("WARNING: cache read failed for workflow %d (%v); re-fetching from API", workflowID, err)
		return cachedAt
	}
	for i := range cached {
		cachedAt[cached[i].ID] = cached[i].UpdatedAt
	}
	return cachedAt
}

// servableFromCache reports whether a listed run can be served from the cache.
// A cached run is stale once the listing shows a newer UpdatedAt — GitHub
// bumps it when a run is re-run, so bare ID membership would serve the old
// attempt forever.
func servableFromCache(cachedAt map[int64]time.Time, incomplete map[int64]bool, run *model.WorkflowRun) bool {
	at, ok := cachedAt[run.ID]
	return ok && !incomplete[run.ID] && !run.UpdatedAt.After(at)
}

// checkRateBudget verifies that the GraphQL points the fetch will cost fit
// in what remains of the rate limit.
func (s *Service) checkRateBudget(ctx context.Context, totalRuns, uncachedRuns, points int, opts *Options) error {
	rl, err := s.Client.RateLimit(ctx)
	if err != nil {
		// Non-fatal: proceed without check if we can't read the rate limit
		if opts.Verbose {
			s.Prog.Log("Could not check rate limit: %v", err)
		}
		return nil
	}

	// Hydration runs on the GraphQL pool, which GitHub meters separately from
	// core REST (already spent on listing by the time this check runs). Fall
	// back to the core pool only when the API exposes no GraphQL pool.
	pool, poolName := rl.GraphQL, "GraphQL"
	if pool.Limit == 0 {
		pool, poolName = rl.Core, "core"
	}
	budget := int(float64(pool.Remaining) * rateLimitSafetyMargin)

	if opts.Verbose {
		s.Prog.Log("Rate limit (%s pool): %d/%d remaining (resets %s). %d runs (%d cached, %d to fetch), estimated cost: ~%d points",
			poolName, pool.Remaining, pool.Limit, pool.ResetAt.Format("15:04:05"),
			totalRuns, totalRuns-uncachedRuns, uncachedRuns, points)
	}

	if points > budget {
		return fmt.Errorf(
			"aborting: fetching %d uncached runs (of %d total) costs ~%d GraphQL points and would exceed the %s rate limit budget "+
				"(%d of %d remaining, resets %s). "+
				"Try a shorter window (--since 7d) or filter to one workflow (--workflow <name>)",
			uncachedRuns, totalRuns, points, poolName, pool.Remaining, pool.Limit,
			time.Until(pool.ResetAt).Round(time.Minute))
	}

	return nil
}

// partitionCached splits runs into cache-served details and runs needing a
// fetch. Servable runs hydrate in one batch call (3 queries) instead of
// 1 + jobs queries per run; anything the batch cannot produce is re-fetched
// (caching is best-effort).
func (s *Service) partitionCached(wf model.Workflow, runs []model.WorkflowRun, cache *cacheIndex) (details []model.RunDetail, needsFetch []model.WorkflowRun) {
	var servable []model.WorkflowRun
	var servableIDs []int64
	for i := range runs {
		if cache.servable(wf.ID, &runs[i]) {
			servable = append(servable, runs[i])
			servableIDs = append(servableIDs, runs[i].ID)
		} else {
			needsFetch = append(needsFetch, runs[i])
		}
	}
	if len(servable) == 0 {
		return details, needsFetch
	}

	cached, err := s.Store.LoadRunDetailsByIDs(servableIDs)
	if err != nil {
		return details, append(needsFetch, servable...)
	}
	loadedSet := make(map[int64]bool, len(cached))
	for i := range cached {
		loadedSet[cached[i].Run.ID] = true
	}
	details = append(details, cached...)
	for i := range servable {
		if !loadedSet[servable[i].ID] {
			needsFetch = append(needsFetch, servable[i])
		}
	}
	return details, needsFetch
}

// hydrateWorkflow loads run details from cache or API for a single workflow.
func (s *Service) hydrateWorkflow(ctx context.Context, wf model.Workflow, runs []model.WorkflowRun, cache *cacheIndex, verbose bool) ([]model.RunDetail, []diag.Diagnostic) {
	// Partition runs: serve completed from cache, fetch only new/incomplete from API.
	var details []model.RunDetail
	var diags []diag.Diagnostic
	var needsFetch []model.WorkflowRun

	var ran []model.WorkflowRun
	var skipped []model.RunDetail
	for i := range runs {
		if neverRan(&runs[i]) {
			skipped = append(skipped, model.RunDetail{Run: runs[i]})
		} else {
			ran = append(ran, runs[i])
		}
	}
	runs = ran

	if s.Store != nil {
		details, needsFetch = s.partitionCached(wf, runs, cache)

		if verbose {
			s.Prog.Log("  %q: %d cached, %d to fetch", wf.Name, len(details), len(needsFetch))
		}
	} else {
		needsFetch = runs
	}

	if len(needsFetch) > 0 {
		s.Prog.Status("Fetching %q — hydrating %d runs (%d cached)...", wf.Name, len(needsFetch), len(details))
		hydrateStart := time.Now()
		fetched, warnings := s.Client.FetchRunDetailsGraphQL(ctx, needsFetch)
		if verbose {
			s.Prog.Log("  %q: hydrated %d runs in %s", wf.Name, len(fetched), time.Since(hydrateStart))
		}
		diags = append(diags, warnings...)

		if s.Store != nil {
			// Truncated details (jobs/steps beyond the GraphQL per-query
			// limit) are analyzed but never cached: a cached row would serve
			// the incomplete data forever.
			cacheable := make([]model.RunDetail, 0, len(fetched))
			for i := range fetched {
				if !fetched[i].Truncated {
					cacheable = append(cacheable, fetched[i])
				}
			}
			if err := s.Store.SaveRunDetails(cacheable); err != nil {
				diags = append(diags, diag.Errorf(diag.KindCache, wf.Name, err,
					"failed to cache %d runs for %q: %v (they will be re-fetched next run)",
					len(cacheable), wf.Name, err))
			}
		}

		details = append(details, fetched...)
	}

	return append(details, skipped...), diags
}
