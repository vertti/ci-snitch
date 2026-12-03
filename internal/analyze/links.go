package analyze

import (
	"cmp"
	"math"
	"slices"
	"time"
)

// RunLink is a run, and the job when there is one, worth opening: the one
// that took the typical time, a slow one at the 95th percentile, and the
// slowest.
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

// runLinks picks the typical, slow and slowest of the samples, each once: a
// run that is both typical and slowest is typical, one that is both slow and
// slowest is slowest.
func runLinks(samples []runSample) []RunLink {
	if len(samples) == 0 {
		return nil
	}
	slices.SortFunc(samples, func(a, b runSample) int {
		return cmp.Or(cmp.Compare(a.took, b.took), a.created.Compare(b.created), cmp.Compare(a.run, b.run), cmp.Compare(a.job, b.job))
	})
	link := func(label string, at int) RunLink {
		s := samples[at]
		return RunLink{Label: label, RunID: s.run, JobID: s.job, Took: Duration(s.took), CreatedAt: s.created}
	}
	typical, slow, last := len(samples)/2, int(math.Ceil(0.95*float64(len(samples)-1))), len(samples)-1
	links := []RunLink{link("typical", typical)}
	if slow > typical && slow < last {
		links = append(links, link("slow", slow))
	}
	if last > typical {
		links = append(links, link("slowest", last))
	}
	return links
}
