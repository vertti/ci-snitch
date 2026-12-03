package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/analyze"
	"github.com/vertti/ci-snitch/internal/diag"
	"github.com/vertti/ci-snitch/internal/model"
	"github.com/vertti/ci-snitch/internal/output"
)

func TestResolveWorkflow(t *testing.T) {
	workflows := []model.Workflow{
		{ID: 1, Name: "CI", Path: ".github/workflows/ci.yml"},
		{ID: 2, Name: "CI nightly", Path: ".github/workflows/nightly.yml"},
		{ID: 3, Name: "Release", Path: ".github/workflows/release.yml"},
		{ID: 4, Name: "Deploy", Path: ".github/workflows/deploy-a.yml"},
		{ID: 5, Name: "Deploy", Path: ".github/workflows/deploy-b.yml"},
	}
	tests := []struct {
		name, query string
		want        int64
		wantErr     string
	}{
		{name: "exact name before substring", query: "CI", want: 1},
		{name: "unique case-insensitive substring", query: "releas", want: 3},
		{name: "file name", query: "deploy-b.yml", want: 5},
		{name: "path", query: ".github/workflows/deploy-a.yml", want: 4},
		{name: "several substring matches", query: "ci", wantErr: `"ci" matches 2 workflows: CI (.github/workflows/ci.yml), CI nightly (.github/workflows/nightly.yml)`},
		{name: "a name two workflows share", query: "Deploy", wantErr: `"Deploy" matches 2 workflows: Deploy (.github/workflows/deploy-a.yml), Deploy (.github/workflows/deploy-b.yml)`},
		{name: "nothing", query: "lint", wantErr: `workflow "lint" not found; available workflows: CI, CI nightly,`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wf, err := resolveWorkflow(workflows, tt.query)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, wf.ID)
		})
	}
}

func TestShow_FetchesEveryWorkflowWithItsRunsBeforeTheWindowAndDescribesTheNamedOne(t *testing.T) {
	ci := fakeRunDetail(1, "success")
	docs := fakeRunDetail(2, "success")
	docs.Run.WorkflowID, docs.Run.WorkflowName = 2, "Docs"
	f := fetcherFor(ci, docs)
	f.workflows = append(f.workflows, model.Workflow{ID: 2, Name: "Docs"})
	f.runs = map[int64][]model.WorkflowRun{1: {ci.Run}, 2: {docs.Run}}
	svc := &Service{Client: f, Prog: output.NewProgressQuiet()}

	v, err := svc.Show(context.Background(), &Options{Repo: "example-org/example-repo", Since: testBase.Add(-24 * time.Hour)}, "Docs")

	require.NoError(t, err)
	wv, ok := v.(*analyze.WorkflowView)
	require.True(t, ok)
	assert.Equal(t, "Docs", wv.Workflow)
	assert.ElementsMatch(t, []int64{1, 2}, f.hydratedIDs)
	assert.Len(t, f.topUps, 2)
	assert.Equal(t, 1, wv.Meta.TotalRuns, "CI's run is not Docs'")
	require.NotNil(t, wv.TypicalRun)
	assert.Equal(t, int64(2), wv.TypicalRun.RunID)
}

func TestShow_RecordsMissingRunDetailsInMeta(t *testing.T) {
	f := baseFetcher()
	f.details = f.details[:1]
	svc := &Service{Client: f, Prog: output.NewProgressQuiet()}

	v, err := svc.Show(context.Background(), &Options{Repo: "example-org/example-repo", Since: testBase.Add(-24 * time.Hour)}, "CI")

	require.NoError(t, err)
	wv, ok := v.(*analyze.WorkflowView)
	require.True(t, ok)
	require.Len(t, wv.Meta.Incomplete, 1)
	assert.Equal(t, 1, wv.Meta.Incomplete[0].Hydrated)
}

// twoWorkflowsWithABuild is CI (ID 1) and Docs (ID 2), each with a run whose
// job is named build; Docs' runs also have a lint job.
func twoWorkflowsWithABuild() *fakeFetcher {
	ci := fakeRunDetail(1, "success")
	docs := fakeRunDetail(2, "success")
	docs.Run.WorkflowID, docs.Run.WorkflowName = 2, "Docs"
	lint := docs.Jobs[0]
	lint.Name = "lint (ubuntu)"
	docs.Jobs = append(docs.Jobs, lint)
	f := fetcherFor(ci, docs)
	f.workflows = append(f.workflows, model.Workflow{ID: 2, Name: "Docs"})
	f.runs = map[int64][]model.WorkflowRun{1: {ci.Run}, 2: {docs.Run}}
	return f
}

