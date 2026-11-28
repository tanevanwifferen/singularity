package local

// `feature land` (plan section 3.6), in stop mode: the run stops at
// ready_to_land and this verb lands it. The steps are in
// feature_land_steps.go (update, check, merge) and feature_land_close.go
// (close the beads, clean up, and what a restart finds).
//
// Locks: first the project's land lock (one land per project at a time),
// then, for short moments, the run's lock. The land record on the run is
// saved before each step that changes something.

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/git"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// landLock takes the land lock of a project. With noWait, a lock that is
// held is CONFLICT; else it waits until it is free or ctx ends.
func (s *localFeatureService) landLock(ctx context.Context, projectHandle string, noWait bool) (func(), error) {
	v, _ := s.landLocks.LoadOrStore(projectHandle, make(chan struct{}, 1))
	ch := v.(chan struct{})
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	default:
	}
	if noWait {
		return nil, conflictf("another land of project %s is running, and a project lands one run at a time "+
			"(without --no-wait, land waits for it)", projectHandle)
	}
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, service.ErrCanceled
	}
}

// checkRunTarget refuses a target that names another project than the
// run's, as withRun does.
func (s *localFeatureService) checkRunTarget(target service.BeadsTarget, run *featurerun.Run) error {
	if target.Project == "" && target.Repo == "" {
		return nil
	}
	owners, err := s.ownersOf(target)
	if err != nil {
		return err
	}
	if !slices.Contains(owners, run.Project) {
		return invalidBeads("feature run %s belongs to project %s, which is not the one named", run.ID, run.Project)
	}
	return nil
}

// Land lands a run: or, with DryRun, says what a land would do.
func (s *localFeatureService) Land(ctx context.Context, target service.BeadsTarget, id string,
	opts service.FeatureLandOptions) (*service.FeatureLandResult, error) {
	if err := s.available(ctx); err != nil {
		return nil, err
	}
	run, ok := s.runs.Get(id)
	if !ok {
		return nil, unknownRun(id)
	}
	if err := s.checkRunTarget(target, run); err != nil {
		return nil, err
	}
	cfg, err := s.proj.featureRuns(service.ProjectHandle(run.Project))
	if err != nil {
		return nil, err
	}
	if opts.NoCheck && !cfg.AllowSkipCheck() {
		return nil, invalidBeads("--no-check is refused: project %s does not set feature_runs.land.allow_skip_check",
			run.Project)
	}
	if opts.DryRun {
		return s.dryRun(context.WithoutCancel(ctx), id, cfg, opts)
	}
	release, err := s.landLock(ctx, run.Project, opts.NoWait)
	if err != nil {
		return nil, err
	}
	defer release()
	// From here on the land goes on whether or not the caller waits.
	ctx = context.WithoutCancel(ctx)
	s.landing.Store(id, true)
	defer s.landing.Delete(id)
	return s.land(ctx, id, cfg, opts, false)
}

// land runs a land with the project's land lock held. auto says that the
// daemon starts it by itself (land.auto).
func (s *localFeatureService) land(ctx context.Context, id string, cfg project.FeatureRunsConfig,
	opts service.FeatureLandOptions, auto bool) (*service.FeatureLandResult, error) {
	var refused *service.FeatureLandResult
	warnings := cfg.Unsupported()
	for i, w := range warnings {
		warnings[i] = "projects.json sets " + w + ", which this version does not do"
	}
	err := s.withRun(service.BeadsTarget{}, id, func(run *featurerun.Run) error {
		// The sweep chose the run from an earlier list: a land by itself
		// starts only from ready_to_land, never as a retry of a failed land.
		if auto && run.State != featurerun.StateReadyToLand {
			refused = landResultOf(run, false)
			refused.Outcome, refused.Reason = featurerun.LandRefused, fmt.Sprintf("feature run %s is %s now, "+
				"and a land by itself starts only from ready_to_land", run.ID, run.State)
			return nil
		}
		// Nobody lands this project now, so a run that says landing was
		// left so by a daemon that stopped.
		if run.State == featurerun.StateLanding {
			s.recoverLand(ctx, run)
		}
		view, _, err := s.syncListing(ctx, run)
		if err != nil {
			return err
		}
		if resumable(run) {
			if why := s.resumeRefusal(ctx, run, opts); why != "" {
				refused = landResultOf(run, false)
				refused.Outcome, refused.Reason = featurerun.LandRefused, why
				return nil
			}
			// This call's --keep-workflow decides, as for a new land.
			run.State, run.Land.Outcome, run.Land.Error, run.Land.EndedAt = featurerun.StateLanding,
				featurerun.LandRunning, "", nil
			run.Land.KeepWorkflow = opts.KeepWorkflow
			return s.runs.Put(run)
		}
		if why := s.landRefusal(ctx, run, view); why != "" {
			refused = landResultOf(run, false)
			refused.Outcome, refused.Reason = featurerun.LandRefused, why
			return nil
		}
		run.Land = newLand(run, cfg, opts, s.now())
		run.Land.Auto = auto
		run.State = featurerun.StateLanding
		return s.runs.Put(run)
	})
	if err != nil {
		return nil, err
	}
	if refused != nil {
		refused.Warnings = append(refused.Warnings, warnings...)
		return refused, nil
	}
	return s.landSteps(ctx, id, cfg, opts, warnings)
}

