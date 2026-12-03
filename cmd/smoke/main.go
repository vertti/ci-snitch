// Package main is a manual smoke test that exercises the GitHub client and store against a real repo.
// Usage: go run ./cmd/smoke [owner/repo]
// Defaults to cli/cli if no repo is specified.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/vertti/ci-snitch/internal/analyze"
	"github.com/vertti/ci-snitch/internal/app"
	"github.com/vertti/ci-snitch/internal/github"
	"github.com/vertti/ci-snitch/internal/model"
	"github.com/vertti/ci-snitch/internal/output"
	"github.com/vertti/ci-snitch/internal/store"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	repo := "cli/cli"
	if len(os.Args) > 1 {
		repo = os.Args[1]
	}

	token, err := github.ResolveToken()
	if err != nil {
		return err
	}

	c, err := github.NewClient(token, repo)
	if err != nil {
		return err
	}

	dbPath := filepath.Join(os.TempDir(), "ci-snitch-smoke.db")
	s, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer s.Close() //nolint:errcheck // error on deferred close has no actionable caller
	fmt.Printf("Store: %s\n", dbPath)

	ctx := context.Background()

	workflows, err := c.ListWorkflows(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("Found %d workflows\n", len(workflows))

	if err := checkDefaultBranch(ctx, c); err != nil {
		return err
	}

	tgt, err := pickTarget(workflows, func(wf model.Workflow, since time.Time) ([]model.WorkflowRun, error) {
		runs, warnings, err := c.FetchRuns(ctx, wf.ID, since, "")
		for _, w := range warnings {
			fmt.Printf("WARNING: %s\n", w.Message)
		}
		return runs, err
	}, time.Now())
	if err != nil {
		return err
	}
	wf, runs, since := tgt.wf, tgt.runs, tgt.since
	fmt.Printf("Workflow %q: %d runs since %s\n", wf.Name, len(runs), since.Format("2006-01-02"))

	if err := checkRunsBefore(ctx, c, wf.ID, since); err != nil {
		return err
	}

	// The production hot path is GraphQL batching (REST is the fallback);
	// smoke must exercise what the CLI actually runs.
	details, warnings := c.FetchRunDetailsGraphQL(ctx, runs[:min(3, len(runs))])
	fmt.Printf("Hydrated %d runs, %d warnings\n", len(details), len(warnings))

	for _, w := range warnings {
		fmt.Printf("  WARNING: %s: %v\n", w.Message, w.Err)
	}

	// Save to store
	if err := s.SaveRunDetails(details); err != nil {
		return fmt.Errorf("save: %w", err)
	}
	fmt.Printf("Saved %d run details to store\n", len(details))

	// Re-save the same details to exercise the upsert path under foreign-key
	// enforcement: replacing a run row with existing children must succeed.
	if err := s.SaveRunDetails(details); err != nil {
		return fmt.Errorf("re-save (upsert path): %w", err)
	}
	fmt.Printf("Re-saved %d run details (upsert path)\n", len(details))

	// Load back and verify
	loaded, err := s.LoadRunDetails(wf.ID, since)
	if err != nil {
		return fmt.Errorf("load: %w", err)
	}
	fmt.Printf("Loaded %d run details from store\n", len(loaded))

	for i := range loaded {
		fmt.Printf("\nRun %d [%s] %s\n", loaded[i].Run.ID, loaded[i].Run.Conclusion, loaded[i].Run.Name)
		for j := range loaded[i].Jobs {
			fmt.Printf("  Job %q: %s (%d steps)\n", loaded[i].Jobs[j].Name, loaded[i].Jobs[j].Duration(), len(loaded[i].Jobs[j].Steps))
			for st := range loaded[i].Jobs[j].Steps {
				fmt.Printf("    Step %q: %s\n", loaded[i].Jobs[j].Steps[st].Name, loaded[i].Jobs[j].Steps[st].Duration())
			}
		}
	}

	// Check incomplete run tracking
	incomplete, err := s.IncompleteRunIDs()
	if err != nil {
		return fmt.Errorf("check incomplete: %w", err)
	}
	fmt.Printf("\nIncomplete runs in store: %d\n", len(incomplete))

	// Run the full production pipeline over the loaded data: analyzers and
	// a formatter, so a smoke run covers fetch -> store -> analyze -> render.
	engine := analyze.NewEngine(analyze.DefaultAnalyzers()...)
	result := engine.Run(ctx, loaded, loaded, nil, map[int64]string{wf.ID: wf.Name})
	fmt.Printf("Analyzed %d runs: %d findings, %d step totals, %d diagnostics\n",
		len(loaded), len(result.Findings), len(result.StepTotals), len(result.Diagnostics))

	var briefing bytes.Buffer
	if err := (output.LLMFormatter{}).Format(&briefing, &result); err != nil {
		return fmt.Errorf("format: %w", err)
	}
	fmt.Printf("LLM briefing renders (%d bytes)\n", briefing.Len())

	svc := &app.Service{Client: c, Store: s, Prog: output.NewProgressQuiet()}
	if err := checkServiceRun(ctx, svc, &app.Options{Repo: repo, Since: since, Workflow: wf.Name}); err != nil {
		return err
	}
	return checkShow(ctx, svc, &app.Options{Repo: repo, Since: since}, wf.Name)
}

