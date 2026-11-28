package local

// `feature flow` (plan section 3.3): one flow for several beads of a run, and
// `flow continue` and `flow retry-step` on such a flow.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/beadsync"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// flowBeads checks the --beads list. A bead named twice counts once.
func flowBeads(ids []string) ([]string, error) {
	var out []string
	for _, id := range ids {
		if id = strings.TrimSpace(id); id == "" || slices.Contains(out, id) {
			continue
		}
		if !beads.ValidID(id) {
			return nil, invalidBeads("invalid bead id %q", id)
		}
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil, invalidBeads("name the beads of the flow")
	}
	return out, nil
}

// working refuses a flow on a run that takes none. update says that the flow
// is an update flow (it has no beads). A run whose start runs its setup now
// takes none either: its agents would work without the environment that the
// setup makes, as abandon and land are refused then too.
func (s *localFeatureService) working(run *featurerun.Run, update bool) error {
	switch {
	case run.State.Terminal(), run.State == featurerun.StateLanding:
		return conflictf("feature run %s is %s: it takes no flow", run.ID, run.State)
	case s.setupRunning(run.ID):
		return conflictf("feature run %s is starting: its setup runs now, and a flow waits until `singl feature "+
			"start` has answered", run.ID)
	case run.Releasing:
		return conflictf("feature run %s is being abandoned: finish that with `singl feature abandon --run %s`",
			run.ID, run.ID)
	case landMergedNote(run, update) != "":
		return conflictf("%s", landMergedNote(run, update))
	case setupRefusal(run) != "":
		return conflictf("%s", setupRefusal(run))
	}
	return nil
}

// Flow starts one flow for the beads ids of a run. req is a flow start as the
// client sent it: its goal is the extra instructions, and the daemon builds
// the goal itself.
func (s *localFeatureService) Flow(ctx context.Context, target service.BeadsTarget, runID string, ids []string,
	req service.FlowStartRequest) (*service.FeatureFlowResult, error) {
	if err := s.available(ctx); err != nil {
		return nil, err
	}
	if s.flows == nil {
		return nil, service.ErrUnavailable
	}
	if req.BeadID != "" || req.IssueKey != "" {
		return nil, invalidBeads("a feature flow takes its beads from --beads, not a bead or a Jira issue")
	}
	ids, err := flowBeads(ids)
	if err != nil {
		return nil, err
	}
	var out *service.FeatureFlowResult
	err = s.withRun(target, runID, func(run *featurerun.Run) error {
		if err := s.working(run, false); err != nil {
			return err
		}
		if err := s.busy(run, ""); err != nil {
			return err
		}
		out, err = s.startRunFlow(context.WithoutCancel(ctx), run, ids, req)
		return err
	})
	return out, err
}

