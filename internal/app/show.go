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
	"github.com/vertti/ci-snitch/internal/diag"
	"github.com/vertti/ci-snitch/internal/model"
)

// Show describes the workflow, job or step name stands for. It fetches
// every workflow, with the runs before the window, as a scan does: what a
// cut saves in waiting depends on which workflow ends a push last. A name is
// a workflow's when one matches it; otherwise it is looked for among the
// jobs and steps, of every workflow or of opts.Workflow alone.
func (s *Service) Show(ctx context.Context, opts *Options, name string) (analyze.View, error) {
	defer s.Prog.Done()
	windowEnd := cmp.Or(opts.Now, time.Now())
	s.Prog.Status("Discovering workflows...")
	workflows, err := s.Client.ListWorkflows(ctx)
	if err != nil {
		return nil, err
	}

	var only, shown *model.Workflow
	if opts.Workflow != "" {
		wf, err := resolveWorkflow(workflows, opts.Workflow)
		if err != nil {
			return nil, err
		}
		only = &wf
	} else {
		wf, found, err := matchWorkflow(workflows, name)
		if err != nil {
			return nil, err
		}
		if found {
			shown = &wf
		}
	}

	sc, err := s.scan(ctx, workflows, opts, true)
	if err != nil {
		return nil, err
	}
	for _, wf := range []*model.Workflow{shown, only} {
		if wf != nil {
			if err := fetched(&sc, wf.ID); err != nil {
				return nil, err
			}
		}
	}
	names := make(map[int64]string, len(workflows))
	for _, wf := range workflows {
		names[wf.ID] = wf.Name
	}
	pw, unavailable, err := s.pushWait(ctx, opts, &sc, names, windowEnd)
	if err != nil {
		return nil, err
	}

	var v analyze.View
	if shown != nil {
		v = s.workflowView(opts, *shown, windowEnd, &sc, pw, unavailable)
	} else if v, err = s.targetView(opts, only, name, windowEnd, &sc, names, pw, unavailable); err != nil {
		if errors.Is(err, errNoTarget) {
			if only != nil {
				return nil, fmt.Errorf("no job or step of %q matches %q", only.Name, name)
			}
			return nil, fmt.Errorf("no workflow, job or step matches %q; workflows: %s", name, workflowNames(workflows))
		}
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return v, nil
}

// pushWait measures the window's pull-request pushes over every workflow.
// When it cannot, it says why, and the waiting a cut saves is not known.
func (s *Service) pushWait(ctx context.Context, opts *Options, sc *scan, names map[int64]string, windowEnd time.Time) (*analyze.PushWait, string, error) {
	branch, err := s.Client.DefaultBranch(ctx)
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	if err != nil {
		sc.diags = append(sc.diags, diag.Errorf(diag.KindNetwork, "global", err,
			"could not read the default branch, so what a cut saves in waiting is not known: %v", err))
		return nil, "the default branch could not be read, so pull-request pushes are not known", nil
	}
	if len(sc.incomplete) > 0 {
		missing := make([]string, len(sc.incomplete))
		for i, w := range sc.incomplete {
			missing[i] = w.Workflow
		}
		verb := "is"
		if len(missing) > 1 {
			verb = "are"
		}
		return nil, fmt.Sprintf("%s %s missing run details, so which workflow ended a push last is not known", strings.Join(missing, ", "), verb), nil
	}
	pw := analyze.PushWaitOf(prepareLead(sc.lead, opts).AllDetails, createdBefore(sc.all, windowEnd), opts.Since, branch, names)
	if pw == nil {
		pw = &analyze.PushWait{}
	}
	return pw, "", nil
}

// fetched is an error when none of the listed runs of the workflow could be
// fetched, in full or in part: a view of it would be empty.
func fetched(sc *scan, workflowID int64) error {
	for _, w := range sc.incomplete {
		if w.WorkflowID == workflowID && len(ofWorkflow(sc.all, workflowID)) == 0 {
			return nothingHydratedError(w.Listed, sc.diags)
		}
	}
	return nil
}

func (s *Service) workflowView(opts *Options, wf model.Workflow, windowEnd time.Time, sc *scan, pw *analyze.PushWait, unavailable string) analyze.View {
	v := analyze.BuildWorkflowView(wf, ofWorkflow(sc.filtered, wf.ID), ofWorkflow(sc.all, wf.ID), opts.Since, windowEnd, pw)
	v.WaitingUnavailable = unavailable
	v.Meta = showMeta(opts, []int64{wf.ID}, wf.Name, windowEnd, weekRuns(v.Weeks), sc)
	v.Diagnostics = sc.diags
	return v
}

// targetView describes the job or step name stands for, among the runs of
// only when it is set.
func (s *Service) targetView(opts *Options, only *model.Workflow, name string, windowEnd time.Time, sc *scan, names map[int64]string, pw *analyze.PushWait, unavailable string) (analyze.View, error) {
	successful, all := sc.filtered, sc.all
	if only != nil {
		successful, all = ofWorkflow(successful, only.ID), ofWorkflow(all, only.ID)
	}
	t, err := resolveTarget(createdBefore(all, windowEnd), names, name)
	if err != nil {
		return nil, err
	}
	if t.step != "" {
		v := analyze.BuildStepView(t.step, names, successful, all, opts.Since, windowEnd, pw)
		v.WaitingUnavailable = unavailable
		v.Meta = showMeta(opts, v.WorkflowIDs(), "", windowEnd, []int{v.Runs}, sc)
		v.Diagnostics = sc.diags
		return v, nil
	}
	wf := model.Workflow{ID: t.workflowID, Name: names[t.workflowID]}
	v := analyze.BuildJobView(wf, t.job, successful, all, opts.Since, windowEnd, pw)
	v.WaitingUnavailable = unavailable
	v.Meta = showMeta(opts, []int64{wf.ID}, wf.Name, windowEnd, weekRuns(v.Weeks), sc)
	v.Diagnostics = sc.diags
	return v, nil
}

func ofWorkflow(details []model.RunDetail, id int64) []model.RunDetail {
	var of []model.RunDetail
	for i := range details {
		if details[i].Run.WorkflowID == id {
			of = append(of, details[i])
		}
	}
	return of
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
