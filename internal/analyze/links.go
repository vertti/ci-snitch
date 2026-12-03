package analyze

import (
	"cmp"
	"math"
	"slices"
	"time"
)

// RunLink is a run, and the job when there is one, worth opening: one at the
// middle of the successful runs, a slow one at the 95th percentile, and the
// slowest. Took is that run's own time, which can differ from a typical time
// interpolated between two runs.
type RunLink struct {
	Label     string    `json:"label"`
	RunID     int64     `json:"run_id"`
	JobID     int64     `json:"job_id,omitempty"`
	Took      Duration  `json:"took"`
	CreatedAt time.Time `json:"created_at"`
}

type runSample struct {
	took     time.Duration
	run, job int64
	created  time.Time
}

// runLinks picks the typical, slow and slowest of the samples, the typical
// one at the upper middle. A page is linked once: as typical before slowest,
// and as slowest before slow.
func runLinks(samples []runSample) []RunLink {
	if len(samples) == 0 {
		return nil
	}
	slices.SortFunc(samples, func(a, b runSample) int {
		return cmp.Or(cmp.Compare(a.took, b.took), a.created.Compare(b.created), cmp.Compare(a.run, b.run), cmp.Compare(a.job, b.job))
	})
	type page struct{ run, job int64 }
	linked := make(map[page]bool)
	pick := func(label string, at int) *RunLink {
		s := samples[at]
		if linked[page{s.run, s.job}] {
			return nil
		}
		linked[page{s.run, s.job}] = true
		return &RunLink{Label: label, RunID: s.run, JobID: s.job, Took: Duration(s.took), CreatedAt: s.created}
	}
	last := len(samples) - 1
	typical := pick("typical", len(samples)/2)
	slowest := pick("slowest", last)
	slow := pick("slow", int(math.Ceil(0.95*float64(last))))
	var links []RunLink
	for _, l := range []*RunLink{typical, slow, slowest} {
		if l != nil {
			links = append(links, *l)
		}
	}
	return links
}