// resumeRefusal is why a land cannot go on with the close and the cleanup
// of a run that is merged, or "". Nothing may work in the workflow, and the
// cleanup must not remove work made there after the merge.
func (s *localFeatureService) resumeRefusal(ctx context.Context, run *featurerun.Run,
	opts service.FeatureLandOptions) string {
	if run.Releasing {
		return fmt.Sprintf("feature run %s is being abandoned", run.ID)
	}
	if err := s.busy(run, ""); err != nil {
		return err.Error()
	}
	if why := s.cleanupRefusal(ctx, run, opts.KeepWorkflow); why != "" {
		return "everything is merged, and only the close and the cleanup are left, but " + why
	}
	return ""
}

// resumable reports whether the last land of the run merged everything and
// only its push, close or cleanup is left: a land goes on from there.
func resumable(run *featurerun.Run) bool {
	l := run.Land
	return l != nil && (run.State == featurerun.StateLandFailed || run.State == featurerun.StateLanding) &&
		afterMerge(l.Phase) && l.Merged()
}

// afterMerge reports whether a land in phase has merged everything it
// lands.
func afterMerge(phase string) bool {
	return phase == featurerun.LandPhasePush || phase == featurerun.LandPhaseClose ||
		phase == featurerun.LandPhaseCleanup
}

// newLand is the record of a new land. A repo that an earlier land of the
// run merged stays merged.
func newLand(run *featurerun.Run, cfg project.FeatureRunsConfig, opts service.FeatureLandOptions,
	now time.Time) *featurerun.Land {
	l := &featurerun.Land{Outcome: featurerun.LandRunning, Phase: featurerun.LandPhaseUpdate,
		MergeStyle: mergeStyle(run, cfg), Repos: map[string]*featurerun.LandRepo{},
		CloseOrder: []string{}, Closed: []string{}, KeepWorkflow: opts.KeepWorkflow, StartedAt: now, Attempt: 1}
	var before map[string]*featurerun.LandRepo
	if run.Land != nil {
		l.Attempt = run.Land.Attempt + 1
		before = run.Land.Repos
	}
	for name, repo := range run.Repos {
		if old := before[name]; old != nil && old.Merge != nil && old.Merge.Merged {
			l.Repos[name] = old
			continue
		}
		l.Repos[name] = &featurerun.LandRepo{BaseRef: repo.DefaultBranch}
	}
	return l
}

// mergeStyle is the run's merge style: as copied at its start, else as the
// project has it now.
func mergeStyle(run *featurerun.Run, cfg project.FeatureRunsConfig) string {
	if run.Settings != nil && run.Settings.MergeStyle != "" {
		return run.Settings.MergeStyle
	}
	return cfg.MergeStyle()
}

// landRefusal is why the run cannot land now, or "" (plan section 3.6, step
// 2). It changes nothing.
func (s *localFeatureService) landRefusal(ctx context.Context, run *featurerun.Run, view *featurerun.View) string {
	switch {
	case run.State.Terminal():
		return fmt.Sprintf("feature run %s is %s", run.ID, run.State)
	case run.Releasing:
		return fmt.Sprintf("feature run %s is being abandoned", run.ID)
	case s.setupRunning(run.ID):
		return fmt.Sprintf("feature run %s is starting: its setup runs now", run.ID)
	case setupRefusal(run) != "":
		return setupRefusal(run)
	}
	if err := s.busy(run, ""); err != nil {
		return err.Error()
	}
	if view == nil {
		return "the scope of the run cannot be computed: " + run.ScopeError
	}
	if run.State != featurerun.StateReadyToLand && run.State != featurerun.StateLandFailed {
		return fmt.Sprintf("feature run %s is %s: a land needs a run that is ready_to_land (its target done on "+
			"the branch), or land_failed for a retry", run.ID, run.State)
	}
	var open, decisions []string
	for _, b := range view.Beads {
		switch b.State {
		case beads.GraphClosed, stateDoneOnBranch, stateLanded:
		case beads.GraphNeedsDecision:
			decisions = append(decisions, b.ID)
		default:
			open = append(open, fmt.Sprintf("%s (%s)", b.ID, b.State))
		}
	}
	switch {
	case len(decisions) > 0:
		return "the scope has open decision beads, which only the owner closes: " + strings.Join(decisions, ", ")
	case len(open) > 0:
		return "beads of the scope are not done on the branch: " + strings.Join(open, ", ")
	}
	if agent := s.liveAgent(ctx, run); agent != "" {
		return fmt.Sprintf("agent %s is live in the workflow of the run", agent)
	}
	if why := worktreeRefusal(ctx, run); why != "" {
		return why
	}
	if dirty := dirtyRepos(ctx, run); len(dirty) > 0 {
		return "the worktrees of the run have uncommitted changes in: " + strings.Join(dirty, ", ") +
			"; a land merges what is committed only"
	}
	if why := mergedMoved(run); why != "" {
		return why
	}
	if why := hookCommitsRefusal(ctx, run); why != "" {
		return why
	}
	return defaultRefusal(ctx, run)
}

