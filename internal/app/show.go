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
	t, err := resolveTarget(createdBefore(sc.all, windowEnd), names, name)
	if errors.Is(err, errNoTarget) {
		if opts.Workflow != "" {
			return nil, fmt.Errorf("no job or step of %q matches %q", targets[0].Name, name)
		}
		return nil, fmt.Errorf("no workflow, job or step matches %q; workflows: %s", name, workflowNames(workflows))
	}
	if err != nil {
		return nil, err
	}
	var v analyze.View
	if t.step != "" {
		sv := analyze.BuildStepView(t.step, names, sc.filtered, sc.all, opts.Since, windowEnd)
		sv.Meta = showMeta(opts, sv.WorkflowIDs(), "", windowEnd, []int{sv.Runs}, &sc)
		sv.Diagnostics = sc.diags
		v = sv
	} else {
		wf := model.Workflow{ID: t.workflowID, Name: names[t.workflowID]}
		jv := analyze.BuildJobView(wf, t.job, sc.filtered, sc.all, opts.Since, windowEnd)
		jv.Meta = showMeta(opts, []int64{wf.ID}, wf.Name, windowEnd, weekRuns(jv.Weeks), &sc)
		jv.Diagnostics = sc.diags
		v = jv
	}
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
	v.Meta = showMeta(opts, []int64{wf.ID}, wf.Name, windowEnd, weekRuns(v.Weeks), &sc)
	v.Diagnostics = sc.diags
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return v, nil
}

// createdBefore is the runs created before end: the listing is by day, so it
// can hold runs from after the window.
func createdBefore(details []model.RunDetail, end time.Time) []model.RunDetail {
	var before []model.RunDetail
	for i := range details {
		if details[i].Run.CreatedAt.Before(end) {
			before = append(before, details[i])
		}
	}
	return before
}

func weekRuns(weeks []analyze.WeekRow) []int {
	runs := make([]int, len(weeks))
	for i := range weeks {
		runs[i] = weeks[i].Runs
	}
	return runs
}

// showMeta is the scope of a view of the workflows ids, named workflow
// when there is one: the runs it counts, and whether any run of those
// workflows is missing its details.
func showMeta(opts *Options, ids []int64, workflow string, windowEnd time.Time, runs []int, sc *scan) analyze.ResultMeta {
	total := 0
	for _, n := range runs {
		total += n
	}
	var incomplete []analyze.IncompleteWorkflow
	for _, w := range sc.incomplete {
		if slices.Contains(ids, w.WorkflowID) {
			incomplete = append(incomplete, w)
		}
	}
	return analyze.ResultMeta{
		Repo: opts.Repo, TotalRuns: total, TimeRange: [2]time.Time{opts.Since, windowEnd},
		WorkflowIDs: ids, Branch: opts.Branch, BranchCategory: opts.BranchCategory, Workflow: workflow,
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

// target is what a name no workflow matches stands for: a job of one
// workflow with its matrix shards together, or a step name in every job.
type target struct {
	workflowID int64
	job, step  string
}

var errNoTarget = errors.New("no job or step matches")

const conclusionSkipped = "skipped"

// resolveTarget finds the job or step a name stands for among those that ran
// in details. A job whose name, with or without matrix values, is the name
// comes first, then a step with that name, then a job and then a step whose
// name holds it in any case. Several matches at one of these are an error.
func resolveTarget(details []model.RunDetail, workflowNames map[int64]string, name string) (target, error) {
	lower := strings.ToLower(name)
	jobs, steps := [2]map[target]bool{{}, {}}, [2]map[target]bool{{}, {}}
	add := func(tiers [2]map[target]bool, full, base string, t target) {
		switch {
		case full == name || base == name:
			tiers[0][t] = true
		case strings.Contains(strings.ToLower(full), lower):
			tiers[1][t] = true
		}
	}
	for i := range details {
		d := &details[i]
		for k := range d.Jobs {
			job := &d.Jobs[k]
			if job.Conclusion == conclusionSkipped {
				continue
			}
			base := analyze.JobBase(job.Name)
			add(jobs, job.Name, base, target{workflowID: d.Run.WorkflowID, job: base})
			for n := range job.Steps {
				if st := &job.Steps[n]; !st.StartedAt.IsZero() && st.Conclusion != conclusionSkipped {
					add(steps, st.Name, st.Name, target{step: st.Name})
				}
			}
		}
	}
	for _, tier := range []map[target]bool{jobs[0], steps[0], jobs[1], steps[1]} {
		switch len(tier) {
		case 0:
			continue
		case 1:
			for t := range tier {
				return t, nil
			}
		}
		return target{}, ambiguous(name, tier, workflowNames)
	}
	return target{}, errNoTarget
}

func ambiguous(name string, tier map[target]bool, workflowNames map[int64]string) error {
	candidates := make([]string, 0, len(tier))
	kind, hint := "steps", ""
	for t := range tier {
		if t.step != "" {
			candidates = append(candidates, t.step)
			continue
		}
		kind, hint = "jobs", "; name the workflow with --workflow"
		candidates = append(candidates, fmt.Sprintf("%s (%s)", t.job, workflowNames[t.workflowID]))
	}
	slices.Sort(candidates)
	return fmt.Errorf("%q matches %d %s: %s%s", name, len(tier), kind, strings.Join(candidates, ", "), hint)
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
