package main

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/app"
	"github.com/vertti/ci-snitch/internal/diag"
	"github.com/vertti/ci-snitch/internal/github"
	"github.com/vertti/ci-snitch/internal/model"
	"github.com/vertti/ci-snitch/internal/output"
)

func TestParseSinceFrom(t *testing.T) {
	now := time.Date(2026, 4, 15, 12, 0, 0, 0, time.UTC)

	// Relative forms truncate to UTC midnight: the GitHub `created` filter is
	// date-only, so a mid-day `since` timestamp disagrees with what the API
	// returns — runs from the since-day's morning were listed by the API but
	// never recognized as cached (timestamp comparison), re-fetched forever.
	day := func(t time.Time) time.Time {
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	}
	tests := []struct {
		name    string
		input   string
		want    time.Time
		wantErr string
	}{
		{name: "absolute date", input: "2026-01-01", want: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
		{name: "days", input: "60d", want: day(now.AddDate(0, 0, -60))},
		{name: "weeks", input: "2w", want: day(now.AddDate(0, 0, -14))},
		{name: "months", input: "3mo", want: day(now.AddDate(0, -3, 0))},
		{name: "single day", input: "1d", want: day(now.AddDate(0, 0, -1))},
		{name: "single month", input: "1mo", want: day(now.AddDate(0, -1, 0))},
		{name: "zero days", input: "0d", wantErr: "in the past"},
		{name: "future date", input: "2026-06-01", wantErr: "in the past"}, // "now" in this test is 2026-04-15
		{name: "too short", input: "x", wantErr: "unrecognized format"},
		{name: "empty", input: "", wantErr: "unrecognized format"},
		{name: "bad suffix", input: "5y", wantErr: "unrecognized format"},
		{name: "bad number days", input: "abcd", wantErr: "unrecognized format"},
		{name: "bad number months", input: "abmo", wantErr: "unrecognized format"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseSinceFrom(tt.input, now)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestGitHubRemoteRe(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want string
		ok   bool
	}{
		{name: "ssh", url: "git@github.com:vertti/ci-snitch.git", want: "vertti/ci-snitch", ok: true},
		{name: "https", url: "https://github.com/vertti/ci-snitch.git", want: "vertti/ci-snitch", ok: true},
		{name: "https no .git", url: "https://github.com/vertti/ci-snitch", want: "vertti/ci-snitch", ok: true},
		{name: "ssh no .git", url: "git@github.com:org/repo", want: "org/repo", ok: true},
		{name: "ssh dotted repo", url: "git@github.com:vercel/next.js.git", want: "vercel/next.js", ok: true},
		{name: "https dotted repo", url: "https://github.com/socketio/socket.io.git", want: "socketio/socket.io", ok: true},
		{name: "https dotted no .git", url: "https://github.com/socketio/socket.io", want: "socketio/socket.io", ok: true},
		{name: "dotted owner", url: "git@github.com:my.org/repo.git", want: "my.org/repo", ok: true},
		{name: "not github", url: "git@gitlab.com:org/repo.git", ok: false},
		{name: "bare path", url: "/tmp/some-repo", ok: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := gitHubRemoteRe.FindStringSubmatch(tt.url)
			if !tt.ok {
				assert.Nil(t, m)
				return
			}
			require.NotNil(t, m)
			assert.Equal(t, tt.want, m[1])
		})
	}
}

func TestAnalyze_RuntimeErrorDoesNotPrintUsage(t *testing.T) {
	cmd := newRootCmd()
	out := new(bytes.Buffer)
	cmd.SetOut(out)
	cmd.SetErr(out)
	cmd.SetArgs([]string{"analyze", "owner/repo", "--since", "garbage"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.NotContains(t, out.String(), "Usage:",
		"a runtime error must not bury the message under the full usage block")
}

func TestAnalyze_UnknownFormatFailsBeforeFetching(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "dummy-token-no-network-expected")
	cmd := newRootCmd()
	out := new(bytes.Buffer)
	cmd.SetOut(out)
	cmd.SetErr(out)
	cmd.SetArgs([]string{"analyze", "owner/repo", "--format", "yaml"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), `unknown format "yaml"`,
		"format must be validated before any API call is made")
}

func TestAnalyze_RawOutputRequiresLLMFormat(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "dummy-token-no-network-expected")
	cmd := newRootCmd()
	out := new(bytes.Buffer)
	cmd.SetOut(out)
	cmd.SetErr(out)
	cmd.SetArgs([]string{"analyze", "owner/repo", "--format", "json", "--raw-output", "x.json"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--raw-output requires --format llm",
		"silently ignoring --raw-output hides a user mistake")
}

// stubFetcher implements app.WorkflowFetcher for testing.
type stubFetcher struct {
	workflows []model.Workflow
	runs      []model.WorkflowRun
	details   []model.RunDetail
}

func (f *stubFetcher) ListWorkflows(_ context.Context) ([]model.Workflow, error) {
	return f.workflows, nil
}

func (f *stubFetcher) FetchRuns(_ context.Context, _ int64, _ time.Time, _ string) ([]model.WorkflowRun, []diag.Diagnostic, error) {
	return f.runs, nil, nil
}

func (*stubFetcher) FetchRunsBefore(context.Context, int64, time.Time, int, string) ([]model.WorkflowRun, error) {
	return nil, nil
}

func (*stubFetcher) DefaultBranch(context.Context) (string, error) { return "", nil }

func (f *stubFetcher) FetchRunDetails(_ context.Context, _ []model.WorkflowRun) ([]model.RunDetail, []diag.Diagnostic) {
	return f.details, nil
}

func (f *stubFetcher) FetchRunDetailsGraphQL(_ context.Context, runs []model.WorkflowRun) ([]model.RunDetail, []diag.Diagnostic) {
	return f.FetchRunDetails(context.Background(), runs)
}

func (f *stubFetcher) GetCommitInfo(_ context.Context, _ string) (github.CommitInfo, error) {
	return github.CommitInfo{}, nil
}

func (f *stubFetcher) RateLimit(_ context.Context) (github.RateLimitStatus, error) {
	pool := github.RatePool{Remaining: 5000, Limit: 5000, ResetAt: time.Now().Add(time.Hour)}
	return github.RateLimitStatus{Core: pool, GraphQL: pool}, nil
}

func TestServiceRun_BasicPipeline(t *testing.T) {
	now := time.Now()
	wf := model.Workflow{ID: 1, Name: "CI"}
	run := model.WorkflowRun{
		ID: 100, WorkflowID: 1, WorkflowName: "CI",
		Status: "completed", Conclusion: "success",
		HeadBranch: "main", HeadSHA: "abc123",
		RunAttempt: 1,
		CreatedAt:  now.Add(-1 * time.Hour),
		StartedAt:  now.Add(-1 * time.Hour),
		UpdatedAt:  now.Add(-30 * time.Minute),
	}
	detail := model.RunDetail{
		Run: run,
		Jobs: []model.Job{{
			ID: 200, RunID: 100, Name: "build",
			Status: "completed", Conclusion: "success",
			StartedAt:   now.Add(-1 * time.Hour),
			CompletedAt: now.Add(-30 * time.Minute),
			Labels:      []string{"ubuntu-latest"},
		}},
	}

	svc := &app.Service{
		Client: &stubFetcher{
			workflows: []model.Workflow{wf},
			runs:      []model.WorkflowRun{run},
			details:   []model.RunDetail{detail},
		},
		Prog: output.NewProgress(),
	}

	result, err := svc.Run(context.Background(), &app.Options{
		Repo:  "test/repo",
		Since: now.Add(-7 * 24 * time.Hour),
	})
	require.NoError(t, err)
	assert.Equal(t, 1, result.Meta.TotalRuns)
	assert.Equal(t, "test/repo", result.Meta.Repo)
	assert.NotEmpty(t, result.Findings)
}

func TestServiceRun_PartialHydrationReachesTheReportAndTheGate(t *testing.T) {
	now := time.Now()
	var runs []model.WorkflowRun
	var details []model.RunDetail
	for id := int64(100); id < 103; id++ {
		run := model.WorkflowRun{
			ID: id, WorkflowID: 1, WorkflowName: "CI",
			Status: "completed", Conclusion: "success",
			HeadBranch: "main", HeadSHA: "abc123", RunAttempt: 1,
			CreatedAt: now.Add(-time.Hour), StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-30 * time.Minute),
		}
		runs = append(runs, run)
		details = append(details, model.RunDetail{Run: run, Jobs: []model.Job{{
			ID: 200 + id, RunID: id, Name: "build", Status: "completed", Conclusion: "success",
			StartedAt: now.Add(-time.Hour), CompletedAt: now.Add(-30 * time.Minute),
			Labels: []string{"ubuntu-latest"},
		}}})
	}
	svc := &app.Service{
		Client: &stubFetcher{workflows: []model.Workflow{{ID: 1, Name: "CI"}}, runs: runs, details: details[:2]},
		Prog:   output.NewProgressQuiet(),
	}

	result, err := svc.Run(context.Background(), &app.Options{Repo: "test/repo", Since: now.Add(-7 * 24 * time.Hour)})
	require.NoError(t, err)

	var report bytes.Buffer
	require.NoError(t, output.MarkdownFormatter{}.Format(&report, &result))
	assert.Contains(t, report.String(), "> **Partial data:** 1 workflow is missing run details (CI: 2 of 3 runs fetched)")

	var gate bytes.Buffer
	conds, err := parseFailOn("partial-data")
	require.NoError(t, err)
	var ec *exitCodeError
	require.ErrorAs(t, applyFailOnGate(&gate, conds, &result), &ec)
	assert.Equal(t, 2, ec.code)
	assert.Contains(t, gate.String(), "fail-on: partial data: CI has details for 2 of 3 runs")
}

func TestServiceRun_NoRunsError(t *testing.T) {
	svc := &app.Service{
		Client: &stubFetcher{
			workflows: []model.Workflow{{ID: 1, Name: "CI"}},
		},
		Prog: output.NewProgress(),
	}

	_, err := svc.Run(context.Background(), &app.Options{
		Repo:  "test/repo",
		Since: time.Now().Add(-7 * 24 * time.Hour),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no runs found")
}

func TestServiceRun_WorkflowFilter(t *testing.T) {
	now := time.Now()
	run := model.WorkflowRun{
		ID: 100, WorkflowID: 2, WorkflowName: "Deploy",
		Status: "completed", Conclusion: "success",
		HeadBranch: "main", HeadSHA: "abc123", RunAttempt: 1,
		CreatedAt: now.Add(-1 * time.Hour),
		StartedAt: now.Add(-1 * time.Hour),
		UpdatedAt: now.Add(-30 * time.Minute),
	}
	detail := model.RunDetail{
		Run: run,
		Jobs: []model.Job{{
			ID: 200, RunID: 100, Name: "deploy",
			Status: "completed", Conclusion: "success",
			StartedAt: now.Add(-1 * time.Hour), CompletedAt: now.Add(-30 * time.Minute),
			Labels: []string{"ubuntu-latest"},
		}},
	}

	svc := &app.Service{
		Client: &stubFetcher{
			workflows: []model.Workflow{
				{ID: 1, Name: "CI"},
				{ID: 2, Name: "Deploy"},
			},
			runs:    []model.WorkflowRun{run},
			details: []model.RunDetail{detail},
		},
		Prog: output.NewProgress(),
	}

	result, err := svc.Run(context.Background(), &app.Options{
		Repo:     "test/repo",
		Workflow: "Deploy",
		Since:    now.Add(-7 * 24 * time.Hour),
	})
	require.NoError(t, err)
	assert.Equal(t, 1, result.Meta.TotalRuns)
}

func TestClientLogger_QuietSilencesTheClientsNotices(t *testing.T) {
	var loud, quiet bytes.Buffer
	clientLogger(&loud, false).Info("GraphQL batch failed, falling back to REST")
	clientLogger(&quiet, true).Info("GraphQL batch failed, falling back to REST")

	assert.Contains(t, loud.String(), "falling back to REST")
	assert.Empty(t, quiet.String(), "-q promises no progress or diagnostic output on stderr")
}
