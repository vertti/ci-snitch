package analyze

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/vertti/ci-snitch/internal/model"
	"github.com/vertti/ci-snitch/internal/stats"
)

// PushWait is how long a pull-request push waits for its runs: from the
// creation of the first to the end of the last.
type PushWait struct {
	Pushes int      `json:"pushes"`
	P50    Duration `json:"p50"`
	P90    Duration `json:"p90"`
	// Last lists the workflows that ended last, the most frequent first.
	Last []PushWaitLast `json:"last"`

	pushes []lastPush
}

// lastPush is a push as the workflow that ended it last ran it: when each
// of that workflow's runs ended, and when the next workflow to end did; zero
// for a push of one workflow.
type lastPush struct {
	workflowID int64
	runs       []runEnd
	next       time.Time
}

type runEnd struct {
	run int64
	at  time.Time
}

// PushWaitLast is a workflow that was the last to end on some pushes.
type PushWaitLast struct {
	Workflow    string  `json:"workflow"`
	Pushes      int     `json:"pushes"`
	PctOfPushes float64 `json:"pct_of_pushes"`
	// Lead is the median time it ended after the next workflow of the push.
	Lead       Duration `json:"lead"`
	workflowID int64
}

// burstWindow is how long after a commit's first run a run still belongs to
// the push. Later runs of the commit are re-triggers: a label, a reopened
// pull request.
const burstWindow = 120 * time.Second

// pushWait measures the pushes off the default branch that ran to the end. A
// push with a cancelled run was superseded, so nobody waited for it, and one
// with a run that never got a job did not run: a fork's pull request waiting
// for approval. A push that started before the window is left out; the runs
// read before the window show which ones did.
// ponytail: a branch force-pushed back to a commit it held before counts as a
// re-trigger of that commit, and a run that failed to hydrate cannot veto its
// push.
func pushWait(ac *AnalysisContext) *PushWait {
	if ac.DefaultBranch == "" {
		return nil
	}
	type commit struct{ sha, branch string }
	var order []commit
	runsOf := make(map[commit][]*model.RunDetail)
	all := slices.Concat(ac.Lead.AllDetails, ac.AllDetails)
	for i := range all {
		run := &all[i].Run
		if !startsAPush(run, ac.DefaultBranch) {
			continue
		}
		key := commit{run.HeadSHA, run.HeadBranch}
		if runsOf[key] == nil {
			order = append(order, key)
		}
		runsOf[key] = append(runsOf[key], &all[i])
	}

	var waits []float64
	last := make(map[int64]int)
	leads := make(map[int64][]float64)
	var lastPushes []lastPush
	for _, key := range order {
		ends, pushed, ok := firstBurst(runsOf[key])
		if !ok || pushed.Before(ac.Lead.Since) {
			continue
		}
		waits = append(waits, ends[0].at.Sub(pushed).Seconds())
		last[ends[0].workflow]++
		push := lastPush{workflowID: ends[0].workflow, runs: ends[0].runs}
		if len(ends) > 1 {
			push.next = ends[1].at
			leads[ends[0].workflow] = append(leads[ends[0].workflow], ends[0].at.Sub(ends[1].at).Seconds())
		}
		lastPushes = append(lastPushes, push)
	}
	if len(waits) == 0 {
		return nil
	}

	wait := &PushWait{
		Pushes: len(waits), pushes: lastPushes,
		P50: Duration(stats.Percentile(waits, 50) * float64(time.Second)),
		P90: Duration(stats.Percentile(waits, 90) * float64(time.Second)),
	}
	ids := slices.Sorted(maps.Keys(last))
	slices.SortStableFunc(ids, func(a, b int64) int {
		return cmp.Or(cmp.Compare(last[b], last[a]), cmp.Compare(ac.WorkflowName(a), ac.WorkflowName(b)))
	})
	for _, id := range ids {
		wait.Last = append(wait.Last, PushWaitLast{
			Workflow: ac.WorkflowName(id), Pushes: last[id], PctOfPushes: float64(last[id]) / float64(len(waits)) * 100,
			Lead:       Duration(stats.Median(leads[id]) * float64(time.Second)),
			workflowID: id,
		})
	}
	return wait
}

// startsAPush reports whether a run can be part of a pull-request push: a
// first attempt that ran, for a pull request or a push to a branch other than
// the default one. Scheduled and comment-triggered runs carry the default
// branch's commit and are left out by their event.
func startsAPush(run *model.WorkflowRun, defaultBranch string) bool {
	switch run.Event {
	case "pull_request", "pull_request_target", "push":
		return run.HeadBranch != defaultBranch && run.RunAttempt <= 1 && run.Conclusion != conclusionSkipped
	}
	return false
}

type workflowEnd struct {
	workflow int64
	at       time.Time
	runs     []runEnd
}

// firstBurst returns when each workflow of a commit's push ended, the last
// first, and when the push's first run was created. ok is false for a push
// that did not run to the end.
func firstBurst(runs []*model.RunDetail) (ends []workflowEnd, pushed time.Time, ok bool) {
	pushed = slices.MinFunc(runs, func(a, b *model.RunDetail) int { return a.Run.CreatedAt.Compare(b.Run.CreatedAt) }).Run.CreatedAt
	endOf := make(map[int64]time.Time)
	runsOf := make(map[int64][]runEnd)
	for _, d := range runs {
		run := &d.Run
		if run.CreatedAt.Sub(pushed) > burstWindow {
			continue
		}
		if run.Conclusion == conclusionCancelled || len(d.Jobs) == 0 || d.Truncated {
			return nil, pushed, false
		}
		end := lastJobEnd(d.Jobs)
		if end.IsZero() {
			return nil, pushed, false
		}
		if end.After(endOf[run.WorkflowID]) {
			endOf[run.WorkflowID] = end
		}
		runsOf[run.WorkflowID] = append(runsOf[run.WorkflowID], runEnd{run.ID, end})
	}
	for id, at := range endOf {
		ends = append(ends, workflowEnd{id, at, runsOf[id]})
	}
	if len(ends) == 0 {
		return nil, pushed, false
	}
	slices.SortFunc(ends, func(a, b workflowEnd) int {
		return cmp.Or(b.at.Compare(a.at), cmp.Compare(a.workflow, b.workflow))
	})
	return ends, pushed, true
}

// lastJobEnd is when the last of the jobs completed, or zero when none has a
// completion time. A run's UpdatedAt moves on later events and is no end.
func lastJobEnd(jobs []model.Job) time.Time {
	var end time.Time
	for i := range jobs {
		if jobs[i].CompletedAt.After(end) {
			end = jobs[i].CompletedAt
		}
	}
	return end
}
