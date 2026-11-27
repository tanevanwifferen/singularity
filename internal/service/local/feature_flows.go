package local

// What the flows of a feature run are doing. A flow of a run is more than its
// own state: it is live until its commit step has ended too, and settled once
// what that end means for its beads is written (feature_settle.go).

import (
	"fmt"
	"log"
	"slices"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/beadsync"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
)

// The stored states of a run's beads.
const (
	stateInFlow       = beads.GraphInFlow
	stateDoneOnBranch = beads.GraphDoneOnBranch
	stateFailed       = beads.GraphFailed
	stateLanded       = beads.GraphLanded
)

func (s *localFeatureService) taskGetter() beadsync.TaskGetter {
	if s.queue == nil {
		return nil
	}
	return s.queue
}

// flowLive reports whether a flow can still change the run's worktrees: it
// has not ended, or it is accepted and its commit step has not.
func (s *localFeatureService) flowLive(f flow.Flow) bool {
	_, ended := beadsync.RunFlowEnd(f, s.taskGetter())
	return !ended
}

// flowSettled reports whether the flow has ended and the run has written what
// that means. Nothing is left to write for an ended run.
func (s *localFeatureService) flowSettled(run *featurerun.Run, f flow.Flow) bool {
	end, ended := beadsync.RunFlowEnd(f, s.taskGetter())
	if !ended {
		return false
	}
	if run.State.Terminal() {
		return true
	}
	written := run.FlowResults[f.ID]
	if written == nil {
		return false
	}
	// A queue removed after the beads were marked takes nothing back.
	return written.Sig == end.Sig || written.Outcome == featurerun.FlowMarked && strings.HasSuffix(end.Sig, ":gone")
}

// runFlows are the flows on the run's record that the flow manager still
// has, in the order they started.
func (s *localFeatureService) runFlows(run *featurerun.Run) []flow.Flow {
	if s.flows == nil {
		return nil
	}
	var out []flow.Flow
	for _, id := range run.Flows {
		if f, err := s.flows.Get(id); err == nil {
			out = append(out, f)
		}
	}
	return out
}

// liveFlow is the live flow of the run, or "".
func (s *localFeatureService) liveFlow(run *featurerun.Run) string {
	for _, f := range s.runFlows(run) {
		if s.flowLive(f) {
			return f.ID
		}
	}
	return ""
}

// busy refuses, with CONFLICT, to have a second flow of the run at work
// (decision 4): while another one is live, or has ended and its beads are not
// written yet. except is the flow that is about to go on.
func (s *localFeatureService) busy(run *featurerun.Run, except string) error {
	s.adoptFlows(run)
	for _, f := range s.runFlows(run) {
		switch {
		case f.ID == except:
		case s.flowLive(f):
			return conflictf("flow %s of feature run %s is live, and a run has one live flow at a time "+
				"(wait: singl feature wait --run %s)", f.ID, run.ID, run.ID)
		case !s.flowSettled(run, f):
			return conflictf("flow %s of feature run %s has ended, but what that means for its beads is not "+
				"written yet%s (wait: singl feature wait --run %s)", f.ID, run.ID, s.unsettledNote(f.ID), run.ID)
		}
	}
	return nil
}

func (s *localFeatureService) unsettledNote(flowID string) string {
	if why, ok := s.unsettled.Load(flowID); ok {
		return fmt.Sprintf(" (the last try failed: %s)", why)
	}
	return ""
}

// flowInfo is one flow as `feature status` and `feature wait` show it.
func (s *localFeatureService) flowInfo(run *featurerun.Run, f flow.Flow) featurerun.FlowInfo {
	info := featurerun.FlowInfo{
		ID: f.ID, BeadIDs: append([]string{}, f.BeadIDs...), State: string(f.State), Rounds: len(f.Rounds),
		CommitTaskID: f.CommitTaskID, Settled: s.flowSettled(run, f),
	}
	if f.CommitTaskID != "" && s.queue != nil {
		if task, err := s.queue.Get(f.CommitTaskID); err == nil {
			info.CommitState = string(task.State)
		}
	}
	return info
}

// flowInfos are all flows of the run. One whose record is gone (`flow
// remove`) is shown as it was when its end was written.
func (s *localFeatureService) flowInfos(run *featurerun.Run) []featurerun.FlowInfo {
	out := []featurerun.FlowInfo{}
	for _, id := range run.Flows {
		if s.flows != nil {
			if f, err := s.flows.Get(id); err == nil {
				out = append(out, s.flowInfo(run, f))
				continue
			}
		}
		if written := run.FlowResults[id]; written != nil {
			out = append(out, written.Flow)
		}
	}
	return out
}

// addFlow puts a flow on the run and its beads in the flow.
func addFlow(run *featurerun.Run, f flow.Flow) {
	run.Flows = append(run.Flows, f.ID)
	run.LastFlow = f.ID
	for _, id := range f.BeadIDs {
		if entry := run.Beads[id]; entry != nil && (entry.State == "" || entry.State == stateFailed) {
			entry.State, entry.Flow, entry.ClaimError = stateInFlow, f.ID, ""
		}
	}
}

// adoptFlows takes in a flow of the run that its record lacks: the daemon
// died between the start of the flow and the save of the run. The caller
// stores the run.
func (s *localFeatureService) adoptFlows(run *featurerun.Run) (changed bool) {
	if s.flows == nil {
		return false
	}
	all, err := s.flows.List(nil)
	if err != nil {
		log.Printf("feature runs: %s: listing flows: %v", run.ID, err)
		return false
	}
	for _, f := range all {
		// An older flow with this run ID belongs to a run whose record is
		// gone and whose ID was given out again.
		if f.RunID == run.ID && !slices.Contains(run.Flows, f.ID) && f.BeadsDir == run.BeadsDir &&
			!f.CreatedAt.Before(run.CreatedAt) && run.Holds(f.WorkDir) {
			addFlow(run, f)
			changed = true
		}
	}
	return changed
}

// stopFlows cancels what can still change the worktrees of a run that is
// being abandoned: a live flow, or the commit step of an accepted one.
func (s *localFeatureService) stopFlows(run *featurerun.Run) error {
	s.adoptFlows(run)
	for _, f := range s.runFlows(run) {
		switch {
		case !s.flowLive(f):
		case !f.State.Terminal():
			if err := s.flows.Cancel(f.ID); err != nil {
				return mapFlowErr(err)
			}
		case s.queue != nil && f.CommitTaskID != "":
			if err := s.queue.Cancel(f.CommitTaskID); err != nil {
				return mapQueueErr(err)
			}
		}
	}
	return nil
}

// removable refuses `flow remove` on an ended flow of a live run whose end
// is not written: the flow's record is what it is written from.
func (s *localFeatureService) removable(f flow.Flow) error {
	run, ok := s.runs.Get(f.RunID)
	if !ok || run.State.Terminal() || !f.State.Terminal() || !slices.Contains(run.Flows, f.ID) ||
		s.flowSettled(run, f) {
		return nil
	}
	return conflictf("flow %s: feature run %s has not written yet what its end means for the beads%s; wait for it "+
		"(singl feature wait --run %s)", f.ID, run.ID, s.unsettledNote(f.ID), run.ID)
}