// checkShow runs `show` on the workflow the smoke run picked and on a job of
// its typical run, and renders both in every format it prints.
func checkShow(ctx context.Context, svc *app.Service, opts *app.Options, name string) error {
	v, err := svc.Show(ctx, opts, name)
	if err != nil {
		return fmt.Errorf("show: %w", err)
	}
	wv, ok := v.(*analyze.WorkflowView)
	if !ok {
		return fmt.Errorf("show %q is a %T, want a workflow", name, v)
	}
	if len(wv.Weeks) == 0 || wv.Meta.TotalRuns == 0 {
		return fmt.Errorf("show %q has no runs: %d weeks", name, len(wv.Weeks))
	}
	if err := renderView(v); err != nil {
		return err
	}
	if len(wv.WhatIf) != 3 {
		return fmt.Errorf("show %q has %d what-if rows, want 3", name, len(wv.WhatIf))
	}
	if wv.TypicalRun != nil && (len(wv.Links) == 0 || wv.Links[0].RunID != wv.TypicalRun.RunID) {
		return fmt.Errorf("show %q links %+v, want the typical run %d first", name, wv.Links, wv.TypicalRun.RunID)
	}
	if wv.TypicalRun == nil || len(wv.TypicalRun.Jobs) == 0 {
		fmt.Printf("Show %q: %d runs, %d weeks, no successful run to show a job of\n", wv.Workflow, wv.Meta.TotalRuns, len(wv.Weeks))
		return nil
	}
	fmt.Printf("Show %q: %d runs, %d weeks, typical run with %d jobs\n", wv.Workflow, wv.Meta.TotalRuns, len(wv.Weeks), len(wv.TypicalRun.Jobs))
	return checkShowJob(ctx, svc, opts, name, analyze.JobBase(wv.TypicalRun.Jobs[0].Name))
}

// checkShowJob runs `show` on a job of the workflow and on one of its steps.
func checkShowJob(ctx context.Context, svc *app.Service, opts *app.Options, name, job string) error {
	jobOpts := *opts
	jobOpts.Workflow = name
	v, err := svc.Show(ctx, &jobOpts, job)
	if err != nil {
		return fmt.Errorf("show --workflow %q %q: %w", name, job, err)
	}
	jv, ok := v.(*analyze.JobView)
	if !ok || len(jv.Shards) == 0 || jv.Meta.TotalRuns == 0 {
		return fmt.Errorf("show --workflow %q %q gave %+v, want a job with shards and runs", name, job, v)
	}
	if err := renderView(v); err != nil {
		return err
	}
	fmt.Printf("Show job %q: %d runs, %d shards, %d steps\n", jv.Job, jv.Meta.TotalRuns, len(jv.Shards), len(jv.Steps))
	step := ""
	for i := range jv.Steps {
		if jv.Steps[i].Name != jv.Job {
			step = jv.Steps[i].Name
			break
		}
	}
	if step == "" {
		return nil
	}
	v, err = svc.Show(ctx, &jobOpts, step)
	if err != nil {
		return fmt.Errorf("show --workflow %q %q: %w", name, step, err)
	}
	if sv, ok := v.(*analyze.StepView); ok {
		if len(sv.Jobs) == 0 || sv.Runs == 0 {
			return fmt.Errorf("show --workflow %q %q gave no jobs or runs", name, step)
		}
		fmt.Printf("Show step %q: %d runs, %d jobs\n", sv.Step, sv.Runs, len(sv.Jobs))
	}
	return renderView(v)
}

