package analyze

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/model"
)

// shiftAtThirty is sixty runs of one job that gets slower at run 30; branchOf
// names each run's event and head branch.
func shiftAtThirty(branchOf func(i int) (event, branch string)) []model.RunDetail {
	details := makeTimedDetails(plateaus(30, time.Minute, 90*time.Second))
	for i := range details {
		details[i].Run.Event, details[i].Run.HeadBranch = branchOf(i)
		details[i].Run.HeadSHA = fmt.Sprintf("sha-%02d", i)
	}
	return details
}

func onDefaultBranch(t *testing.T, details []model.RunDetail) ChangePointDetail {
	t.Helper()
	engine := NewEngine(ChangePointAnalyzer{})
	engine.DefaultBranch = "main"
	result := engine.Run(t.Context(), details, details, nil, map[int64]string{100: "CI"})
	points := changePoints(&result)
	require.Len(t, points, 1)
	return points[0]
}

func TestDefaultBranch_AShiftThatStartsInAPullRequestRunNamesTheNextCommitOnTheDefaultBranch(t *testing.T) {
	details := shiftAtThirty(func(i int) (string, string) {
		if i%4 == 0 {
			return "push", "main"
		}
		return "pull_request", "feature"
	})

	point := onDefaultBranch(t, details)

	assert.Equal(t, details[30].Run.CreatedAt, point.Date, "the shift is still dated where it starts")
	assert.Equal(t, "sha-32", point.CommitSHA)
	assert.Equal(t, "main", point.CommitBranch)
}

func TestDefaultBranch_AJobThatNeverRanOnTheDefaultBranchNamesNoCommit(t *testing.T) {
	point := onDefaultBranch(t, shiftAtThirty(func(int) (string, string) { return "pull_request", "feature" }))

	assert.Empty(t, point.CommitSHA)
	assert.Empty(t, point.CommitBranch)
}

func TestDefaultBranch_APullRequestFromAForkBranchOfTheSameNameIsNotOnIt(t *testing.T) {
	details := shiftAtThirty(func(i int) (string, string) {
		if i == 40 {
			return "schedule", "main"
		}
		return "pull_request", "main"
	})

	assert.Equal(t, "sha-40", onDefaultBranch(t, details).CommitSHA)
}

func TestDefaultBranch_WithoutOneTheCommitIsTheRunWhereTheShiftStarts(t *testing.T) {
	details := shiftAtThirty(func(int) (string, string) { return "pull_request", "feature" })

	result := NewEngine(ChangePointAnalyzer{}).Run(t.Context(), details, details, nil, map[int64]string{100: "CI"})

	points := changePoints(&result)
	require.Len(t, points, 1)
	assert.Equal(t, "sha-30", points[0].CommitSHA)
	assert.Empty(t, points[0].CommitBranch)
}

func descriptionOf(t *testing.T, details []model.RunDetail) string {
	t.Helper()
	engine := NewEngine(ChangePointAnalyzer{})
	engine.DefaultBranch = "main"
	result := engine.Run(t.Context(), details, details, nil, map[int64]string{100: "CI"})
	require.Len(t, result.Findings, 1)
	return result.Findings[0].Description
}

func TestDefaultBranch_TheDescriptionNamesTheCommitTheFindingCarries(t *testing.T) {
	onMainAfter := descriptionOf(t, shiftAtThirty(func(i int) (string, string) {
		if i%4 == 0 {
			return "push", "main"
		}
		return "pull_request", "feature"
	}))
	never := descriptionOf(t, shiftAtThirty(func(int) (string, string) { return "pull_request", "feature" }))

	assert.Contains(t, onMainAfter, "first on main at sha-32")
	assert.NotContains(t, onMainAfter, "sha-30")
	assert.NotContains(t, never, "commit")
	assert.NotContains(t, never, "sha-30")
}
