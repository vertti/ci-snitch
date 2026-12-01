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

func TestDetectShifts_FindsAJumpOnTopOfASteadyDrift(t *testing.T) {
	for _, jumpAt := range []int{40, 120} {
		data := make([]float64, jumpAt+40)
		for i := range data {
			data[i] = float64(1000 + i)
			if i >= jumpAt {
				data[i] += 1000
			}
		}

		assert.Contains(t, DetectShifts(data, 5), ChangePoint{Index: jumpAt, Direction: "slowdown"},
			"every window of a rising series has the same rank sum; the jump must still stand out")
	}
}

func TestDetectShifts_OneRepeatedValueDoesNotHideOrMoveAJumpOnADrift(t *testing.T) {
	for _, c := range []struct{ jumpAt, repeatAt int }{{140, 116}, {120, 96}, {120, 121}, {60, 58}} {
		data := make([]float64, 160)
		for i := range data {
			data[i] = float64(1000 + i)
			if i >= c.jumpAt {
				data[i] += 1000
			}
		}
		data[c.repeatAt] = data[c.repeatAt-1]

		assert.Contains(t, DetectShifts(data, 5), ChangePoint{Index: c.jumpAt, Direction: "slowdown"},
			"jump at %d, run %d repeats the one before it", c.jumpAt, c.repeatAt)
	}
}

func TestDetectShifts_DatesTwoShiftsFourteenRunsApart(t *testing.T) {
	levels := func(first, second, third float64) []float64 {
		return slices.Concat(slices.Repeat([]float64{first}, 40), slices.Repeat([]float64{second}, 14), slices.Repeat([]float64{third}, 40))
	}

	assert.Equal(t, []ChangePoint{{Index: 40, Direction: "speedup"}, {Index: 54, Direction: "slowdown"}}, DetectShifts(levels(100, 50, 200), 5),
		"at run 40 the 20 runs after hold both later levels and the rank sum cancels")
	assert.Equal(t, []ChangePoint{{Index: 40, Direction: "slowdown"}, {Index: 54, Direction: "speedup"}}, DetectShifts(levels(100, 1000, 200), 5))
}

func TestDetectShifts_LargerShiftNearbyDoesNotTakeOverAShiftThatIsDatedRight(t *testing.T) {
	runsAt := func(n int, level float64) []float64 { return slices.Repeat([]float64{level}, n) }

	assert.Equal(t, []ChangePoint{{Index: 40, Direction: "speedup"}, {Index: 56, Direction: "slowdown"}},
		DetectShifts(slices.Concat(runsAt(40, 100), runsAt(16, 80), runsAt(40, 200)), 5))
	assert.Equal(t, []ChangePoint{{Index: 6, Direction: "slowdown"}},
		DetectShifts(slices.Concat(runsAt(6, 100), runsAt(8, 1000), runsAt(40, 200)), 5), "the series ends at twice where it began")
}

func TestDetectShifts_ExtremeRunBesideAShiftDoesNotMoveItsDate(t *testing.T) {
	for _, at := range []int{36, 37, 38, 42, 43, 44} {
		data := slices.Concat(slices.Repeat([]float64{100}, 40), slices.Repeat([]float64{200}, 40))
		data[at] = 2000

		assert.Equal(t, []ChangePoint{{Index: 40, Direction: "slowdown"}}, DetectShifts(data, 5), "extreme run at %d", at)
	}
}

func TestDetectShifts_DatesTwoShiftsFifteenRunsApart(t *testing.T) {
	runsAt := func(n int, level float64) []float64 { return slices.Repeat([]float64{level}, n) }

	assert.Equal(t, []ChangePoint{{Index: 40, Direction: "speedup"}, {Index: 55, Direction: "slowdown"}},
		DetectShifts(slices.Concat(runsAt(40, 100), runsAt(15, 50), runsAt(40, 200)), 5),
		"run 38 qualifies and its five-run window already sees the drop")
	assert.Equal(t, []ChangePoint{{Index: 40, Direction: "slowdown"}, {Index: 55, Direction: "speedup"}},
		DetectShifts(slices.Concat(runsAt(40, 100), runsAt(15, 1000), runsAt(40, 200)), 5))
}

func TestDetectShifts_LowRunBeforeASpeedupDoesNotMoveItsDate(t *testing.T) {
	for _, at := range []int{35, 36, 37, 38, 42, 43} {
		data := slices.Concat(slices.Repeat([]float64{200}, 40), slices.Repeat([]float64{100}, 40))
		data[at] = 50

		assert.Equal(t, []ChangePoint{{Index: 40, Direction: "speedup"}}, DetectShifts(data, 5), "low run at %d", at)
	}
}

func TestDetectShifts_ExtremeRunWithinTwoRunsOfAShiftDoesNotMoveItsDate(t *testing.T) {
	runsAt := func(n int, level float64) []float64 { return slices.Repeat([]float64{level}, n) }
	for name, c := range map[string]struct {
		data []float64
		want ChangePoint
	}{
		"extreme run two before, a second of jitter between": {slices.Concat(runsAt(38, 100), []float64{2000, 101}, runsAt(40, 200)), ChangePoint{40, "slowdown"}},
		"low run right after a slowdown":                     {slices.Concat(runsAt(40, 100), []float64{200, 50}, runsAt(38, 200)), ChangePoint{40, "slowdown"}},
		"extreme run right after a speedup":                  {slices.Concat(runsAt(40, 200), []float64{100, 1000}, runsAt(38, 100)), ChangePoint{40, "speedup"}},
	} {
		assert.Equal(t, []ChangePoint{c.want}, DetectShifts(c.data, 5), name)
	}
}

func TestDetectShifts_FindsAShiftInValuesThatRepeat(t *testing.T) {
	assert.Equal(t, []ChangePoint{{Index: 8, Direction: "slowdown"}},
		DetectShifts(slices.Concat(slices.Repeat([]float64{100}, 8), slices.Repeat([]float64{200}, 8)), 5))

	cached := slices.Concat(slices.Repeat([]float64{60}, 40), slices.Repeat([]float64{60, 60, 180, 180, 180}, 40))
	found := DetectShifts(cached, 5)
	require.Len(t, found, 1, "40 runs at 60s, then two in five at 60s and three in five at 180s")
	assert.Equal(t, "slowdown", found[0].Direction)
	assert.InDelta(t, 41, found[0].Index, 1)

	faster := slices.Concat(slices.Repeat([]float64{180}, 40), slices.Repeat([]float64{180, 180, 60, 60, 60}, 16))
	found = DetectShifts(faster, 5)
	require.Len(t, found, 1)
	assert.Equal(t, "speedup", found[0].Direction)
}
