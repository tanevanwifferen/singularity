package local

// `feature abandon` (plan section 3.7): give the beads back and end the run.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// releaseAll releases every bead the run still holds. Beads it claimed once
// and does not hold any more are left as they are. A bead that a flow worked
// on (done, failed or still in it) gets a comment that says where the work is.
// err is what could not be released; running it again retries just that.
// A comment that fails is only a warning, which carries its text: a second
// run would not come back to a bead that is released.
func (s *localFeatureService) releaseAll(ctx context.Context, run *featurerun.Run) (done releaseResult, err error) {
	done = releaseResult{released: []string{}, left: []featurerun.LeftBead{}, warnings: []string{}}
	_, index, err := s.listing(ctx, run.BeadsDir)
	if err != nil {
		return done, err
	}
	var problems []error
	for _, id := range slices.SortedFunc(maps.Keys(run.Beads), beads.CompareIDs) {
		entry, issue := run.Beads[id], index[id]
		if entry.Prior == nil {
			continue
		}
		if issue == nil || !run.Owns(issue) {
			done.left = append(done.left, featurerun.LeftBead{Bead: id, Why: notHeld(issue)})
			continue
		}
		// Done, failed, or in a flow that was cancelled just now: all of
		// them may have work on the branch or in its worktrees.
		worked := entry.State != ""
		if err := s.release(ctx, run, issue, worked); err != nil {
			problems = append(problems, err)
			continue
		}
		done.released = append(done.released, id)
		if !worked {
			continue
		}
		comment := abandonComment(run, entry)
		if err := s.beads.CommentAsDaemon(ctx, run.BeadsDir, id, comment); err != nil {
			done.warnings = append(done.warnings,
				fmt.Sprintf("%s is released, but this comment could not be added to it (%v): %s", id, err, comment))
		}
	}
	return done, errors.Join(problems...)
}

// releaseResult is what releaseAll did.
type releaseResult struct {
	released []string
	left     []featurerun.LeftBead
	warnings []string
}

// notHeld says why a release leaves a bead alone.
func notHeld(issue *beads.Issue) string {
	switch {
	case issue == nil:
		return "it no longer exists"
	case issue.Status == "closed":
		return "closed"
	case issue.Status == beadStatusInProgress && issue.Assignee != "":
		return "the run does not hold it; " + issue.Assignee + " has it"
	}
	return "the run does not hold it; its status is " + issue.Status
}

func abandonComment(run *featurerun.Run, entry *featurerun.Bead) string {
	var commits []string
	for _, repo := range slices.Sorted(maps.Keys(entry.Commits)) {
		commits = append(commits, repo+"@"+entry.Commits[repo])
	}
	where := "`" + run.Branch + "`"
	if len(commits) > 0 {
		where += " (commits " + strings.Join(commits, ", ") + ")"
	}
	return fmt.Sprintf("work for this bead exists on branch %s and was not landed; feature run %s was abandoned",
		where, run.ID)
}

// removeCommand is how the workflow of a run is removed by hand.
func removeCommand(run *featurerun.Run) string {
	return fmt.Sprintf("singl workflows remove --project %s --branch %s", run.Project, run.Branch)
}