// startRunFlow does the checks that need bd, builds the goal and records the
// flow. The run's lock is held.
func (s *localFeatureService) startRunFlow(ctx context.Context, run *featurerun.Run, ids []string,
	req service.FlowStartRequest) (*service.FeatureFlowResult, error) {
	view, issues, err := s.syncListing(ctx, run)
	if err != nil {
		return nil, err
	}
	if view == nil {
		return nil, conflictf("the scope of feature run %s cannot be computed, so it takes no flow until this "+
			"is fixed: %s", run.ID, run.ScopeError)
	}
	index := make(map[string]*beads.Issue, len(issues))
	for i := range issues {
		index[issues[i].ID] = &issues[i]
	}
	for _, id := range ids {
		if index[id] == nil {
			return nil, fmt.Errorf("bead %s: %w", id, service.ErrNotFound)
		}
	}
	var refusal *featurerun.Refusal
	if err := run.CheckFlow(view, issues, ids); errors.As(err, &refusal) {
		return nil, errFromSentinel{sentinel: service.ErrConflict, original: err}
	} else if err != nil {
		return nil, mapBeadsErr(err)
	}
	switch run.State {
	case featurerun.StateActive, featurerun.StateStopped, featurerun.StateLandFailed:
	default:
		return nil, conflictf("feature run %s is %s: a flow needs a run that is active, or stopped or "+
			"land_failed for a fix flow", run.ID, run.State)
	}
	if req.WorkDir = strings.TrimSpace(req.WorkDir); req.WorkDir == "" {
		req.WorkDir = run.WorkflowDir
	}
	if !run.Holds(req.WorkDir) {
		return nil, invalidBeads("work_dir %s is not in the workflow of feature run %s, which is %s",
			req.WorkDir, run.ID, run.WorkflowDir)
	}

	cfg, err := s.proj.featureRuns(service.ProjectHandle(run.Project))
	if err != nil {
		return nil, err
	}
	rules, ruleWarnings := houseRules(run, cfg)
	spec := flow.RunGoalSpec{RunID: run.ID, Branch: run.Branch, Target: run.Target,
		Rules: rules, Extra: req.Goal, Dirty: dirtyRepos(ctx, run)}
	if target := index[run.Target]; target != nil {
		spec.TargetTitle = target.Title
	}
	for _, id := range ids {
		// `bd show` has the dependencies with their state and reason.
		issue, err := s.beads.ShowIn(ctx, run.BeadsDir, id)
		if err != nil {
			return nil, mapBeadsErr(err)
		}
		spec.Beads = append(spec.Beads, issue)
	}
	spec.Done, spec.Later = otherBeads(run, view, index, ids)
	if len(spec.Dirty) > 0 {
		spec.Leftovers = leftovers(run)
	}
	// Read before the new flow is on the record.
	lost := lostRetry(run, ids)

	req.Goal = flow.RunGoal(spec)
	req.RunID, req.BeadIDs, req.BeadsDir, req.Project = run.ID, ids, run.BeadsDir, ""
	req.BeadHeads = beadsync.RunHeads(ctx, worktrees(run))
	if strings.TrimSpace(req.Title) == "" {
		req.Title = run.ID + ": " + strings.Join(ids, ", ")
	}
	f, err := s.flows.Start(req)
	if err != nil {
		return nil, mapFlowErr(err)
	}
	addFlow(run, f)
	run.State = featurerun.StateActive
	if err := s.runs.Put(run); err != nil {
		return nil, errors.Join(fmt.Errorf("recording flow %s on run %s: %w", f.ID, run.ID, err),
			s.flows.Cancel(f.ID))
	}
	s.markInFlow(ctx, run, index, ids)
	if view, err = featurerun.Derive(run, issues); err == nil {
		run.Apply(view)
		if err := s.runs.Put(run); err != nil {
			log.Printf("feature runs: %s: %v", run.ID, err)
		}
	}
	out := &service.FeatureFlowResult{Project: run.Project, BeadsDir: run.BeadsDir, Flow: f,
		Warnings: append([]string{}, ruleWarnings...)}
	if len(spec.Dirty) > 0 {
		out.Warnings = append(out.Warnings, fmt.Sprintf("the tree has uncommitted changes in %s from earlier work: "+
			"the commit step of flow %s commits whatever is in it", strings.Join(spec.Dirty, ", "), f.ID))
	}
	if lost != "" {
		out.Warnings = append(out.Warnings, fmt.Sprintf("flow %s was accepted, but its commit step did not mark its "+
			"beads, and it cannot be retried any more now that flow %s has started: they stay failed until a flow "+
			"that takes them is accepted and makes a new commit", lost, f.ID))
	}
	return out, nil
}

func worktrees(run *featurerun.Run) map[string]string {
	out := map[string]string{}
	for name, repo := range run.Repos {
		out[name] = repo.Worktree
	}
	return out
}

