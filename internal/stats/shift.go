package stats

import (
	"math"
	"slices"
)

// ChangePoint is a run at which the level of a series shifts.
type ChangePoint struct {
	Index     int    // the first run at the new level
	Direction string // "slowdown" or "speedup"
}

const (
	// shiftWindow is how many runs on either side of a run decide whether
	// the level shifts there.
	shiftWindow = 20
	// shiftCritical is the rank-sum z a shift must reach. Six distinct runs
	// wholly above the twenty before them give 3.65.
	shiftCritical = 3.5
)

// DetectShifts returns the runs at which the level of the series shifts.
// Each run is judged from at most shiftWindow runs before and after it, so
// runs further away do not move the result.
//
// A run qualifies when the rank-sum z of the two sides reaches
// shiftCritical. The rank sum says that the level moved, not by how much or
// exactly where: a steadily rising stretch gives every run the same z, and
// a second shift inside the window can cancel it at the very run where the
// first one starts. So of the qualifying runs within shiftWindow/2 of each
// other, the one whose split gains the most stands for the shift, and onset
// then dates it. minSegment is the fewest runs on either side.
func DetectShifts(data []float64, minSegment int) []ChangePoint {
	n := len(data)
	if n < 2*minSegment {
		return nil
	}
	z := make([]float64, n)
	gain := make([]float64, n)
	for i := minSegment; i <= n-minSegment; i++ {
		lo, hi := max(0, i-shiftWindow), min(n, i+shiftWindow)
		z[i] = rankSumZ(data[lo:hi], i-lo)
		gain[i] = splitGain(data[lo:i], data[i:hi]) + splitGain(data[i-minSegment:i], data[i:i+minSegment])
	}

	var points []ChangePoint
	for i := minSegment; i <= n-minSegment; i++ {
		if math.Abs(z[i]) < shiftCritical || !largestNearby(z, gain, i, minSegment) {
			continue
		}
		at := onset(data, i, minSegment, z[i] > 0)
		if len(points) > 0 && at-points[len(points)-1].Index < minSegment {
			continue
		}
		direction := "slowdown"
		if z[i] < 0 {
			direction = "speedup"
		}
		points = append(points, ChangePoint{Index: at, Direction: direction})
	}
	return points
}

// onset dates the shift that the qualifying run near stands for. Every split
// within shiftWindow/2 runs of it is fitted to the same stretch of runs, so
// the fits compare: the onset is the split that moves the level the same way
// and leaves those runs closest to the medians of their sides, with no run
// counting for more than outlierLimit.
func onset(data []float64, near, minSegment int, slowdown bool) int {
	n, reach := len(data), shiftWindow/2
	limit := outlierLimit(data[max(0, near-shiftWindow):near], data[near:min(n, near+shiftWindow)])
	if limit == 0 {
		return near
	}
	lo, hi := max(0, near-reach-minSegment), min(n, near+reach+minSegment)
	at, least := near, math.Inf(1)
	for split := max(minSegment, near-reach); split <= min(n-minSegment, near+reach); split++ {
		before, after := data[lo:split], data[split:hi]
		if rises := Median(after) > Median(before); rises != slowdown || Median(after) == Median(before) {
			continue
		}
		if cost := deviation(before, limit) + deviation(after, limit); cost < least {
			at, least = split, cost
		}
	}
	return at
}

// outlierLimit is the most one run may count for when a split is fitted:
// the step between the two sides, or three times their spread where that is
// larger. An extreme run then weighs like one run on the wrong side of the
// split, while a shift no bigger than the noise keeps all its evidence.
func outlierLimit(before, after []float64) float64 {
	levelBefore, levelAfter := Median(before), Median(after)
	residuals := make([]float64, 0, len(before)+len(after))
	for _, v := range before {
		residuals = append(residuals, math.Abs(v-levelBefore))
	}
	for _, v := range after {
		residuals = append(residuals, math.Abs(v-levelAfter))
	}
	// 1.4826 turns a median absolute deviation into a standard deviation.
	return max(math.Abs(levelAfter-levelBefore), 3*1.4826*Median(residuals))
}

// splitGain is how much closer the runs sit to the median of their own side
// than to the median of both sides together. It grows with the size of the
// shift and drops with every run on the wrong side of the split.
func splitGain(before, after []float64) float64 {
	unlimited := math.Inf(1)
	return deviation(slices.Concat(before, after), unlimited) - deviation(before, unlimited) - deviation(after, unlimited)
}

// deviation is how far the values sit from their median in total, no value
// counting for more than limit.
func deviation(values []float64, limit float64) float64 {
	median := Median(values)
	sum := 0.0
	for _, v := range values {
		sum += min(math.Abs(v-median), limit)
	}
	return sum
}

// largestNearby reports whether no qualifying run within shiftWindow/2 of i
// has a larger gain; of equal ones the earliest wins.
func largestNearby(z, gain []float64, i, minSegment int) bool {
	for j := max(minSegment, i-shiftWindow/2); j <= min(len(gain)-minSegment, i+shiftWindow/2); j++ {
		if math.Abs(z[j]) < shiftCritical {
			continue
		}
		if gain[j] > gain[i] || (gain[j] == gain[i] && j < i) {
			return false
		}
	}
	return true
}

// rankSumZ is how far the values after the first n1 sit above the first n1,
// as the z of their rank sum; negative when they sit below. The variance is
// corrected for ties: durations are whole seconds and repeat.
func rankSumZ(values []float64, n1 int) float64 {
	sum := 0.0
	for _, r := range averageRanks(values)[n1:] {
		sum += r
	}
	sorted := slices.Sorted(slices.Values(values))
	ties := 0.0
	for i := 0; i < len(sorted); {
		j := i
		for j < len(sorted) && sorted[j] == sorted[i] {
			j++
		}
		size := float64(j - i)
		ties += size*size*size - size
		i = j
	}
	n, n2 := float64(len(values)), float64(len(values)-n1)
	variance := float64(n1) * n2 / 12 * (n + 1 - ties/(n*(n-1)))
	if variance <= 0 {
		return 0
	}
	return (sum - n2*(n+1)/2) / math.Sqrt(variance)
}
