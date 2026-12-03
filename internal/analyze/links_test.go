package analyze

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vertti/ci-snitch/internal/model"
)

func TestRunLinks_PickTheMedianThe95thPercentileAndTheSlowest(t *testing.T) {
	var samples []runSample
	for i := 21; i >= 1; i-- {
		samples = append(samples, runSample{took: time.Duration(i) * time.Minute, run: int64(i), job: int64(100 + i)})
	}

	links := runLinks(samples)

	require.Len(t, links, 3)
	assert.Equal(t, RunLink{Label: "typical", RunID: 11, JobID: 111, Took: Duration(11 * time.Minute)}, links[0])
	assert.Equal(t, int64(20), links[1].RunID)
	assert.Equal(t, "slow", links[1].Label)
	assert.Equal(t, int64(21), links[2].RunID)
	assert.Equal(t, "slowest", links[2].Label)
}

func TestRunLinks_ARunIsLinkedOnce(t *testing.T) {
	links := runLinks([]runSample{{took: time.Minute, run: 1}, {took: 2 * time.Minute, run: 2}})

	require.Len(t, links, 1)
	assert.Equal(t, RunLink{Label: "typical", RunID: 2, Took: Duration(2 * time.Minute)}, links[0])
}

func TestBuildWorkflowView_LinksItsTypicalRun(t *testing.T) {
	successful, all := showFixture()

	v := BuildWorkflowView(model.Workflow{ID: 1, Name: "CI"}, successful, all, overviewStart, overviewEnd, nil)

	require.NotEmpty(t, v.Links)
	assert.Equal(t, v.TypicalRun.RunID, v.Links[0].RunID)
	assert.Equal(t, int64(13), v.Links[len(v.Links)-1].RunID, "the 25-minute run is the slowest")
}

func TestBuildJobView_LinksTheShardThatEndedLast(t *testing.T) {
	successful, all := showFixture()
	for i := range successful {
		for k := range successful[i].Jobs {
			successful[i].Jobs[k].ID = successful[i].Run.ID*10 + int64(k)
		}
	}

	v := BuildJobView(model.Workflow{ID: 1, Name: "CI"}, "test", successful, all, overviewStart, overviewEnd, nil)

	require.NotEmpty(t, v.Links)
	slowest := v.Links[len(v.Links)-1]
	assert.Equal(t, RunLink{Label: "slowest", RunID: 13, JobID: 131, Took: Duration(20 * time.Minute), CreatedAt: overviewStart.AddDate(0, 0, 8)}, slowest,
		"test (1) ends after test (2)")
}

func TestBuildStepView_LinksExecutionsWithTheirJob(t *testing.T) {
	s := time.Second
	details := []model.RunDetail{checkoutRun(1, "success", 0, map[string]time.Duration{"build": 40 * s})}
	details[0].Run.ID, details[0].Jobs[0].ID = 7, 70

	v := BuildStepView("checkout", map[int64]string{1: "CI"}, details, details, overviewStart, overviewEnd, nil)

	require.Len(t, v.Links, 1)
	assert.Equal(t, int64(70), v.Links[0].JobID)
}

func TestRunLinks_ADestinationIsLinkedOnce(t *testing.T) {
	var oneJob, twoRuns []runSample
	for i := 1; i <= 21; i++ {
		oneJob = append(oneJob, runSample{took: time.Duration(i) * time.Second, run: 1, job: 101})
	}
	for i := 1; i <= 20; i++ {
		twoRuns = append(twoRuns, runSample{took: time.Duration(i) * time.Second, run: 1, job: 100})
	}
	twoRuns = append(twoRuns, runSample{took: 21 * time.Second, run: 2, job: 200}, runSample{took: 22 * time.Second, run: 2, job: 200})

	assert.Equal(t, []string{"typical"}, labels(runLinks(oneJob)))
	assert.Equal(t, []string{"typical", "slowest"}, labels(runLinks(twoRuns)))
}

func labels(links []RunLink) []string {
	var out []string
	for _, l := range links {
		out = append(out, l.Label)
	}
	return out
}

func TestBuildJobView_ShardsThatEndTogetherLinkTheSameOneInAnyOrder(t *testing.T) {
	rd := overviewRun(1, "success", 0, overviewJob{"build (a)", 0, 10 * time.Minute}, overviewJob{"build (b)", 0, 10 * time.Minute})
	rd.Run.ID, rd.Jobs[0].ID, rd.Jobs[1].ID = 1, 101, 102
	reversed := rd
	reversed.Jobs = []model.Job{rd.Jobs[1], rd.Jobs[0]}

	for _, d := range []model.RunDetail{rd, reversed} {
		details := []model.RunDetail{d}
		v := BuildJobView(model.Workflow{ID: 1, Name: "CI"}, "build", details, details, overviewStart, overviewEnd, nil)
		require.Len(t, v.Links, 1)
		assert.Equal(t, int64(102), v.Links[0].JobID)
	}
}
