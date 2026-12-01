package stats

import "math"

// ChangePoint is a run at which the level of a series shifts.
type ChangePoint struct {
	Index     int    // the first run at the new level
	Direction string // "slowdown" or "speedup"
}

const (
	// shiftWindow is how many runs on either side of a run decide whether
	// the level shifts there.
	shiftWindow = 20
	// shiftCritical is the rank-sum z a shift must reach. Six runs wholly
	// above the twenty before them give 3.65.
	shiftCritical = 3.5
)

// DetectShifts returns the runs at which the level of the series shifts.
// Each run is judged from at most shiftWindow runs before and after it, so
// runs further away do not move the result: a shift is where the rank-sum z
// of the two sides reaches shiftCritical and is the largest within
// shiftWindow/2 runs. minSegment is the fewest runs on either side.
//
// ponytail: a level that lasts under shiftWindow runs and then goes back is
// dated up to shiftWindow minus its length runs early, because z is the same
// over that stretch. A second, shorter window would date it.
func DetectShifts(data []float64, minSegment int) []ChangePoint {
	n := len(data)
	if n < 2*minSegment {
		return nil
	}
	z := make([]float64, n)
	for i := minSegment; i <= n-minSegment; i++ {
		z[i] = rankSumZ(data[max(0, i-shiftWindow):min(n, i+shiftWindow)], i-max(0, i-shiftWindow))
	}

	var points []ChangePoint
	for i := minSegment; i <= n-minSegment; i++ {
		if math.Abs(z[i]) < shiftCritical || !largestNearby(z, i, minSegment) {
			continue
		}
		direction := "slowdown"
		if z[i] < 0 {
			direction = "speedup"
		}
		points = append(points, ChangePoint{Index: i, Direction: direction})
	}
	return points
}

// rankSumZ is how far the values after the first n1 sit above the first n1,
// as the z of their rank sum; negative when they sit below.
func rankSumZ(values []float64, n1 int) float64 {
	sum := 0.0
	for _, r := range averageRanks(values)[n1:] {
		sum += r
	}
	n, n2 := float64(len(values)), float64(len(values)-n1)
	return (sum - n2*(n+1)/2) / math.Sqrt(float64(n1)*n2*(n+1)/12)
}

// largestNearby reports whether no run within shiftWindow/2 of i has a larger
// |z|. Of equal ones the earliest wins.
func largestNearby(z []float64, i, minSegment int) bool {
	for j := max(minSegment, i-shiftWindow/2); j <= min(len(z)-minSegment, i+shiftWindow/2); j++ {
		if math.Abs(z[j]) > math.Abs(z[i]) || (math.Abs(z[j]) == math.Abs(z[i]) && j < i) {
			return false
		}
	}
	return true
}