func TestShow_ANameNoWorkflowHasIsAJob(t *testing.T) {
	f := twoWorkflowsWithABuild()
	svc := &Service{Client: f, Prog: output.NewProgressQuiet()}

	v, err := svc.Show(context.Background(), &Options{Repo: "example-org/example-repo", Since: testBase.Add(-24 * time.Hour)}, "LINT")

	require.NoError(t, err)
	jv, ok := v.(*analyze.JobView)
	require.True(t, ok)
	assert.Equal(t, "Docs", jv.Workflow)
	assert.Equal(t, "lint", jv.Job)
	assert.ElementsMatch(t, []int64{1, 2}, f.hydratedIDs, "every workflow is fetched to find the job")
}

func TestShow_AJobInSeveralWorkflowsListsThem(t *testing.T) {
	svc := &Service{Client: twoWorkflowsWithABuild(), Prog: output.NewProgressQuiet()}

	_, err := svc.Show(context.Background(), &Options{Repo: "example-org/example-repo", Since: testBase.Add(-24 * time.Hour)}, "build")

	require.EqualError(t, err, `"build" matches 2 jobs: build (CI), build (Docs); name the workflow with --workflow`)
}

func TestShow_TheWorkflowFlagLooksForTheJobInThatWorkflowAlone(t *testing.T) {
	f := twoWorkflowsWithABuild()
	svc := &Service{Client: f, Prog: output.NewProgressQuiet()}

	v, err := svc.Show(context.Background(), &Options{Repo: "example-org/example-repo", Since: testBase.Add(-24 * time.Hour), Workflow: "docs"}, "build")

	require.NoError(t, err)
	jv, ok := v.(*analyze.JobView)
	require.True(t, ok)
	assert.Equal(t, "Docs", jv.Workflow, "CI's build is not looked at")
}

func TestShow_NoWorkflowOrJobMatches(t *testing.T) {
	svc := &Service{Client: twoWorkflowsWithABuild(), Prog: output.NewProgressQuiet()}

	_, err := svc.Show(context.Background(), &Options{Repo: "example-org/example-repo", Since: testBase.Add(-24 * time.Hour)}, "deploy")

	require.EqualError(t, err, `no workflow, job or step matches "deploy"; workflows: CI, Docs`)
}

func TestResolveJob_AnExactNameBeatsAPartOfAnother(t *testing.T) {
	details := []model.RunDetail{fakeRunDetail(1, "success")}
	details[0].Jobs = append(details[0].Jobs, model.Job{Name: "build docs"})

	got, err := resolveTarget(details, map[int64]string{1: "CI"}, "build")

	require.NoError(t, err)
	assert.Equal(t, target{workflowID: 1, job: "build"}, got)
}

func TestShow_AJobNamesOnlyItsOwnWorkflowAsMissingRunDetails(t *testing.T) {
	f := twoWorkflowsWithABuild()
	f.details = f.details[1:]
	svc := &Service{Client: f, Prog: output.NewProgressQuiet()}

	v, err := svc.Show(context.Background(), &Options{Repo: "example-org/example-repo", Since: testBase.Add(-24 * time.Hour)}, "lint")

	require.NoError(t, err)
	jv, ok := v.(*analyze.JobView)
	require.True(t, ok)
	assert.Empty(t, jv.Meta.Incomplete, "CI's missing run is not the lint job's")
}

func TestShow_AJobIsNotMissingTheRunsOfAnotherWorkflowWithItsWorkflowsName(t *testing.T) {
	f := twoWorkflowsWithABuild()
	f.workflows[1].Name = "CI"
	f.details = f.details[:1]
	svc := &Service{Client: f, Prog: output.NewProgressQuiet()}

	v, err := svc.Show(context.Background(), &Options{Repo: "example-org/example-repo", Since: testBase.Add(-24 * time.Hour)}, "build")

	require.NoError(t, err)
	jv, ok := v.(*analyze.JobView)
	require.True(t, ok)
	assert.Equal(t, []int64{1}, jv.Meta.WorkflowIDs)
	assert.Empty(t, jv.Meta.Incomplete, "the other CI's run is missing, not this one's")
}

