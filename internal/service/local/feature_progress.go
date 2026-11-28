package local

// What `feature wait` polls (plan section 3.5).

import (
	"context"
	"fmt"
	"slices"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// Progress says where the current flow of a run is. While there is something
// to wait for it runs no bd. Once there is not, it brings the run up to date,
// so that the run state and the next beads of the answer are current.
func (s *localFeatureService) Progress(ctx context.Context, target service.BeadsTarget,
	id string) (*service.FeatureProgress, error) {
	if err := s.available(ctx); err != nil {
		return nil, err
	}
	var out *service.FeatureProgress
	err := s.withRun(target, id, func(run *featurerun.Run) error {
		if !run.State.Terminal() && s.adoptFlows(run) {
			if err := s.runs.Put(run); err != nil {
				return err
			}
		}
		out = &service.FeatureProgress{Project: run.Project, BeadsDir: run.BeadsDir,
			Outcome: featurerun.WaitIdle, Waiting: []featurerun.Question{}}
		s.currentFlow(run, out)
		if out.Outcome == featurerun.WaitIdle || out.Outcome == featurerun.WaitFlowFailed {
			// Best effort: the sweep has stored a state that is at most one
			// round of it old.
			if view, err := s.sync(context.WithoutCancel(ctx), run); err == nil && view != nil &&
				!run.State.Terminal() {
				out.Next = &view.Next
			}
		}
		out.Run = run.Info()
		return nil
	})
	return out, err
}

// currentFlow fills in the flow that counts and what it means: the live one;
// else one whose end is not written; else the one that worked last. When an
// end was written does not count: an old flow's end is written again when,
// say, its queue is removed.
func (s *localFeatureService) currentFlow(run *featurerun.Run, out *service.FeatureProgress) {
	var live, unwritten *flow.Flow
	for _, f := range s.runFlows(run) {
		switch {
		case s.flowLive(f):
			live = &f
		case !s.flowSettled(run, f):
			unwritten = &f
		}
	}
	switch {
	case live != nil:
		info := s.flowInfo(run, *live)
		out.Flow, out.Outcome = &info, featurerun.WaitPending
		out.Waiting = s.questions(*live)
		if len(out.Waiting) > 0 {
			out.Outcome = featurerun.WaitWaitingHuman
		}
	case unwritten != nil:
		info := s.flowInfo(run, *unwritten)
		out.Flow, out.Outcome = &info, featurerun.WaitPending
		out.Reason = fmt.Sprintf("flow %s has ended; what that means for its beads is not written yet%s",
			unwritten.ID, s.unsettledNote(unwritten.ID))
	default:
		s.lastFlow(run, out)
	}
}

// lastFlow fills in the outcome of a run that has nothing to wait for: that
// of the flow that worked last, also when its record is gone (`flow remove`).
// Only an ended run can have a flow of which nothing is left; the one before
// it counts then.
func (s *localFeatureService) lastFlow(run *featurerun.Run, out *service.FeatureProgress) {
	ids := slices.Clone(run.Flows)
	slices.Reverse(ids)
	for _, id := range append([]string{run.LastWorker()}, ids...) {
		written := run.FlowResults[id]
		var record *flow.Flow
		if s.flows != nil {
			if f, err := s.flows.Get(id); err == nil {
				record = &f
			}
		}
		var info featurerun.FlowInfo
		switch {
		case record != nil:
			info = s.flowInfo(run, *record)
		case written != nil:
			info = written.Flow
		default:
			continue
		}
		out.Flow = &info
		switch {
		case record != nil && run.State.Terminal():
			if record.State != flow.StateAccepted {
				out.Outcome = featurerun.WaitFlowFailed
			}
			out.Reason = fmt.Sprintf("feature run %s is %s", run.ID, run.State)
		case written != nil && written.Outcome != featurerun.FlowMarked:
			out.Outcome, out.Reason = featurerun.WaitFlowFailed, fmt.Sprintf("flow %s %s", id, written.Reason)
		}
		return
	}
}

// questions are the tasks of a flow that wait for an answer.
func (s *localFeatureService) questions(f flow.Flow) []featurerun.Question {
	out := []featurerun.Question{}
	if s.queue == nil {
		return out
	}
	tasks, err := s.queue.List(f.QueueID, []queue.State{queue.StateWaitingHuman})
	if err != nil {
		return out // the queue of a pending flow does not exist yet
	}
	for _, t := range tasks {
		out = append(out, featurerun.Question{TaskID: t.ID, Title: t.Title, Question: t.Question})
	}
	return out
}
