package local

// The end of a land: close the beads in dependency order (plan section 3.6,
// step 8), remove the workflow (step 10), and what a daemon that stopped in
// the middle of a land does when it finds the run again.

import (
	"context"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/git"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// needKinds are the dependency kinds after which bd closes a bead only once
// the bead it depends on is closed.
var needKinds = map[string]bool{"blocks": true, "conditional-blocks": true, "waits-for": true}

// closeOrder are the beads a land closes: those done on the branch, and the
// epic target, whose done is derived. Needed beads come first, and the
// target last. A parent needs its children, as bd refuses to close a parent
// with open children.
func closeOrder(run *featurerun.Run, view *featurerun.View, index map[string]*beads.Issue) []string {
	in := map[string]bool{}
	for _, b := range view.Beads {
		entry := run.Beads[b.ID]
		switch {
		case b.ID == run.Target && (b.State == stateDoneOnBranch || b.State == beads.GraphClosed || b.State == stateLanded):
		case entry != nil && (entry.State == stateDoneOnBranch || entry.State == stateLanded):
		default:
			continue
		}
		in[b.ID] = true
	}
	needs := map[string][]string{}
	for id := range in {
		issue := index[id]
		if issue == nil {
			continue
		}
		for _, dep := range issue.Dependencies {
			to := dep.TargetID()
			switch {
			case !in[to] || to == id:
			case dep.Kind() == "parent-child":
				needs[to] = append(needs[to], id)
			case needKinds[dep.Kind()]:
				needs[id] = append(needs[id], to)
			}
		}
	}
	var order []string
	done := map[string]bool{}
	for len(order) < len(in) {
		var next []string
		for id := range in {
			if done[id] || id == run.Target && len(in) > len(order)+1 {
				continue
			}
			if !slices.ContainsFunc(needs[id], func(n string) bool { return !done[n] }) {
				next = append(next, id)
			}
		}
		if len(next) == 0 {
			// A loop: the scope check refuses one, so this is a guard only.
			for id := range in {
				if !done[id] {
					next = append(next, id)
				}
			}
		}
		slices.SortFunc(next, beads.CompareIDs)
		for _, id := range next {
			done[id] = true
		}
		order = append(order, next...)
	}
	return order
}

// closeReason is the reason a landed bead is closed with.
func closeReason(run *featurerun.Run, entry *featurerun.Bead) string {
	var merged []string
	for _, name := range slices.Sorted(maps.Keys(run.Land.Repos)) {
		lr := run.Land.Repos[name]
		if lr.Merge == nil || !lr.Merge.Merged {
			continue
		}
		where := lr.BaseRef
		if len(run.Repos) > 1 {
			where = name + " " + where
		}
		merged = append(merged, fmt.Sprintf("%s at %s", where, short(lr.Merge.Commit)))
	}
	text := "landed with no merge: no repository had commits to land"
	if len(merged) > 0 {
		text = "landed in " + strings.Join(merged, ", ")
	}
	text += " (feature run " + run.ID
	if entry != nil && len(entry.Commits) > 0 {
		var commits []string
		for _, repo := range slices.Sorted(maps.Keys(entry.Commits)) {
			commits = append(commits, repo+"@"+short(entry.Commits[repo]))
		}
		text += "; bead commits " + strings.Join(commits, ", ")
	}
	return text + ")"
}

// landClose is step 8. It holds the run's lock: a bead it closes must not be
// released or claimed by the sweep meanwhile. Each closed bead is saved at
// once, so a second run of it closes only the rest.
func (s *localFeatureService) landClose(ctx context.Context, id string, warnings *[]string) error {
	var stop *struct{ reason string }
	err := s.withRun(service.BeadsTarget{}, id, func(run *featurerun.Run) error {
		view, issues, err := s.syncListing(ctx, run)
		if err != nil {
			return err
		}
		if view == nil {
			stop = &struct{ reason string }{"the scope of the run cannot be computed, so the close order is not " +
				"known: " + run.ScopeError + ". Fix that, then land again: everything is merged already"}
			return nil
		}
		index := indexOf(issues)
		run.Land.CloseOrder = closeOrder(run, view, index)
		ws := workspaceAtBeadsDir(run.BeadsDir)
		for _, beadID := range run.Land.CloseOrder {
			if slices.Contains(run.Land.Closed, beadID) {
				continue
			}
			issue, entry := index[beadID], run.Beads[beadID]
			switch {
			case issue == nil:
				*warnings = append(*warnings, beadID+" was not closed: it no longer exists")
				continue
			case issue.Status != "closed" && !run.Owns(issue):
				*warnings = append(*warnings, beadID+" was not closed: "+notHeld(issue))
				continue
			case issue.Status != "closed":
				var closed *beads.Issue
				err := s.beads.write(ws, func() error {
					var err error
					closed, err = s.beads.runner.Close(ctx, ws, beadID, closeReason(run, entry), beads.Actor, false)
					return err
				})
				if err != nil {
					why := err.Error()
					if refusal, ok := beads.CloseRefusal(err); ok {
						why = refusal
					}
					stop = &struct{ reason string }{fmt.Sprintf("everything is merged, but bd did not close %s: "+
						"%s. Fix that, then land again to close the rest", beadID, why)}
					return s.runs.Put(run)
				}
				issue.Status, issue.Assignee = closed.Status, closed.Assignee
			}
			s.markLanded(ctx, run, issue, warnings)
			if entry != nil {
				entry.State = stateLanded
			}
			run.Land.Closed = append(run.Land.Closed, beadID)
			if err := s.runs.Put(run); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if stop != nil {
		return s.stopLand(id, featurerun.LandCloseFailed, stop.reason)
	}
	return nil
}

// markLanded writes singl.state=landed on a closed bead of the run and takes
// its label singl:on-branch off. It is only for whoever reads bd, so a
// failure is a warning.
func (s *localFeatureService) markLanded(ctx context.Context, run *featurerun.Run, issue *beads.Issue,
	warnings *[]string) {
	label := slices.Contains(issue.Labels, beads.LabelOnBranch)
	if issue.Metadata.String(beads.MetaRun) != run.ID ||
		issue.Metadata.String(beads.MetaState) == beads.MetaStateLanded && !label {
		return
	}
	update := beads.GuardedUpdate{IfStatus: issue.Status, IfAssignee: issue.Assignee, Status: issue.Status,
		Assignee: issue.Assignee, Set: map[string]string{beads.MetaState: beads.MetaStateLanded}}
	if label {
		update.RemoveLabels = []string{beads.LabelOnBranch}
	}
	if err := s.guarded(ctx, run.BeadsDir, issue, update); err != nil {
		*warnings = append(*warnings, fmt.Sprintf("%s is closed, but singl.state=landed could not be written: %v",
			issue.ID, err))
	}
}

// landCleanup is step 10: the runtime's teardown runs, the workflow is
// removed, unless the land keeps it, and the run is landed. A failed
// removal leaves the run landed, with the error. A teardown that a stop of
// the daemon cut off leaves the land at this step, with the workflow: the
// next daemon goes on with the land, which runs the teardown again.
func (s *localFeatureService) landCleanup(ctx context.Context, id string, warnings *[]string) error {
	// The run ends here, so its runtime goes: before the workflow, as the
	// teardown runs there. Its slot is free once it has ended.
	why, cut := s.teardown(ctx, id)
	if cut {
		return errDaemonStopping
	}
	if why != "" {
		*warnings = append(*warnings, why)
	}
	run, _ := s.runs.Get(id)
	removed, why := false, ""
	if !run.Land.KeepWorkflow {
		if refusal := s.cleanupRefusal(ctx, run, false); refusal != "" {
			why = "the workflow is kept, as removing it would lose work: " + refusal + ". Look at it; remove " +
				"the workflow yourself (singl workflows remove) when nothing in it is needed"
		} else if err := s.removeRunWorkflow(ctx, run); err != nil {
			why = err.Error()
		} else {
			removed = true
		}
	}
	return s.saveLand(id, func(run *featurerun.Run) {
		ended := s.now()
		run.State, run.EndedAt = featurerun.StateLanded, &ended
		run.Land.Outcome, run.Land.Error, run.Land.EndedAt = featurerun.LandLanded, "", &ended
		run.Land.WorkflowRemoved, run.Land.WorkflowError = removed, why
	})
}

// cleanupRefusal is why the workflow of a run whose land merged everything
// cannot be removed now, or "": the cleanup force-removes the worktrees and
// the branch, so nothing made there after the merge may be left in them.
// With keep, the workflow stays, and only commits that no land would ever
// merge are refused. A worktree that is gone has nothing left to lose.
func (s *localFeatureService) cleanupRefusal(ctx context.Context, run *featurerun.Run, keep bool) string {
	if why := mergedMoved(run); why != "" {
		return why
	}
	if why := unlandedMoved(ctx, run); why != "" {
		return why
	}
	if keep {
		return ""
	}
	if agent := s.liveAgent(ctx, run); agent != "" {
		return fmt.Sprintf("agent %s is live in the workflow of the run", agent)
	}
	for _, name := range slices.Sorted(maps.Keys(run.Repos)) {
		wt := run.Repos[name].Worktree
		if _, err := os.Stat(wt); err != nil {
			continue
		}
		if head := git.SymbolicHead(ctx, wt); head != run.Branch {
			return fmt.Sprintf("the worktree of %s (%s) has %q checked out, not the run's branch %s", name, wt,
				head, run.Branch)
		}
		if op := git.OperationInProgress(ctx, wt); op != "" {
			return fmt.Sprintf("the worktree of %s (%s) has %s in progress", name, wt, op)
		}
	}
	if dirty := dirtyRepos(ctx, run); len(dirty) > 0 {
		return "the worktrees of the run have uncommitted changes (tracked or untracked files) in: " +
			strings.Join(dirty, ", ") + ", and the cleanup removes those worktrees: commit them elsewhere or " +
			"remove them, or land with --keep-workflow"
	}
	return ""
}

// unlandedMoved is why a repo that had nothing to land cannot stay as it is,
// or "": the run's branch there has commits that its default branch has not
// (a flow or a person committed there after the land began).
func unlandedMoved(ctx context.Context, run *featurerun.Run) string {
	for _, name := range slices.Sorted(maps.Keys(run.Land.Repos)) {
		repo, ok := run.Repos[name]
		if lr := run.Land.Repos[name]; !ok || lr.Lands() {
			continue
		}
		tip, err := git.ResolveCommit(repo.Path, "refs/heads/"+run.Branch)
		if err != nil {
			continue
		}
		if has, err := git.IsAncestor(ctx, repo.Path, tip, "refs/heads/"+repo.DefaultBranch); err == nil && has {
			continue
		}
		return fmt.Sprintf("%s had nothing to land, and the run's branch there is at %s now, with commits that "+
			"%s has not: a land does not merge them, so they would be lost. Look at them (git log %s..%s in %s); "+
			"take them off the branch (git reset --keep %s in that worktree) to land the rest", name, short(tip),
			repo.DefaultBranch, repo.DefaultBranch, run.Branch, repo.Worktree, repo.DefaultBranch)
	}
	return ""
}

// recoverLand handles a run that a daemon left landing: it reads from git
// what was merged. When everything is merged, the land is left at its close
// step for a land to go on with (resumable); else the run is land_failed,
// with partial when some repo is merged, and interrupted when none is. An
// update merge that was cut off is aborted. The run's lock and the
// project's land lock are held.
func (s *localFeatureService) recoverLand(ctx context.Context, run *featurerun.Run) {
	l := run.Land
	if l == nil {
		l = &featurerun.Land{Phase: featurerun.LandPhaseUpdate, Repos: map[string]*featurerun.LandRepo{},
			StartedAt: s.now()}
		run.Land = l
	}
	for name, lr := range l.Repos {
		repo := run.Repos[name]
		if lr.Update == featurerun.UpdateMerging {
			if err := git.AbortMerge(ctx, repo.Worktree); err != nil {
				log.Printf("feature runs: %s: aborting the update merge in %s: %v", run.ID, name, err)
			}
			lr.Update = featurerun.UpdateWouldMerge
			if has, err := git.IsAncestor(ctx, repo.Worktree, lr.DefaultAtUpdate, "HEAD"); err == nil && has {
				lr.Update = featurerun.UpdateMerged
			}
		}
		// The recorded commit is merged when the default branch has it, also
		// when the branch went on after it.
		if m := lr.Merge; m != nil && !m.Merged && m.Commit != "" {
			has, err := git.IsAncestor(ctx, repo.Path, m.Commit, "refs/heads/"+repo.DefaultBranch)
			m.Merged = err == nil && has
		}
	}
	ended := s.now()
	switch {
	case afterMerge(l.Phase):
		l.Error = "the daemon stopped during the " + l.Phase + " step; a land goes on from there"
	case l.Phase == featurerun.LandPhaseMerge && l.Merged():
		l.Phase, l.Error = featurerun.LandPhasePush, "the daemon stopped after the merge; a land goes on with the "+
			"push (when the project pushes) and the close"
	case l.AnyMerged():
		l.Outcome, l.Error = featurerun.LandPartial, "the daemon stopped during the merge step, after some repos "+
			"were merged; land again to merge the rest"
	default:
		l.Outcome, l.Error = featurerun.LandInterrupted, "the daemon stopped during the "+l.Phase+" step, before "+
			"anything was merged into a default branch; land again"
	}
	if resumable(run) {
		l.Outcome = featurerun.LandInterrupted
	}
	run.State, l.EndedAt = featurerun.StateLandFailed, &ended
	if err := s.runs.Put(run); err != nil {
		log.Printf("feature runs: %s: recording the stopped land: %v", run.ID, err)
	}
}

// recoverLands looks for runs that a stopped daemon left landing, and ends
// or finishes their land: a land that merged everything closes its beads
// and cleans up; any other is land_failed. A project whose land lock is
// held is left for the next sweep.
func (s *localFeatureService) recoverLands(ctx context.Context) {
	for _, listed := range s.runs.List() {
		if listed.State != featurerun.StateLanding {
			continue
		}
		if _, now := s.landing.Load(listed.ID); now {
			continue
		}
		release, err := s.landLock(ctx, listed.Project, true)
		if err != nil {
			continue
		}
		s.finishOrphan(ctx, listed.ID)
		release()
	}
}

// finishOrphan ends the land of a run that a stopped daemon left landing,
// and finishes it when everything is merged. The config is read first: a
// run that cannot go on stays land_failed with the reason, never landing.
func (s *localFeatureService) finishOrphan(ctx context.Context, id string) {
	s.landing.Store(id, true)
	defer s.landing.Delete(id)
	listed, ok := s.runs.Get(id)
	if !ok {
		return
	}
	cfg, cfgErr := s.proj.featureRuns(service.ProjectHandle(listed.Project))
	resume := false
	err := s.withRun(service.BeadsTarget{}, id, func(run *featurerun.Run) error {
		if run.State != featurerun.StateLanding {
			return nil
		}
		s.recoverLand(ctx, run)
		if !resumable(run) {
			return nil
		}
		if cfgErr != nil {
			run.Land.Error += "; it cannot go on now, as " + cfgErr.Error() + ". Fix that, then land again"
			return s.runs.Put(run)
		}
		resume = true
		run.State, run.Land.Outcome = featurerun.StateLanding, featurerun.LandRunning
		return s.runs.Put(run)
	})
	if err != nil {
		log.Printf("feature runs: %s: after a stopped land: %v", id, err)
		return
	}
	if !resume {
		return
	}
	run, _ := s.runs.Get(id)
	opts := service.FeatureLandOptions{KeepWorkflow: run.Land.KeepWorkflow}
	if _, err = s.landSteps(ctx, id, cfg, opts, nil); err != nil {
		log.Printf("feature runs: %s: finishing a stopped land: %v", id, err)
	}
}