// liveAgent is an agent that works in the run's workflow, or "".
func (s *localFeatureService) liveAgent(ctx context.Context, run *featurerun.Run) string {
	if s.proj == nil || s.proj.agent == nil {
		return ""
	}
	snaps, err := s.proj.agent.List(ctx)
	if err != nil {
		return ""
	}
	for _, snap := range snaps {
		if snap.State.Active() && run.Holds(snap.WorkDir) {
			return snap.ID
		}
	}
	return ""
}

// mergedMoved is why a repo that an earlier land merged cannot stay as it
// is, or "": the run's branch there went on after the merge (a flow or a
// person committed there), and a land would never merge those commits.
func mergedMoved(run *featurerun.Run) string {
	for _, name := range mergedRepos(run) {
		m := run.Land.Repos[name].Merge
		tip, err := git.ResolveCommit(run.Repos[name].Path, "refs/heads/"+run.Branch)
		if err != nil || tip == m.Feature {
			continue
		}
		return fmt.Sprintf("an earlier land merged %s at %s of the run's branch, and the branch there is at %s "+
			"now: a land does not merge a repo twice, so those commits would be lost. Look at them (git log "+
			"%s..%s in %s); take them off the branch (git reset --keep %s in that worktree) to land the rest",
			name, short(m.Feature), short(tip), short(m.Feature), run.Branch, run.Repos[name].Worktree,
			short(m.Feature))
	}
	return ""
}

// worktreeRefusal is why a worktree of the run cannot be updated, or "".
func worktreeRefusal(ctx context.Context, run *featurerun.Run) string {
	for _, name := range slices.Sorted(maps.Keys(run.Repos)) {
		wt := run.Repos[name].Worktree
		if _, err := os.Stat(wt); err != nil {
			return fmt.Sprintf("the worktree of %s (%s) is gone", name, wt)
		}
		if head := git.SymbolicHead(ctx, wt); head != run.Branch {
			return fmt.Sprintf("the worktree of %s (%s) has %q checked out, not the run's branch %s", name, wt,
				head, run.Branch)
		}
		if op := git.OperationInProgress(ctx, wt); op != "" {
			return fmt.Sprintf("the worktree of %s (%s) has %s in progress", name, wt, op)
		}
	}
	return ""
}

// defaultRefusal is why a default branch cannot take the land, or "". Where
// the default branch is checked out, its files move with it, so that
// checkout must have no changes to tracked files.
func defaultRefusal(ctx context.Context, run *featurerun.Run) string {
	for _, name := range slices.Sorted(maps.Keys(run.Repos)) {
		repo := run.Repos[name]
		if !git.BranchExists(repo.Path, repo.DefaultBranch) {
			return fmt.Sprintf("%s has no local default branch %s to land in", name, repo.DefaultBranch)
		}
		where, err := git.CheckedOutAt(ctx, repo.Path, repo.DefaultBranch)
		if err != nil {
			return fmt.Sprintf("%s: %v", name, err)
		}
		if where == "" {
			continue
		}
		if op := git.OperationInProgress(ctx, where); op != "" {
			return fmt.Sprintf("%s has %s checked out in %s, with %s in progress", name, repo.DefaultBranch, where, op)
		}
		if changes, err := git.TrackedChanges(ctx, where); err != nil || changes != "" {
			return fmt.Sprintf("%s has %s checked out in %s with uncommitted changes to tracked files, and a land "+
				"moves the files of that checkout: commit or stash them, or check out another branch there",
				name, repo.DefaultBranch, where)
		}
	}
	return ""
}