// Abandon ends a run without landing it.
func (s *localFeatureService) Abandon(ctx context.Context, target service.BeadsTarget, id string,
	removeWorkflow bool) (*service.FeatureAbandonResult, error) {
	if err := s.available(ctx); err != nil {
		return nil, err
	}
	var out *service.FeatureAbandonResult
	// The sweep leaves the teardown of this run to this call.
	s.ending.Store(id, true)
	defer s.ending.Delete(id)
	err := s.withRun(target, id, func(run *featurerun.Run) error {
		if run.State.Terminal() {
			return conflictf("feature run %s is %s already", run.ID, run.State)
		}
		if _, now := s.landing.Load(run.ID); now {
			return conflictf("feature run %s is landing now; wait for the land to end", run.ID)
		}
		// Its teardown could run before the setup ends, and leave what the
		// setup made after it.
		if s.setupRunning(run.ID) {
			return conflictf("feature run %s is starting: its setup runs now. Abandon it once `singl feature "+
				"start` has answered (a setup that fails ends the run by itself)", run.ID)
		}
		if run.Land != nil && run.Land.AnyMerged() {
			return conflictf("feature run %s is merged into a default branch in part, and an abandon would give "+
				"its beads back although their work is merged: land again to finish (singl feature land --run %s)",
				run.ID, run.ID)
		}
		ctx := context.WithoutCancel(ctx)
		// First, so that no agent works on a bead that is given back.
		if err := s.stopFlows(run); err != nil {
			return err
		}
		// Stored first: from here on the sweep claims nothing.
		run.Releasing = true
		if err := s.runs.Put(run); err != nil {
			return err
		}
		done, err := s.releaseAll(ctx, run)
		if err != nil {
			run.ReleaseError = err.Error()
			return errors.Join(fmt.Errorf("feature run %s is not abandoned yet; run `singl feature abandon "+
				"--run %s` again: %w", run.ID, run.ID, mapBeadsErr(err)), s.runs.Put(run))
		}
		ended := s.now()
		run.State, run.EndedAt = featurerun.StateAbandoned, &ended
		run.Releasing, run.ReleaseError = false, ""
		if err := s.runs.Put(run); err != nil {
			return err
		}
		out = &service.FeatureAbandonResult{
			Project: run.Project, BeadsDir: run.BeadsDir, Run: run.Info(),
			Released: done.released, Left: done.left, Warnings: done.warnings,
		}
		return nil
	})
	if err != nil || out == nil {
		return out, err
	}
	// Outside the run's lock, as a teardown may take minutes; before the
	// workflow goes, as it runs there.
	ctx = context.WithoutCancel(ctx)
	why, cut := s.teardown(ctx, id)
	switch {
	case cut:
		// The teardown runs again in the next daemon, in the workflow: it
		// stays, and the slot stays held until that teardown has ended.
		out.Warnings = append(out.Warnings, why+"; the next daemon runs the teardown again, and the slot "+
			"stays held until it has ended. The workflow is kept, as the teardown runs there: remove it once "+
			"`singl feature status --run "+id+"` shows the teardown ended")
	case why != "":
		out.Warnings = append(out.Warnings, why+"; the slot is free all the same")
	}
	run, _ := s.runs.Get(id)
	out.Run = run.Info()
	if removeWorkflow && !cut {
		if err := s.removeRunWorkflow(ctx, run); err != nil {
			out.WorkflowError = err.Error()
		} else {
			out.WorkflowRemoved = true
		}
	}
	if !out.WorkflowRemoved {
		out.RemoveCommand = removeCommand(run)
	}
	return out, nil
}

// removeRunWorkflow is `workflows remove` for the run's branch. That finds a
// workflow by its branch alone, so a workflow somebody made under the same
// name, somewhere else, is checked for first: a removal cannot be undone.
func (s *localFeatureService) removeRunWorkflow(ctx context.Context, run *featurerun.Run) error {
	listed, err := s.proj.LoadWorkflows(ctx, service.ProjectHandle(run.Project))
	if err != nil {
		return err
	}
	for _, wf := range listed {
		if wf.BranchName == run.Branch && wf.WorkflowDir() != run.WorkflowDir {
			return fmt.Errorf("the workflow of branch %s is in %s, not in %s where the run made it; "+
				"it is left alone", run.Branch, wf.WorkflowDir(), run.WorkflowDir)
		}
	}
	wf, err := s.proj.RemoveWorkflow(ctx, service.ProjectHandle(run.Project), run.Branch)
	if err != nil {
		return err
	}
	var failed []string
	for _, name := range slices.Sorted(maps.Keys(wf.Repos)) {
		if msg := wf.Repos[name].Error; msg != "" {
			failed = append(failed, name+": "+msg)
		}
	}
	if len(failed) > 0 {
		return errors.New(strings.Join(failed, "; "))
	}
	return nil
}
