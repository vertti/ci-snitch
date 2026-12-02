package app

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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

func TestShow_FetchesTheNamedWorkflowAloneAndNoRunsBeforeTheWindow(t *testing.T) {
	ci := fakeRunDetail(1, "success")
	docs := fakeRunDetail(2, "success")
	docs.Run.WorkflowID, docs.Run.WorkflowName = 2, "Docs"
	f := fetcherFor(ci, docs)
	f.workflows = append(f.workflows, model.Workflow{ID: 2, Name: "Docs"})
	f.runs = map[int64][]model.WorkflowRun{1: {ci.Run}, 2: {docs.Run}}
	svc := &Service{Client: f, Prog: output.NewProgressQuiet()}

	v, err := svc.Show(context.Background(), &Options{Repo: "example-org/example-repo", Since: testBase.Add(-24 * time.Hour)}, "Docs")

	require.NoError(t, err)
	assert.Equal(t, "Docs", v.Workflow)
	assert.Equal(t, []int64{2}, f.hydratedIDs)
	assert.Empty(t, f.topUps)
	require.NotNil(t, v.TypicalRun)
	assert.Equal(t, int64(2), v.TypicalRun.RunID)
}

func TestShow_RecordsMissingRunDetailsInMeta(t *testing.T) {
	f := baseFetcher()
	f.details = f.details[:1]
	svc := &Service{Client: f, Prog: output.NewProgressQuiet()}

	v, err := svc.Show(context.Background(), &Options{Repo: "example-org/example-repo", Since: testBase.Add(-24 * time.Hour)}, "CI")

	require.NoError(t, err)
	require.Len(t, v.Meta.Incomplete, 1)
	assert.Equal(t, 1, v.Meta.Incomplete[0].Hydrated)
}