// landResultOf is the answer about the run's land record.
func landResultOf(run *featurerun.Run, dryRun bool) *service.FeatureLandResult {
	out := &service.FeatureLandResult{Project: run.Project, BeadsDir: run.BeadsDir, Run: run.ID, State: run.State,
		DryRun: dryRun, Repos: map[string]*featurerun.LandRepo{}, CloseOrder: []string{}, Closed: []string{},
		Warnings: []string{}}
	if l := run.Land; l != nil && !dryRun {
		out.Outcome, out.Reason, out.MergeStyle = l.Outcome, l.Error, l.MergeStyle
		out.Repos, out.Check = l.Repos, l.Check
		out.CloseOrder, out.Closed = append(out.CloseOrder, l.CloseOrder...), append(out.Closed, l.Closed...)
		out.WorkflowRemoved, out.WorkflowError = l.WorkflowRemoved, l.WorkflowError
	}
	return out
}

// dryRun says what a land would do. It fetches, but changes no branch, no
// worktree and no bead.
func (s *localFeatureService) dryRun(ctx context.Context, id string, cfg project.FeatureRunsConfig,
	opts service.FeatureLandOptions) (*service.FeatureLandResult, error) {
	var out *service.FeatureLandResult
	var run *featurerun.Run
	err := s.withRun(service.BeadsTarget{}, id, func(locked *featurerun.Run) error {
		view, issues, err := s.syncListing(ctx, locked)
		if err != nil {
			return err
		}
		run = locked
		out = landResultOf(run, true)
		out.MergeStyle = mergeStyle(run, cfg)
		for _, w := range cfg.Unsupported() {
			out.Warnings = append(out.Warnings, "projects.json sets "+w+", which this version does not do")
		}
		why := ""
		if resumable(run) {
			why = s.resumeRefusal(ctx, run, opts)
		} else {
			why = s.landRefusal(ctx, run, view)
		}
		if why != "" {
			out.Outcome, out.Reason = featurerun.LandRefused, why
			return nil
		}
		out.Outcome = featurerun.LandWouldLand
		out.Check, out.Warnings = plannedCheck(cfg, opts, out.Warnings)
		if out.Check != nil && !out.Check.Skipped {
			out.Check.Planned = true
		}
		out.CloseOrder = closeOrder(run, view, indexOf(issues))
		return nil
	})
	if err != nil || out.Outcome == featurerun.LandRefused {
		return out, err
	}
	// Outside the run's lock: a fetch may take a while.
	var conflicts []string
	for _, name := range slices.Sorted(maps.Keys(run.Repos)) {
		repo, warning, err := inspectRepo(ctx, run, name)
		if err != nil {
			return nil, err
		}
		if warning != "" {
			out.Warnings = append(out.Warnings, warning)
		}
		out.Repos[name] = repo
		if repo.Update == featurerun.UpdateConflict {
			conflicts = append(conflicts, name+": "+strings.Join(repo.Conflicts, ", "))
		}
	}
	if len(conflicts) > 0 {
		out.Outcome, out.Reason = featurerun.LandConflict, conflictReason(run, conflicts)
	}
	plannedHooks(cfg, out.Repos)
	if cfg.Push() {
		out.Warnings = append(out.Warnings, "projects.json sets land.push: the land pushes each merged default "+
			"branch to origin")
	}
	return out, nil
}

// plannedCheck is the check a land runs, not run yet.
func plannedCheck(cfg project.FeatureRunsConfig, opts service.FeatureLandOptions,
	warnings []string) (*featurerun.LandCheck, []string) {
	switch {
	case opts.NoCheck:
		return &featurerun.LandCheck{Command: cfg.Check, Skipped: true}, warnings
	case strings.TrimSpace(cfg.Check) == "":
		return nil, append(warnings, "no check runs: the project sets no feature_runs.check")
	}
	return &featurerun.LandCheck{Command: cfg.Check}, warnings
}

func indexOf(issues []beads.Issue) map[string]*beads.Issue {
	index := make(map[string]*beads.Issue, len(issues))
	for i := range issues {
		index[issues[i].ID] = &issues[i]
	}
	return index
}

func conflictReason(run *featurerun.Run, conflicts []string) string {
	return fmt.Sprintf("bringing the default branch into %s conflicts in %s. Nothing was changed%s. Run "+
		"`singl feature flow --run %s --update`, then land again", run.Branch, strings.Join(conflicts, "; "),
		mergedBefore(run), run.ID)
}

// mergedBefore says which repos an earlier land of a partial run merged
// already, for a reason, or "".
func mergedBefore(run *featurerun.Run) string {
	if merged := mergedRepos(run); len(merged) > 0 {
		return fmt.Sprintf(" (an earlier land merged %s, which stays merged)", strings.Join(merged, ", "))
	}
	return ""
}
