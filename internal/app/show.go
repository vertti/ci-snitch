package app

import (
	"cmp"
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/vertti/ci-snitch/internal/analyze"
	"github.com/vertti/ci-snitch/internal/model"
)

// Show fetches the runs of the workflow name resolves to, without the runs
// before the window, and describes it.
func (s *Service) Show(ctx context.Context, opts *Options, name string) (*analyze.WorkflowView, error) {
	defer s.Prog.Done()
	windowEnd := cmp.Or(opts.Now, time.Now())
	s.Prog.Status("Discovering workflows...")
	workflows, err := s.Client.ListWorkflows(ctx)
	if err != nil {
		return nil, err
	}
	wf, err := resolveWorkflow(workflows, name)
	if err != nil {
		return nil, err
	}
	sc, err := s.scan(ctx, []model.Workflow{wf}, opts, false)
	if err != nil {
		return nil, err
	}
	v := analyze.BuildWorkflowView(wf, sc.filtered, sc.all, opts.Since, windowEnd)
	executed := 0
	for i := range v.Weeks {
		executed += v.Weeks[i].Runs
	}
	v.Meta = analyze.ResultMeta{
		Repo: opts.Repo, TotalRuns: executed, TimeRange: [2]time.Time{opts.Since, windowEnd},
		WorkflowIDs: []int64{wf.ID}, Branch: opts.Branch, BranchCategory: opts.BranchCategory, Workflow: wf.Name,
		Since: opts.Since, Incomplete: sc.incomplete, RetryAt: latestRetryTime(sc.diags),
	}
	v.Diagnostics = sc.diags
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return v, nil
}

// resolveWorkflow finds the workflow a name stands for: its exact name, its
// file's path or name, or else a part of one name in any case.
func resolveWorkflow(workflows []model.Workflow, name string) (model.Workflow, error) {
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
			return found[0], nil
		}
		candidates := make([]string, len(found))
		for i := range found {
			candidates[i] = fmt.Sprintf("%s (%s)", found[i].Name, found[i].Path)
		}
		return model.Workflow{}, fmt.Errorf("%q matches %d workflows: %s", name, len(found), strings.Join(candidates, ", "))
	}
	return model.Workflow{}, unknownWorkflowError(workflows, name)
}
