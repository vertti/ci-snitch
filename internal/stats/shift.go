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
// runs further away do not move the result. A run qualifies when the
// rank-sum z of the two sides reaches shiftCritical. The rank sum says that
// the level moved, not by how much, and a steadily rising stretch gives
// every run the same z; so of the qualifying runs within shiftWindow/2 of
// each other the shift is the one where splitting gains the most, over the
// shiftWindow runs either side plus the minSegment runs either side. The
// wide split sizes the shift. The narrow one dates a level that ends within
// shiftWindow runs: every wide window that holds the whole level scores the
// same. A second shift inside the window can cancel the rank sum at the run
// where the first starts, so the shift is then dated at the best split
// within shiftWindow/2 runs of the qualifying one, qualifying or not.
// minSegment is also the fewest runs on either side.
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
		at := i
		for j := max(minSegment, i-shiftWindow/2); j <= min(n-minSegment, i+shiftWindow/2); j++ {
			if gain[j] > gain[at] {
				at = j
			}
		}
		if len(points) > 0 && at-points[len(points)-1].Index < minSegment {
			continue
		}
		before, after := Median(data[at-minSegment:at]), Median(data[at:at+minSegment])
		direction := "slowdown"
		if after < before || (after == before && z[at] < 0) {
			direction = "speedup"
		}
		points = append(points, ChangePoint{Index: at, Direction: direction})
	}
	return points
}

// splitGain is how much closer the runs sit to the median of their own side
// than to the median of both sides together. It grows with the size of the
// shift, drops with every run on the wrong side of the split, and one
// extreme run adds about the same to both terms.
func splitGain(before, after []float64) float64 {
	return absDeviation(slices.Concat(before, after)) - absDeviation(before) - absDeviation(after)
}

func absDeviation(values []float64) float64 {
	median := Median(values)
	sum := 0.0
	for _, v := range values {
		sum += math.Abs(v - median)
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
