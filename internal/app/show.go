package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vertti/ci-snitch/internal/analyze"
	"github.com/vertti/ci-snitch/internal/model"
)

// Show describes the workflow or job name stands for, from the runs of the
// window without the runs before it. A name is a workflow's when one
// matches it; otherwise it is looked for among the jobs, of every workflow
// or of opts.Workflow alone.
func (s *Service) Show(ctx context.Context, opts *Options, name string) (analyze.View, error) {
	defer s.Prog.Done()
	windowEnd := cmp.Or(opts.Now, time.Now())
	s.Prog.Status("Discovering workflows...")
	workflows, err := s.Client.ListWorkflows(ctx)
	if err != nil {
		return nil, err
	}

	targets := workflows
	if opts.Workflow != "" {
		wf, err := resolveWorkflow(workflows, opts.Workflow)
		if err != nil {
			return nil, err
		}
		targets = []model.Workflow{wf}
	} else {
		wf, found, err := matchWorkflow(workflows, name)
		if err != nil {
			return nil, err
		}
		if found {
			return s.showWorkflow(ctx, opts, wf, windowEnd)
		}
	}

	sc, err := s.scan(ctx, targets, opts, false)
	if err != nil {
		return nil, err
	}
	names := make(map[int64]string, len(targets))
	for _, wf := range targets {
		names[wf.ID] = wf.Name
	}
	unit, err := resolveJob(sc.all, names, name)
	if errors.Is(err, errNoJob) {
		if opts.Workflow != "" {
			return nil, fmt.Errorf("no job of %q matches %q", targets[0].Name, name)
		}
		return nil, fmt.Errorf("no workflow or job matches %q; workflows: %s", name, workflowNames(workflows))
	}
	if err != nil {
		return nil, err
	}
	wf := model.Workflow{ID: unit.workflowID, Name: names[unit.workflowID]}
	v := analyze.BuildJobView(wf, unit.job, sc.filtered, sc.all, opts.Since, windowEnd)
	v.Meta = showMeta(opts, wf, windowEnd, v.Weeks, &sc)
	v.Diagnostics = sc.diags
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return v, nil
}

func (s *Service) showWorkflow(ctx context.Context, opts *Options, wf model.Workflow, windowEnd time.Time) (analyze.View, error) {
	sc, err := s.scan(ctx, []model.Workflow{wf}, opts, false)
	if err != nil {
		return nil, err
	}
	v := analyze.BuildWorkflowView(wf, sc.filtered, sc.all, opts.Since, windowEnd)
	v.Meta = showMeta(opts, wf, windowEnd, v.Weeks, &sc)
	v.Diagnostics = sc.diags
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return v, nil
}

// showMeta is the scope of a view of wf: the runs its weeks count, and
// whether any run of wf is missing its details.
func showMeta(opts *Options, wf model.Workflow, windowEnd time.Time, weeks []analyze.WeekRow, sc *scan) analyze.ResultMeta {
	executed := 0
	for i := range weeks {
		executed += weeks[i].Runs
	}
	var incomplete []analyze.IncompleteWorkflow
	for _, w := range sc.incomplete {
		if w.WorkflowID == wf.ID {
			incomplete = append(incomplete, w)
		}
	}
	return analyze.ResultMeta{
		Repo: opts.Repo, TotalRuns: executed, TimeRange: [2]time.Time{opts.Since, windowEnd},
		WorkflowIDs: []int64{wf.ID}, Branch: opts.Branch, BranchCategory: opts.BranchCategory, Workflow: wf.Name,
		Since: opts.Since, Incomplete: incomplete, RetryAt: latestRetryTime(sc.diags),
	}
}

// resolveWorkflow finds the workflow a name stands for, as matchWorkflow
// does, and says which workflows there are when none matches.
func resolveWorkflow(workflows []model.Workflow, name string) (model.Workflow, error) {
	wf, found, err := matchWorkflow(workflows, name)
	if err == nil && !found {
		err = unknownWorkflowError(workflows, name)
	}
	return wf, err
}

// matchWorkflow finds the workflow a name stands for: its exact name, its
// file's path or name, or else a part of one name in any case. Several
// matches are an error.
func matchWorkflow(workflows []model.Workflow, name string) (model.Workflow, bool, error) {
	matchers := []func(*model.Workflow) bool{
		func(wf *model.Workflow) bool { return wf.Name == name },
		func(wf *model.Workflow) bool { return wf.Path == name || path.Base(wf.Path) == name },
		func(wf *model.Workflow) bool {
			return strings.Contains(strings.ToLower(wf.Name), strings.ToLower(name))
		},
	}
	for _, matches := range matchers {
		var found []model.Workflow
		for i := range workflows {
			if matches(&workflows[i]) {
				found = append(found, workflows[i])
			}
		}
		switch len(found) {
		case 0:
			continue
		case 1:
			return found[0], true, nil
		}
		candidates := make([]string, len(found))
		for i := range found {
			candidates[i] = fmt.Sprintf("%s (%s)", found[i].Name, found[i].Path)
		}
		return model.Workflow{}, false, fmt.Errorf("%q matches %d workflows: %s", name, len(found), strings.Join(candidates, ", "))
	}
	return model.Workflow{}, false, nil
}

// jobUnit is a job of one workflow with its matrix shards together.
type jobUnit struct {
	workflowID int64
	job        string
}

var errNoJob = errors.New("no job matches")

// resolveJob finds the job a name stands for among the jobs that ran in
// details: one whose name, with or without matrix values, is the name, or
// else whose name holds it in any case. Several matches are an error.
func resolveJob(details []model.RunDetail, workflowNames map[int64]string, name string) (jobUnit, error) {
	lower := strings.ToLower(name)
	exact, partial := make(map[jobUnit]bool), make(map[jobUnit]bool)
	for i := range details {
		d := &details[i]
		for k := range d.Jobs {
			job := &d.Jobs[k]
			if job.Conclusion == "skipped" {
				continue
			}
			unit := jobUnit{d.Run.WorkflowID, analyze.JobBase(job.Name)}
			switch {
			case job.Name == name || unit.job == name:
				exact[unit] = true
			case strings.Contains(strings.ToLower(job.Name), lower):
				partial[unit] = true
			}
		}
	}
	for _, units := range []map[jobUnit]bool{exact, partial} {
		switch len(units) {
		case 0:
			continue
		case 1:
			for unit := range units {
				return unit, nil
			}
		}
		candidates := make([]string, 0, len(units))
		for unit := range units {
			candidates = append(candidates, fmt.Sprintf("%s (%s)", unit.job, workflowNames[unit.workflowID]))
		}
		slices.Sort(candidates)
		return jobUnit{}, fmt.Errorf("%q matches %d jobs: %s; name the workflow with --workflow", name, len(units), strings.Join(candidates, ", "))
	}
	return jobUnit{}, errNoJob
}

// workflowNames lists the first 15 workflow names.
func workflowNames(workflows []model.Workflow) string {
	set := make(map[string]bool, len(workflows))
	for _, wf := range workflows {
		set[wf.Name] = true
	}
	names := slices.Sorted(maps.Keys(set))
	if len(names) > 15 {
		names = append(names[:15], "…")
	}
	return strings.Join(names, ", ")
}
