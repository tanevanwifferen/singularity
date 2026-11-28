package local

// `queue retry` and feature runs. A retried task puts an agent back into its
// work directory, and the flow it belongs to does not learn of it. In a run's
// worktree that can break "one live flow per run" and let one flow's commit
// step commit, or take credit for, another flow's work.

import (
	"slices"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// retryTask runs retry, which puts the task taskID back in line, unless a
// feature run is in the way. Of the tasks of a run's flow only the commit step
// of the flow that worked last can be retried, under the run's lock, so that
// no flow starts beside it. Any other task must not come alive in the worktree
// of a run.
func (s *localFeatureService) retryTask(taskID string, retry func() error) error {
	if s == nil || s.queue == nil {
		return retry()
	}
	task, err := s.queue.Get(taskID)
	if err != nil {
		return retry() // an unknown task is retry's to report
	}
	f, ok := s.runFlowOf(task)
	if !ok {
		if err := refuseRunDir(s.runs, task.WorkDir); err != nil {
			return err
		}
		return retry()
	}
	return s.withRun(service.BeadsTarget{}, f.RunID, func(run *featurerun.Run) error {
		if err := s.retryable(run, f, taskID); err != nil {
			return err
		}
		return retry()
	})
}

// runFlowOf is the flow that the task is a step of, when that is a flow on the
// record of a feature run.
func (s *localFeatureService) runFlowOf(task queue.Task) (flow.Flow, bool) {
	if s.flows == nil {
		return flow.Flow{}, false
	}
	all, err := s.flows.List(nil)
	if err != nil {
		return flow.Flow{}, false // the work dir still guards a live run
	}
	for _, f := range all {
		if f.RunID == "" || f.QueueID != task.QueueID {
			continue
		}
		run, ok := s.runs.Get(f.RunID)
		if !ok || run.BeadsDir != f.BeadsDir || !run.Holds(f.WorkDir) {
			continue
		}
		if !slices.Contains(run.Flows, f.ID) && f.CreatedAt.Before(run.CreatedAt) {
			continue // of an older run that had the same ID
		}
		return f, true
	}
	return flow.Flow{}, false
}

// retryable refuses to retry the task of the run's flow known. The run's
// lock is held.
func (s *localFeatureService) retryable(run *featurerun.Run, known flow.Flow, taskID string) error {
	flowID := known.ID
	if err := s.working(run, len(known.BeadIDs) == 0); err != nil {
		return err
	}
	if err := s.busy(run, flowID); err != nil {
		return err
	}
	if last := run.LastWorker(); last != flowID {
		return conflictf("no task of flow %s can be retried: flow %s of feature run %s has worked since, and what "+
			"is in the tree and on the branch is not the work of %s alone. Put the beads of %s that are not done in "+
			"a new flow (singl feature flow --run %s)", flowID, last, run.ID, flowID, flowID, run.ID)
	}
	f, err := s.flows.Get(flowID)
	if err != nil {
		return mapFlowErr(err)
	}
	if f.State != flow.StateAccepted || f.CommitTaskID != taskID {
		return conflictf("task %s is a step of flow %s of feature run %s, and only the commit step of an accepted "+
			"flow can be retried like this: the flow would not learn of any other. Use singl flow retry-step --id %s "+
			"--task %s, or singl flow continue --id %s", taskID, flowID, run.ID, flowID, taskID, flowID)
	}
	return nil
}

// removeQueue runs remove, which forgets the queue queueID, unless a flow of
// a live feature run has its tasks there and its end is not written yet: the
// end is read from those tasks, and without them it reads as "gone", so the
// beads would be failed although their commit may be on the branch. The
// check and the removal happen under the run's lock, so that no flow of the
// run goes on in between.
func (s *localFeatureService) removeQueue(queueID string, remove func() error) error {
	if s == nil || s.flows == nil || s.queue == nil {
		return remove()
	}
	f, ok := s.runFlowOf(queue.Task{QueueID: queueID})
	if !ok {
		return remove()
	}
	return s.withRun(service.BeadsTarget{}, f.RunID, func(run *featurerun.Run) error {
		if run.State.Terminal() {
			return remove()
		}
		for _, other := range s.runFlows(run) {
			if other.QueueID == queueID && !s.flowSettled(run, other) {
				return conflictf("queue %s has the tasks of flow %s of feature run %s, which has not ended or "+
					"whose end is not written yet%s; wait for it (singl feature wait --run %s)",
					queueID, other.ID, run.ID, s.unsettledNote(other.ID), run.ID)
			}
		}
		return remove()
	})
}
