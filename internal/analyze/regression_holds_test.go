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
	var categories []string
	shifts := notableShifts(t, plateaus...)
	for i := range shifts {
		if shifts[i].Direction == direction {
			categories = append(categories, shifts[i].Category)
		}
	}
	require.Len(t, categories, 1, "want exactly one notable %s", direction)
	return categories[0]
}

func notableShifts(t *testing.T, plateaus ...plateau) []ChangePointDetail {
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

	var shifts []ChangePointDetail
	for _, f := range result.Findings {
		if d, ok := f.Detail.(ChangePointDetail); ok && d.Category != CategoryMinor {
			shifts = append(shifts, d)
		}
	}
	return shifts
}

func categoriesOf(shifts []ChangePointDetail) []string {
	categories := make([]string, len(shifts))
	for i := range shifts {
		categories[i] = shifts[i].Category
	}
	return categories
}

func TestChangePoints_SlowdownThatStillHoldsIsARegression(t *testing.T) {
	assert.Equal(t, CategoryRegression, slowdownCategory(t, plateau{40, 60}, plateau{20, 90}))
}

func TestChangePoints_SlowdownUndoneAfterAFewRunsIsNotARegression(t *testing.T) {
	assert.Equal(t, CategoryReverted, slowdownCategory(t, plateau{40, 60}, plateau{14, 90}, plateau{40, 60}))
}

func TestChangePoints_SlowdownIsNotARegressionOnceSixOfTheLastTenRunsAreBack(t *testing.T) {
	assert.Equal(t, CategoryReverted, slowdownCategory(t, plateau{40, 60}, plateau{12, 90}, plateau{6, 60}))
	assert.Equal(t, CategoryReverted, slowdownCategory(t, plateau{40, 60}, plateau{15, 90}, plateau{8, 60}))
	assert.Equal(t, CategoryRegression, slowdownCategory(t, plateau{40, 60}, plateau{15, 90}, plateau{4, 60}))
}

func TestChangePoints_SpikeOfSixRunsIsNoShift(t *testing.T) {
	assert.Empty(t, notableShifts(t, plateau{40, 60}, plateau{6, 90}, plateau{40, 60}))
}

func TestChangePoints_ReturnFromAShortSpeedupIsNotARegression(t *testing.T) {
	assert.Equal(t, CategoryReverted, slowdownCategory(t, plateau{60, 90}, plateau{14, 55}, plateau{20, 90}))
}

func TestChangePoints_SpellMustHoldForOverHalfTheLevelWindowToBecomeTheLevel(t *testing.T) {
	assert.Equal(t, CategoryReverted, slowdownCategory(t, plateau{60, 90}, plateau{15, 55}, plateau{20, 90}),
		"15 of the 30 runs before the return were faster: the job is back where it was")
	assert.Equal(t, CategoryRegression, slowdownCategory(t, plateau{60, 90}, plateau{16, 55}, plateau{20, 90}),
		"16 of the 30 runs before the return were faster: that had become its level")
	assert.Equal(t, CategoryReverted, speedupCategory(t, plateau{40, 60}, plateau{15, 90}, plateau{40, 60}))
	assert.Equal(t, CategorySpeedup, speedupCategory(t, plateau{40, 60}, plateau{16, 90}, plateau{40, 60}))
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
	assert.Equal(t, CategoryReverted, speedupCategory(t, plateau{40, 60}, plateau{14, 90}, plateau{40, 60}))
}

func TestChangePoints_SpeedupThatWasLostIsNotASpeedup(t *testing.T) {
	assert.Equal(t, CategoryReverted, speedupCategory(t, plateau{60, 90}, plateau{14, 55}, plateau{20, 90}))
}

func TestChangePoints_SpeedupFromAPeakToBelowThePriorLevelIsASpeedup(t *testing.T) {
	assert.Equal(t, CategorySpeedup, speedupCategory(t, plateau{40, 54}, plateau{10, 165}, plateau{28, 16}))
}

func TestChangePoints_VolatileJobThatNeverCameBackFromASlowdownHasARegression(t *testing.T) {
	shifts := notableShifts(t, plateau{30, 13}, plateau{20, 98}, plateau{20, 128}, plateau{20, 91}, plateau{20, 120}, plateau{20, 90})

	require.GreaterOrEqual(t, len(shifts), 4, "the fixture must bounce enough to count as oscillating")
	assert.Equal(t, CategoryRegression, shifts[0].Category, "13s to 98s, and never under 90s again")
	for _, later := range categoriesOf(shifts[1:]) {
		assert.Equal(t, CategoryOscillating, later)
	}
}

func TestChangePoints_VolatileJobThatKeptASpeedupHasASpeedup(t *testing.T) {
	shifts := notableShifts(t, plateau{30, 128}, plateau{20, 40}, plateau{20, 25}, plateau{20, 45}, plateau{20, 22}, plateau{20, 44})

	require.GreaterOrEqual(t, len(shifts), 4, "the fixture must bounce enough to count as oscillating")
	assert.Equal(t, CategorySpeedup, shifts[0].Category, "128s to 40s, and never over 45s again")
	for _, later := range categoriesOf(shifts[1:]) {
		assert.Equal(t, CategoryOscillating, later)
	}
}

func TestChangePoints_JobBouncingBetweenTwoLevelsHasNoRegressionWhereverItEnds(t *testing.T) {
	shifts := notableShifts(t, plateau{20, 60}, plateau{20, 90}, plateau{20, 60}, plateau{20, 90}, plateau{20, 60}, plateau{20, 90})

	require.GreaterOrEqual(t, len(shifts), 4)
	for _, category := range categoriesOf(shifts) {
		assert.Equal(t, CategoryOscillating, category)
	}
}