func withStep(rd *model.RunDetail, step string) *model.RunDetail {
	j := &rd.Jobs[0]
	j.Steps = append(j.Steps, model.Step{Name: step, Conclusion: "success", StartedAt: j.StartedAt, CompletedAt: j.CompletedAt})
	return rd
}

func TestShow_ANameNoWorkflowOrJobHasIsAStepInEveryWorkflow(t *testing.T) {
	f := twoWorkflowsWithABuild()
	withStep(&f.details[0], "Set up Go")
	withStep(&f.details[1], "Set up Go")
	svc := &Service{Client: f, Prog: output.NewProgressQuiet()}

	v, err := svc.Show(context.Background(), &Options{Repo: "example-org/example-repo", Since: testBase.Add(-24 * time.Hour)}, "set up")

	require.NoError(t, err)
	sv, ok := v.(*analyze.StepView)
	require.True(t, ok)
	assert.Equal(t, "Set up Go", sv.Step)
	assert.Len(t, sv.Jobs, 2)
	assert.Equal(t, []int64{1, 2}, sv.Meta.WorkflowIDs)
	assert.Equal(t, 2, sv.Meta.TotalRuns)
}

func TestResolveTarget_AJobBeatsAStepOfItsNameAndAStepBeatsAPartOfAJobsName(t *testing.T) {
	rd := fakeRunDetail(1, "success")
	withStep(withStep(&rd, "build"), "lint")
	rd.Jobs = append(rd.Jobs, model.Job{Name: "lint docs", StartedAt: testBase})
	details := []model.RunDetail{rd}

	job, err := resolveTarget(details, map[int64]string{1: "CI"}, "build")
	require.NoError(t, err)
	assert.Equal(t, target{workflowID: 1, job: "build"}, job)

	step, err := resolveTarget(details, map[int64]string{1: "CI"}, "lint")
	require.NoError(t, err)
	assert.Equal(t, target{step: "lint"}, step)
}

func TestResolveTarget_SeveralStepsListTheirNames(t *testing.T) {
	rd := fakeRunDetail(1, "success")
	withStep(withStep(&rd, "Run unit tests"), "Run e2e tests")

	_, err := resolveTarget([]model.RunDetail{rd}, map[int64]string{1: "CI"}, "tests")

	require.EqualError(t, err, `"tests" matches 2 steps: Run e2e tests, Run unit tests`)
}

func TestShow_ARunCreatedAfterTheWindowDoesNotDecideWhatANameIs(t *testing.T) {
	inWindow := fakeRunDetail(1, "success")
	inWindow.Jobs[0].Name = "compile docs"
	later := fakeRunDetail(2, "success")
	later.Run.CreatedAt = testBase.Add(2 * time.Hour)
	later.Jobs[0].Name = "package"
	withStep(&later, "compile")
	f := fetcherFor(inWindow, later)
	svc := &Service{Client: f, Prog: output.NewProgressQuiet()}

	v, err := svc.Show(context.Background(), &Options{Repo: "example-org/example-repo", Since: testBase.Add(-time.Hour), Now: testBase.Add(time.Hour)}, "compile")

	require.NoError(t, err)
	jv, ok := v.(*analyze.JobView)
	require.True(t, ok, "got %T", v)
	assert.Equal(t, "compile docs", jv.Job)
}

