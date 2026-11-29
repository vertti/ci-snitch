package analyze

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/model"
)

type plateau struct {
	runs    int
	seconds int
}

func slowdownCategory(t *testing.T, plateaus ...plateau) string {
	t.Helper()
	return shiftCategory(t, DirectionSlowdown, plateaus...)
}

func speedupCategory(t *testing.T, plateaus ...plateau) string {
	t.Helper()
	return shiftCategory(t, DirectionSpeedup, plateaus...)
}

// shiftCategory runs change-point detection over one job whose duration moves
// through the given plateaus and returns the category of its one notable shift
// in the given direction.
func shiftCategory(t *testing.T, direction string, plateaus ...plateau) string {
	t.Helper()
	base := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	var details []model.RunDetail
	for _, p := range plateaus {
		for range p.runs {
			i := len(details)
			start := base.Add(time.Duration(i) * time.Hour)
			end := start.Add(time.Duration(p.seconds+i%5-2) * time.Second)
			details = append(details, model.RunDetail{
				Run: model.WorkflowRun{
					ID: int64(9000 + i), WorkflowID: 900, Status: "completed", Conclusion: "success",
					HeadSHA: "abc12345", CreatedAt: start, StartedAt: start, UpdatedAt: end,
				},
				Jobs: []model.Job{{Name: "build", StartedAt: start, CompletedAt: end}},
			})
		}
	}

	result := NewEngine(ChangePointAnalyzer{}).Run(context.Background(), details, details, nil, map[int64]string{900: "CI"})

	var categories []string
	for _, f := range result.Findings {
		if d, ok := f.Detail.(ChangePointDetail); ok && d.Direction == direction && d.Category != CategoryMinor {
			categories = append(categories, d.Category)
		}
	}
	require.Len(t, categories, 1, "want exactly one notable %s", direction)
	return categories[0]
}

func TestChangePoints_SlowdownThatStillHoldsIsARegression(t *testing.T) {
	assert.Equal(t, CategoryRegression, slowdownCategory(t, plateau{40, 60}, plateau{20, 90}))
}

func TestChangePoints_SlowdownUndoneAfterAFewRunsIsNotARegression(t *testing.T) {
	assert.Equal(t, CategoryReverted, slowdownCategory(t, plateau{40, 60}, plateau{6, 90}, plateau{40, 60}))
}

func TestChangePoints_ReturnFromAShortSpeedupIsNotARegression(t *testing.T) {
	assert.Equal(t, CategoryReverted, slowdownCategory(t, plateau{60, 90}, plateau{10, 55}, plateau{20, 90}))
}

func TestChangePoints_LosingALongHeldSpeedupIsARegression(t *testing.T) {
	assert.Equal(t, CategoryRegression, slowdownCategory(t, plateau{15, 90}, plateau{60, 55}, plateau{15, 90}))
}

func TestChangePoints_SlowdownWithMostOfItLeftIsStillARegression(t *testing.T) {
	assert.Equal(t, CategoryRegression, slowdownCategory(t, plateau{40, 60}, plateau{15, 180}, plateau{30, 150}))
}

func TestChangePoints_SlowdownWithLittleOfItLeftIsNotARegression(t *testing.T) {
	assert.Equal(t, CategoryReverted, slowdownCategory(t, plateau{40, 60}, plateau{15, 180}, plateau{30, 75}))
}

func TestChangePoints_SlowdownUndoneInTwoStepsIsNotARegression(t *testing.T) {
	assert.Equal(t, CategoryReverted, slowdownCategory(t, plateau{40, 60}, plateau{15, 180}, plateau{15, 120}, plateau{30, 62}))
}

func TestChangePoints_SlowdownOutOfAShortDipThatEndsAboveThePriorLevelIsARegression(t *testing.T) {
	assert.Equal(t, CategoryRegression, slowdownCategory(t, plateau{40, 60}, plateau{10, 20}, plateau{20, 80}))
}

func TestChangePoints_SpeedupThatStillHoldsIsASpeedup(t *testing.T) {
	assert.Equal(t, CategorySpeedup, speedupCategory(t, plateau{40, 90}, plateau{20, 60}))
}

func TestChangePoints_SpeedupThatOnlyUndidAShortSlowdownIsNotASpeedup(t *testing.T) {
	assert.Equal(t, CategoryReverted, speedupCategory(t, plateau{40, 60}, plateau{6, 90}, plateau{40, 60}))
}

func TestChangePoints_SpeedupThatWasLostIsNotASpeedup(t *testing.T) {
	assert.Equal(t, CategoryReverted, speedupCategory(t, plateau{60, 90}, plateau{10, 55}, plateau{20, 90}))
}

func TestChangePoints_SpeedupFromAPeakToBelowThePriorLevelIsASpeedup(t *testing.T) {
	assert.Equal(t, CategorySpeedup, speedupCategory(t, plateau{40, 54}, plateau{10, 165}, plateau{28, 16}))
}