// dirtyRepos are the repos of the run whose worktree has uncommitted
// changes. The worktree of a repo nested in another is not a change of it.
func dirtyRepos(ctx context.Context, run *featurerun.Run) []string {
	var out []string
	for name, dir := range worktrees(run) {
		args := []string{"-C", dir, "status", "--porcelain", "--", "."}
		for _, other := range worktrees(run) {
			if rel, err := filepath.Rel(dir, other); err == nil && other != dir && featurerun.Within(other, dir) {
				args = append(args, ":(exclude)"+rel)
			}
		}
		if changes, err := exec.CommandContext(ctx, "git", args...).Output(); err == nil && len(changes) > 0 {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// otherBeads are what the goal says about the rest of the feature: what is
// done on the branch, and what later flows do. Decisions, bd's records and
// the target are neither.
func otherBeads(run *featurerun.Run, view *featurerun.View, index map[string]*beads.Issue,
	ids []string) (done, later []flow.RunBead) {
	for _, b := range view.Beads {
		if b.ID == run.Target || slices.Contains(ids, b.ID) {
			continue
		}
		other := flow.RunBead{ID: b.ID, Title: b.Title, Commits: b.Commits}
		switch b.State {
		case stateDoneOnBranch:
			done = append(done, other)
		case beads.GraphClosed, beads.GraphNeedsDecision, stateLanded:
		default:
			if issue := index[b.ID]; issue != nil && !beads.IsRecord(issue) {
				later = append(later, other)
			}
		}
	}
	return done, later
}

// leftovers are the flows of the run that marked nothing as done and have
// beads that are still not done.
func leftovers(run *featurerun.Run) []flow.RunLeftover {
	var out []flow.RunLeftover
	for _, id := range run.Flows {
		written := run.FlowResults[id]
		if written == nil || written.Outcome != featurerun.FlowFailed {
			continue
		}
		var open []string
		for _, bead := range written.Flow.BeadIDs {
			if !run.Beads[bead].Done() {
				open = append(open, bead)
			}
		}
		if len(open) > 0 {
			out = append(out, flow.RunLeftover{FlowID: id, BeadIDs: open, Why: written.Reason})
		}
	}
	return out
}

// lostRetry is the flow whose commit step a new flow for ids makes impossible
// to retry while it has beads that the new one does not take, or "".
func lostRetry(run *featurerun.Run, ids []string) string {
	last := run.LastWorker()
	written := run.FlowResults[last]
	if written == nil || written.Outcome != featurerun.FlowFailed ||
		written.Flow.State != string(flow.StateAccepted) || written.Flow.CommitTaskID == "" {
		return ""
	}
	for _, bead := range written.Flow.BeadIDs {
		if entry := run.Beads[bead]; entry != nil && entry.State == stateFailed && !slices.Contains(ids, bead) {
			return last
		}
	}
	return ""
}

// markInFlow writes singl.state=in_flow on the beads, for whoever reads bd.
// The run's record is what counts, so a failure is only logged.
func (s *localFeatureService) markInFlow(ctx context.Context, run *featurerun.Run,
	index map[string]*beads.Issue, ids []string) {
	for _, id := range ids {
		if issue := index[id]; issue != nil && run.Owns(issue) {
			if err := s.writeBead(ctx, run, issue, beadWrite{state: beads.MetaStateInFlow}); err != nil {
				log.Printf("feature runs: %s: %v", run.ID, err)
			}
		}
	}
}

// reviveRunFlow runs op, which sets the flow f of a run going again (`flow
// continue`, `flow retry-step`), if the run has no other flow at work and f's
// beads are still f's, and moves them from failed back to in_flow.
func (s *localFeatureService) reviveRunFlow(ctx context.Context, f service.Flow,
	op func() (service.Flow, error)) (*service.Flow, error) {
	if err := s.available(ctx); err != nil {
		return nil, err
	}
	var out *service.Flow
	err := s.withRun(service.BeadsTarget{}, f.RunID, func(run *featurerun.Run) error {
		if err := s.working(run, len(f.BeadIDs) == 0); err != nil {
			return err
		}
		if err := s.busy(run, f.ID); err != nil {
			return err
		}
		ctx := context.WithoutCancel(ctx)
		issues, index, err := s.listing(ctx, run.BeadsDir)
		if err != nil {
			return err
		}
		for _, id := range f.BeadIDs {
			if why := notOfFlow(run, f.ID, id, index[id]); why != "" {
				return conflictf("flow %s cannot go on: %s. Start a new flow for what is left "+
					"(singl feature flow --run %s)", f.ID, why, run.ID)
			}
		}
		// Stored before the flow goes on, so that no restart can have it at
		// work with the older point to count its commits from.
		undo, err := s.goesToWork(ctx, run, f.ID)
		if err != nil {
			return err
		}
		revived, err := op()
		if err != nil {
			return errors.Join(mapFlowErr(err), undo())
		}
		out = &revived
		for _, id := range f.BeadIDs {
			run.Beads[id].State = stateInFlow
		}
		delete(run.FlowResults, f.ID)
		run.State = featurerun.StateActive
		if view, err := featurerun.Derive(run, issues); err == nil {
			run.Apply(view)
		}
		if err := s.runs.Put(run); err != nil {
			return fmt.Errorf("flow %s goes on, but run %s could not be stored: %w", f.ID, run.ID, err)
		}
		s.markInFlow(ctx, run, index, f.BeadIDs)
		return nil
	})
	return out, err
}

// goesToWork records that the flow flowID of the run is set going again. When
// another flow has worked since it did, its commits are counted from here on:
// what that one committed must not pass for the work of this one. undo takes
// the record back.
func (s *localFeatureService) goesToWork(ctx context.Context, run *featurerun.Run,
	flowID string) (undo func() error, err error) {
	last := run.LastWorker()
	base, had := run.WorkBases[flowID]
	if last != flowID {
		if run.WorkBases == nil {
			run.WorkBases = map[string]featurerun.WorkBase{}
		}
		run.WorkBases[flowID] = featurerun.WorkBase{Since: s.now(), Heads: beadsync.RunHeads(ctx, worktrees(run))}
	}
	run.LastFlow = flowID
	if err := s.runs.Put(run); err != nil {
		return nil, fmt.Errorf("flow %s was left as it is, because run %s could not be stored: %w", flowID, run.ID, err)
	}
	return func() error {
		run.LastFlow = last
		if had {
			run.WorkBases[flowID] = base
		} else {
			delete(run.WorkBases, flowID)
		}
		return s.runs.Put(run)
	}, nil
}

// notOfFlow is why bead id is no longer the work of the flow flowID, or "".
func notOfFlow(run *featurerun.Run, flowID, id string, issue *beads.Issue) string {
	entry := run.Beads[id]
	switch {
	case entry == nil:
		return id + " is no longer in the run"
	case entry.Flow != flowID && entry.Flow != "":
		return fmt.Sprintf("%s is %s with flow %s now", id, entry.State, entry.Flow)
	case entry.Flow != flowID || entry.State != stateInFlow && entry.State != stateFailed:
		state := entry.State
		if state == "" {
			state = "back with the run"
		}
		return fmt.Sprintf("%s is %s", id, state)
	case issue == nil || !run.Owns(issue):
		return fmt.Sprintf("run %s does not hold %s any more: %s", run.ID, id, notHeld(issue))
	}
	return ""
}