func TestShow_AWorkflowsWhatIfSavesWaitingOnThePushesItEndsLast(t *testing.T) {
	f := twoWorkflowsWithABuild()
	f.defaultBranch = "main"
	for i := range f.details {
		run := &f.details[i].Run
		run.Event, run.HeadBranch = "pull_request", "feature"
	}
	f.runs = map[int64][]model.WorkflowRun{1: {f.details[0].Run}, 2: {f.details[1].Run}}
	svc := &Service{Client: f, Prog: output.NewProgressQuiet()}
	opts := &Options{Repo: "example-org/example-repo", Since: testBase.Add(-24 * time.Hour), Now: testBase.Add(time.Hour)}
	weeks := 25.0 / (7 * 24)

	docs, err := svc.Show(context.Background(), opts, "Docs")
	require.NoError(t, err)
	ci, err := svc.Show(context.Background(), opts, "CI")
	require.NoError(t, err)

	dv, ok := docs.(*analyze.WorkflowView)
	require.True(t, ok)
	assert.InDelta(t, 1/weeks*57.5/3600, *dv.WhatIf[2].WaitingHoursPerWeek, 1e-9,
		"Docs ends a minute after CI; half its 1m55s run is under that lead")
	cv, ok := ci.(*analyze.WorkflowView)
	require.True(t, ok)
	assert.Zero(t, *cv.WhatIf[2].WaitingHoursPerWeek, "CI never ends a push last")
}

// onePush is twoWorkflowsWithABuild's runs as one pull-request push that
// Docs ends a minute after CI, in a window of 25 hours.
func onePush() (*fakeFetcher, *Options) {
	f := twoWorkflowsWithABuild()
	f.defaultBranch = "main"
	for i := range f.details {
		run := &f.details[i].Run
		run.Event, run.HeadBranch = "pull_request", "feature"
	}
	f.runs = map[int64][]model.WorkflowRun{1: {f.details[0].Run}, 2: {f.details[1].Run}}
	return f, &Options{Repo: "example-org/example-repo", Since: testBase.Add(-24 * time.Hour), Now: testBase.Add(time.Hour)}
}

func showWorkflow(t *testing.T, f *fakeFetcher, opts *Options, name string) *analyze.WorkflowView {
	t.Helper()
	v, err := (&Service{Client: f, Prog: output.NewProgressQuiet()}).Show(context.Background(), opts, name)
	require.NoError(t, err)
	wv, ok := v.(*analyze.WorkflowView)
	require.True(t, ok)
	return wv
}

func TestShow_WaitingIsUnknownWhenAnotherWorkflowIsMissingRuns(t *testing.T) {
	f, opts := onePush()
	f.details = f.details[:1]

	v := showWorkflow(t, f, opts, "CI")

	assert.Nil(t, v.WhatIf[2].WaitingHoursPerWeek)
	assert.Equal(t, "Docs is missing run details, so which workflow ended a push last is not known", v.WaitingUnavailable)
	assert.Empty(t, v.Meta.Incomplete, "CI's own runs are all here")
}

func TestShow_WaitingIsUnknownWithoutTheDefaultBranch(t *testing.T) {
	f, opts := onePush()
	f.defaultBranchErr = errors.New("repository request failed")

	v := showWorkflow(t, f, opts, "Docs")

	assert.Nil(t, v.WhatIf[2].WaitingHoursPerWeek)
	assert.Equal(t, "the default branch could not be read, so pull-request pushes are not known", v.WaitingUnavailable)
	assertHasDiagnostic(t, v.Diagnostics, diag.KindNetwork, "what a cut saves in waiting is not known")
}

func TestShow_APushCreatedAfterTheWindowSavesNoWaiting(t *testing.T) {
	f, opts := onePush()
	opts.Now = testBase.Add(90 * time.Second)

	v := showWorkflow(t, f, opts, "Docs")

	assert.Zero(t, *v.WhatIf[2].WaitingHoursPerWeek, "Docs' run of the push was created at the window's end")
}

func TestShow_AWorkflowNoneOfWhoseRunsCouldBeFetchedIsAnError(t *testing.T) {
	f, opts := onePush()
	f.details = f.details[1:]

	_, err := (&Service{Client: f, Prog: output.NewProgressQuiet()}).Show(context.Background(), opts, "CI")

	require.EqualError(t, err, "none of the 1 listed runs could be fetched")
}

func TestShow_AWorkflowWhoseRunCameBackTruncatedIsShownAsPartial(t *testing.T) {
	f, opts := onePush()
	f.details[0].Truncated = true

	v := showWorkflow(t, f, opts, "CI")

	assert.Equal(t, 1, v.Meta.TotalRuns)
	require.Len(t, v.Meta.Incomplete, 1)
	assert.Nil(t, v.WhatIf[2].WaitingHoursPerWeek)
}
