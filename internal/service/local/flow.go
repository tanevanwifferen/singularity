package local

import (
	"context"
	"errors"
	"fmt"

	"gitlab.com/tanevanwifferen1/singularity/internal/engine"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// localFlowService implements service.FlowService over the daemon's
// *flow.Manager.
//
// The manager may be nil, the same way localQueueService's may: a daemon
// that could not open its flow state directory still serves every other
// capability, and every method here answers ErrUnavailable rather than
// panicking. That is what lets the daemon degrade instead of refusing to
// start.
//
// The engine is held only to fill in a tree step's AgentState. The flow
// manager cannot: it reaches the queue through its narrow TaskQueue
// interface, which exposes tasks and not agents, so it knows a step's agent
// ID and nothing more. This layer already owns an engine, so the join
// happens here — exactly where flow/tree.go's comment says it should.
type localFlowService struct {
	mgr   *flow.Manager
	eng   *engine.Engine
	beads *localBeadsService
	// queue is read to see whether a flow's commit step has finished.
	queue *queue.Manager
	// runs are the feature runs, whose worktrees take no plain flow, and
	// feature is what keeps their own flows in step with them.
	runs    *featurerun.Registry
	feature *localFeatureService
}

// Start validates a request and records a new flow.
func (s *localFlowService) Start(ctx context.Context, req service.FlowStartRequest) (*service.Flow, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if s.mgr == nil {
		return nil, service.ErrUnavailable
	}
	if err := refuseRunDir(s.runs, req.WorkDir); err != nil {
		return nil, err
	}
	if req.BeadID != "" {
		return s.startFromBead(ctx, req)
	}
	f, err := s.mgr.Start(req)
	if err != nil {
		return nil, mapFlowErr(err)
	}
	return &f, nil
}

// Continue extends a non-accepted flow by more rounds against the same goal.
func (s *localFlowService) Continue(ctx context.Context, flowID string, extraRounds int) (*service.Flow, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if s.mgr == nil {
		return nil, service.ErrUnavailable
	}
	return s.revive(ctx, flowID, func() (service.Flow, error) { return s.mgr.Continue(flowID, extraRounds) })
}

// revive runs op, which may set an ended flow going again. A flow of a
// feature run goes through the run, which takes its beads back into the flow.
// Any other flow must not come alive in the worktree of a run.
func (s *localFlowService) revive(ctx context.Context, flowID string, op func() (service.Flow, error)) (*service.Flow, error) {
	known, err := s.mgr.Get(flowID)
	if err == nil && known.RunID != "" {
		return s.feature.reviveRunFlow(ctx, known, op)
	}
	if err == nil {
		if err := refuseRunDir(s.runs, known.WorkDir); err != nil {
			return nil, err
		}
	}
	// An unknown flow is op's to report.
	f, err := op()
	if err != nil {
		return nil, mapFlowErr(err)
	}
	return &f, nil
}

// List returns flows, optionally filtered by state.
func (s *localFlowService) List(ctx context.Context, states []service.FlowState) ([]service.Flow, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if s.mgr == nil {
		return nil, service.ErrUnavailable
	}
	flows, err := s.mgr.List(states)
	if err != nil {
		return nil, mapFlowErr(err)
	}
	return flows, nil
}

// Get returns one flow by ID.
func (s *localFlowService) Get(ctx context.Context, flowID string) (*service.Flow, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if s.mgr == nil {
		return nil, service.ErrUnavailable
	}
	f, err := s.mgr.Get(flowID)
	if err != nil {
		return nil, mapFlowErr(err)
	}
	return &f, nil
}

// Tree returns the flow's node list, with each step's agent state filled in
// from the engine.
func (s *localFlowService) Tree(ctx context.Context, flowID string) (*service.FlowTree, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if s.mgr == nil {
		return nil, service.ErrUnavailable
	}
	t, err := s.mgr.Tree(flowID)
	if err != nil {
		return nil, mapFlowErr(err)
	}
	s.fillAgentStates(&t)
	return &t, nil
}

// Cancel marks the flow cancelled and stops the tasks it created.
func (s *localFlowService) Cancel(ctx context.Context, flowID string) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	if s.mgr == nil {
		return service.ErrUnavailable
	}
	return mapFlowErr(s.mgr.Cancel(flowID))
}

// Remove deletes a terminal flow's record and its verdict directory.
func (s *localFlowService) Remove(ctx context.Context, flowID string) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	if s.mgr == nil {
		return service.ErrUnavailable
	}
	if err := s.beadSettled(flowID); err != nil {
		return err
	}
	return mapFlowErr(s.mgr.Remove(flowID))
}

// beadSettled refuses to forget an accepted flow whose bead still waits for
// the commit step: the flow's record is what the bead lifecycle works from,
// so removing it now would leave the bead in_progress for good.
func (s *localFlowService) beadSettled(flowID string) error {
	f, err := s.mgr.Get(flowID)
	if err == nil && f.RunID != "" {
		return s.feature.removable(f)
	}
	if s.queue == nil {
		return nil
	}
	if err != nil || f.BeadID == "" || f.State != flow.StateAccepted || f.CommitTaskID == "" {
		return nil // Remove reports an unknown flow itself
	}
	commit, err := s.queue.Get(f.CommitTaskID)
	if err != nil || commit.State.Terminal() {
		return nil
	}
	return errFromSentinel{sentinel: service.ErrConflict, original: fmt.Errorf(
		"flow %s: bead %s is closed once its commit task %s finishes, and it is still %s; wait for it (singl queue wait --queue %s)",
		flowID, f.BeadID, commit.ID, commit.State, f.QueueID)}
}

// RetryStep re-runs one step of the flow's tree, including one already done.
func (s *localFlowService) RetryStep(ctx context.Context, flowID, taskID string) (*service.Flow, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if s.mgr == nil {
		return nil, service.ErrUnavailable
	}
	return s.revive(ctx, flowID, func() (service.Flow, error) { return s.mgr.RetryStep(flowID, taskID) })
}

// fillAgentStates annotates every step node that names an agent with that
// agent's engine state. An agent the engine has since forgotten leaves the
// field empty rather than dropping the node's AgentID: the transcript may be
// gone, but the step still ran under that ID and the tree should say so.
func (s *localFlowService) fillAgentStates(t *service.FlowTree) {
	if s.eng == nil {
		return
	}
	for i := range t.Nodes {
		id := t.Nodes[i].AgentID
		if id == "" {
			continue
		}
		if a := s.eng.GetAgent(id); a != nil {
			t.Nodes[i].AgentState = a.Snapshot().State.String()
		}
	}
}

// mapFlowErr translates internal/flow's sentinels into the service ones. It
// is separate from mapErr for the same reason mapQueueErr is: flow returns
// real sentinels, and routing them through mapErr's substring matching would
// let "invalid flow request: work_dir /tmp/gone: no such file or directory"
// surface as NOT_FOUND when it is a BAD_REQUEST about the caller's input.
//
// Anything unrecognised still goes through wrapErr, so an error that
// originated deeper down (in the queue the flow submitted to, say) keeps its
// usual mapping.
func mapFlowErr(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, flow.ErrNotFound):
		return errFromSentinel{sentinel: service.ErrNotFound, original: err}
	case errors.Is(err, flow.ErrInvalid):
		return errFromSentinel{sentinel: service.ErrInvalidRequest, original: err}
	case errors.Is(err, flow.ErrActive), errors.Is(err, flow.ErrNotContinuable), errors.Is(err, flow.ErrNotRetryable):
		return errFromSentinel{sentinel: service.ErrConflict, original: err}
	}
	return wrapErr(err)
}