func renderView(v analyze.View) error {
	for _, format := range output.ShowFormats {
		if err := output.FormatView(io.Discard, v, format); err != nil {
			return fmt.Errorf("show --format %s: %w", format, err)
		}
	}
	return nil
}

func checkDefaultBranch(ctx context.Context, c *github.Client) error {
	branch, err := c.DefaultBranch(ctx)
	if err != nil {
		return fmt.Errorf("default branch: %w", err)
	}
	if branch == "" {
		return errors.New("the repository names no default branch")
	}
	fmt.Printf("Default branch: %s\n", branch)
	return nil
}

func checkRunsBefore(ctx context.Context, c *github.Client, workflowID int64, since time.Time) error {
	earlier, err := c.FetchRunsBefore(ctx, workflowID, since, 5, "")
	if err != nil {
		return fmt.Errorf("fetch runs before the window: %w", err)
	}
	day := since.UTC().Truncate(24 * time.Hour)
	for i := range earlier {
		if !earlier[i].CreatedAt.Before(day) {
			return fmt.Errorf("run %d was created %s, not before %s", earlier[i].ID, earlier[i].CreatedAt, day)
		}
	}
	fmt.Printf("Runs before the window: %d, all created before %s\n", len(earlier), day.Format("2006-01-02"))
	return nil
}

type target struct {
	wf    model.Workflow
	runs  []model.WorkflowRun
	since time.Time
}

// pickTarget widens the window only when three days hold nothing, so a busy
// repo keeps a cheap scan and a quiet one still exercises the pipeline.
func pickTarget(workflows []model.Workflow, runsSince func(model.Workflow, time.Time) ([]model.WorkflowRun, error), now time.Time) (target, error) {
	for _, days := range []int{3, 30} {
		since := now.AddDate(0, 0, -days)
		for _, wf := range workflows {
			runs, err := runsSince(wf, since)
			if err != nil {
				return target{}, err
			}
			if len(runs) > 0 {
				return target{wf: wf, runs: runs, since: since}, nil
			}
		}
	}
	return target{}, fmt.Errorf("%d workflows, none with a run in the last 30 days: nothing was exercised, pass a busier repo", len(workflows))
}

// checkServiceRun runs the CLI's own orchestration. A healthy scan hydrates
// every run it lists, so any incomplete workflow is a failure.
func checkServiceRun(ctx context.Context, svc *app.Service, opts *app.Options) error {
	res, err := svc.Run(ctx, opts)
	if err != nil {
		return fmt.Errorf("service run: %w", err)
	}
	if len(res.Meta.Incomplete) > 0 {
		return fmt.Errorf("service run reports partial data: %+v", res.Meta.Incomplete)
	}
	fmt.Printf("Service run: %d runs analyzed, every listed run hydrated\n", res.Meta.TotalRuns)

	if res.Overview == nil || len(res.Overview.Rows) == 0 {
		return errors.New("service run has no overview")
	}
	pct := 0.0
	for i := range res.Overview.Rows {
		pct += res.Overview.Rows[i].PctOfJobTime
	}
	if res.Overview.Other != nil {
		pct += res.Overview.Other.PctOfJobTime
	}
	if math.Abs(pct-100) > 0.01 {
		return fmt.Errorf("overview rows hold %.2f%% of the job time, want 100", pct)
	}
	fmt.Printf("Overview: %d rows, %.1f runner hours per week\n", len(res.Overview.Rows), res.Overview.RunnerHoursPerWeek)
	fmt.Printf("Shortlist: %d rows\n", len(res.Shortlist))
	if res.PushWait == nil {
		fmt.Println("Push wait: no pull-request push ran to the end in the window")
	} else {
		fmt.Printf("Push wait: %d pushes, median %s\n", res.PushWait.Pushes, time.Duration(res.PushWait.P50).Round(time.Second))
	}
	return nil
}
