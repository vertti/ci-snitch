package stats

import (
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// level returns n values scattered a few percent around mean, the same on every run.
func level(rng *rand.Rand, n int, mean float64) []float64 {
	values := make([]float64, n)
	for i := range values {
		values[i] = mean * (0.97 + 0.06*rng.Float64())
	}
	return values
}

func testRNG() *rand.Rand {
	//nolint:gosec // fixed seed for reproducible fixtures, not crypto
	return rand.New(rand.NewPCG(1, 2))
}

func TestDetectShifts_FindsAStepUpAtTheRunWhereItStarts(t *testing.T) {
	rng := testRNG()
	data := slices.Concat(level(rng, 40, 100), level(rng, 40, 150))

	assert.Equal(t, []ChangePoint{{Index: 40, Direction: "slowdown"}}, DetectShifts(data, 5))
}

func TestDetectShifts_FindsAStepDown(t *testing.T) {
	rng := testRNG()
	data := slices.Concat(level(rng, 40, 150), level(rng, 40, 100))

	assert.Equal(t, []ChangePoint{{Index: 40, Direction: "speedup"}}, DetectShifts(data, 5))
}

func TestDetectShifts_FindsTwoShifts(t *testing.T) {
	rng := testRNG()
	data := slices.Concat(level(rng, 40, 100), level(rng, 30, 150), level(rng, 40, 100))

	assert.Equal(t, []ChangePoint{{Index: 40, Direction: "slowdown"}, {Index: 70, Direction: "speedup"}}, DetectShifts(data, 5))
}

func TestDetectShifts_NothingInASteadySeries(t *testing.T) {
	assert.Empty(t, DetectShifts(level(testRNG(), 200, 100), 5))
}

func TestDetectShifts_NothingInIdenticalValues(t *testing.T) {
	assert.Empty(t, DetectShifts(slices.Repeat([]float64{100}, 50), 5))
}

func TestDetectShifts_NothingInTooFewRuns(t *testing.T) {
	assert.Empty(t, DetectShifts([]float64{1, 2, 300}, 5))
}

func TestDetectShifts_IsolatedExtremeRunsAreNotAShift(t *testing.T) {
	data := level(testRNG(), 80, 100)
	data[30], data[41], data[55] = 900, 1200, 5

	assert.Empty(t, DetectShifts(data, 5))
}

func TestDetectShifts_AShiftShowsOnceSixRunsFollowIt(t *testing.T) {
	rng := testRNG()
	steady := level(rng, 20, 100)

	assert.Empty(t, DetectShifts(slices.Concat(steady, level(rng, 5, 150)), 5))
	assert.Equal(t, []ChangePoint{{Index: 20, Direction: "slowdown"}}, DetectShifts(slices.Concat(steady, level(rng, 6, 150)), 5))
}

func TestDetectShifts_RunsBeforeTheSeriesDoNotMoveItsLaterShifts(t *testing.T) {
	rng := testRNG()
	series := slices.Concat(level(rng, 45, 100), level(rng, 35, 140), level(rng, 50, 90))
	alone := DetectShifts(series, 5)
	require.Len(t, alone, 2)

	for name, earlier := range map[string][]float64{
		"a few runs":            level(rng, 7, 100),
		"a long steady history": level(rng, 300, 100),
		"another level":         level(rng, 60, 400),
		"a noisy history":       slices.Concat(level(rng, 20, 30), level(rng, 20, 300), level(rng, 20, 60)),
	} {
		var later []ChangePoint
		for _, cp := range DetectShifts(slices.Concat(earlier, series), 5) {
			if cp.Index >= len(earlier)+shiftWindow+shiftWindow/2 {
				later = append(later, ChangePoint{Index: cp.Index - len(earlier), Direction: cp.Direction})
			}
		}
		assert.Equal(t, alone, later, name)
	}
}
