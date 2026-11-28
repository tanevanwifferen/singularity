package local

// The steps of a land that change git: update, check and merge (plan section
// 3.6, steps 3, 5 and 6). Each saves the land record before it changes
// something, so that a restart can tell what happened.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/git"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// fetchTimeout bounds the fetch of a default branch before a land.
const fetchTimeout = time.Minute

// checkTail is how many lines of a failed check's output are kept.
const checkTail = 100

// errLandStopped means the land stopped; the run's record says why.
var errLandStopped = errors.New("the land stopped")

// errBranchMoved means the run's branch is not at the commit the check ran
// on.
var errBranchMoved = errors.New("the run's branch moved after the update")

// saveLand changes the run's record under its lock and stores it.
func (s *localFeatureService) saveLand(id string, change func(run *featurerun.Run)) error {
	return s.withRun(service.BeadsTarget{}, id, func(run *featurerun.Run) error {
		if run.Land == nil {
			return fmt.Errorf("feature run %s has no land record", id)
		}
		change(run)
		return s.runs.Put(run)
	})
}

// stopLand ends the land with outcome and reason: the run is land_failed.
// It returns errLandStopped, or the error of the save.
func (s *localFeatureService) stopLand(id string, outcome featurerun.LandOutcome, reason string) error {
	err := s.saveLand(id, func(run *featurerun.Run) {
		ended := s.now()
		run.State = featurerun.StateLandFailed
		run.Land.Outcome, run.Land.Error, run.Land.EndedAt = outcome, reason, &ended
	})
	if err != nil {
		return err
	}
	return errLandStopped
}

// landSteps runs the steps from the phase the land record is in, and
// answers what the record says at the end.
func (s *localFeatureService) landSteps(ctx context.Context, id string, cfg project.FeatureRunsConfig,
	opts service.FeatureLandOptions, warnings []string) (*service.FeatureLandResult, error) {
	steps := []struct {
		phase string
		do    func() error
	}{
		{featurerun.LandPhaseUpdate, func() error { return s.landUpdate(ctx, id, &warnings) }},
		{featurerun.LandPhaseCheck, func() error { return s.landCheck(ctx, id, cfg, opts, &warnings) }},
		{featurerun.LandPhaseMerge, func() error { return s.landMerge(ctx, id) }},
		{featurerun.LandPhaseClose, func() error { return s.landClose(ctx, id, &warnings) }},
		{featurerun.LandPhaseCleanup, func() error { return s.landCleanup(ctx, id) }},
	}
	run, _ := s.runs.Get(id)
	started := false
	for i, step := range steps {
		if !started && step.phase != run.Land.Phase {
			continue
		}
		started = true
		err := step.do()
		if errors.Is(err, errLandStopped) {
			break
		}
		if err != nil {
			// The record says how far it got; a new land goes on from there
			// or starts again.
			stopErr := s.stopLand(id, featurerun.LandMergeFailed, err.Error())
			if !errors.Is(stopErr, errLandStopped) {
				return nil, errors.Join(err, stopErr)
			}
			break
		}
		next := featurerun.LandPhaseDone
		if i+1 < len(steps) {
			next = steps[i+1].phase
		}
		if err := s.saveLand(id, func(run *featurerun.Run) { run.Land.Phase = next }); err != nil {
			return nil, err
		}
	}
	run, ok := s.runs.Get(id)
	if !ok {
		return nil, unknownRun(id)
	}
	out := landResultOf(run, false)
	out.Warnings = append(out.Warnings, warnings...)
	return out, nil
}

// inspectRepo says what the update step would do in one repo: nothing to
// land, up to date, a clean merge or a conflict. It fetches origin's default
// branch, when there is an origin, and changes nothing else.
func inspectRepo(ctx context.Context, run *featurerun.Run, name string) (*featurerun.LandRepo, string, error) {
	repo := run.Repos[name]
	out := &featurerun.LandRepo{BaseRef: repo.DefaultBranch}
	warning := ""
	if git.HasRemote(repo.Path, "origin") {
		if err := git.FetchBranch(repo.Path, "origin", repo.DefaultBranch, fetchTimeout); err != nil {
			warning = fmt.Sprintf("%s: could not fetch origin/%s: %v", name, repo.DefaultBranch, err)
		} else if behind, err := git.CountCommits(repo.Path, "refs/heads/"+repo.DefaultBranch,
			"refs/remotes/origin/"+repo.DefaultBranch); err == nil && behind > 0 {
			warning = fmt.Sprintf("%s: local %s is %d commit(s) behind origin/%s; the land goes into local %s and "+
				"pushes nothing", name, repo.DefaultBranch, behind, repo.DefaultBranch, repo.DefaultBranch)
		}
	}
	def, err := git.ResolveCommit(repo.Path, "refs/heads/"+repo.DefaultBranch)
	if err != nil {
		return nil, warning, fmt.Errorf("%s: the default branch %s: %w", name, repo.DefaultBranch, err)
	}
	feature, err := git.ResolveCommit(repo.Path, "refs/heads/"+run.Branch)
	if err != nil {
		return nil, warning, fmt.Errorf("%s: the run's branch %s: %w", name, run.Branch, err)
	}
	out.DefaultAtUpdate = def
	if has, err := git.IsAncestor(ctx, repo.Path, feature, def); err != nil {
		return nil, warning, err
	} else if has {
		out.Update = featurerun.UpdateNone
		return out, warning, nil
	}
	if has, err := git.IsAncestor(ctx, repo.Path, def, feature); err != nil {
		return nil, warning, err
	} else if has {
		out.Update = featurerun.UpdateUpToDate
		return out, warning, nil
	}
	conflicts, err := git.MergeTreeConflicts(ctx, repo.Path, feature, def)
	if err != nil {
		return nil, warning, err
	}
	out.Update, out.Conflicts = featurerun.UpdateWouldMerge, conflicts
	if len(conflicts) > 0 {
		out.Update = featurerun.UpdateConflict
	}
	return out, warning, nil
}

// landUpdate is step 3: bring each default branch into the run's branch. It
// first computes every merge without a worktree, so that a conflict anywhere
// changes nothing anywhere.
func (s *localFeatureService) landUpdate(ctx context.Context, id string, warnings *[]string) error {
	run, _ := s.runs.Get(id)
	inspected := map[string]*featurerun.LandRepo{}
	var conflicts, merges []string
	for _, name := range slices.Sorted(maps.Keys(run.Repos)) {
		if old := run.Land.Repos[name]; old != nil && old.Merge != nil && old.Merge.Merged {
			continue // an earlier land merged it
		}
		repo, warning, err := inspectRepo(ctx, run, name)
		if err != nil {
			return err
		}
		if warning != "" {
			*warnings = append(*warnings, warning)
		}
		inspected[name] = repo
		switch repo.Update {
		case featurerun.UpdateConflict:
			conflicts = append(conflicts, name+": "+strings.Join(repo.Conflicts, ", "))
		case featurerun.UpdateWouldMerge:
			merges = append(merges, name)
		}
	}
	err := s.saveLand(id, func(run *featurerun.Run) {
		maps.Copy(run.Land.Repos, inspected)
		// The merges below are the work of no flow (note 67).
		if len(merges) > 0 && len(conflicts) == 0 {
			run.LastFlow = featurerun.LandWorker
		}
	})
	if err != nil {
		return err
	}
	if len(conflicts) > 0 {
		return s.stopLand(id, featurerun.LandConflict, conflictReason(run, conflicts))
	}
	for _, name := range merges {
		repo := run.Repos[name]
		def := inspected[name].DefaultAtUpdate
		if err := s.saveLand(id, func(run *featurerun.Run) {
			run.Land.Repos[name].Update = featurerun.UpdateMerging
		}); err != nil {
			return err
		}
		message := fmt.Sprintf("Merge %s into %s\n\nThe update step of the land of feature run %s.",
			repo.DefaultBranch, run.Branch, run.ID)
		files, err := git.MergeIntoWorktree(ctx, repo.Worktree, def, message)
		if err != nil {
			outcome, reason := featurerun.LandMergeFailed, fmt.Sprintf("the update merge in %s failed and was "+
				"aborted: %v", name, err)
			if len(files) > 0 {
				outcome, reason = featurerun.LandConflict, conflictReason(run, []string{name + ": " + strings.Join(files, ", ")})
			}
			if saveErr := s.saveLand(id, func(run *featurerun.Run) {
				r := run.Land.Repos[name]
				r.Update, r.Conflicts, r.Error = featurerun.UpdateConflict, files, err.Error()
			}); saveErr != nil {
				return saveErr
			}
			return s.stopLand(id, outcome, reason)
		}
		head, _ := git.ResolveCommit(repo.Worktree, "HEAD")
		if err := s.saveLand(id, func(run *featurerun.Run) {
			r := run.Land.Repos[name]
			r.Update, r.UpdateCommit = featurerun.UpdateMerged, head
		}); err != nil {
			return err
		}
	}
	return nil
}

// landCheck is step 5: the project's check command, once, in the workflow
// dir, on the updated branch. It is read from projects.json now (plan
// section 5.2).
func (s *localFeatureService) landCheck(ctx context.Context, id string, cfg project.FeatureRunsConfig,
	opts service.FeatureLandOptions, warnings *[]string) error {
	check, more := plannedCheck(cfg, opts, nil)
	*warnings = append(*warnings, more...)
	if err := s.recordChecked(id); err != nil {
		return err
	}
	if check != nil && !check.Skipped {
		run, _ := s.runs.Get(id)
		runCheck(ctx, run.WorkflowDir, check, time.Duration(cfg.CheckTimeout())*time.Second)
	}
	if err := s.saveLand(id, func(run *featurerun.Run) { run.Land.Check = check }); err != nil {
		return err
	}
	if check == nil || check.Skipped || check.Exit == 0 && !check.TimedOut {
		return nil
	}
	what := fmt.Sprintf("exited %d", check.Exit)
	if check.TimedOut {
		what = fmt.Sprintf("did not end within %d s", cfg.CheckTimeout())
	}
	run, _ := s.runs.Get(id)
	return s.stopLand(id, featurerun.LandCheckFailed, fmt.Sprintf("the check `%s` %s on the updated branch; nothing "+
		"was merged%s. Fix it with `singl feature flow --run %s --update` (its goal has the output), then land again",
		check.Command, what, mergedBefore(run), run.ID))
}

// recordChecked records, for each repo that lands and is not merged, the
// tip of the run's branch that the check runs on (also with no check): the
// merge lands that commit or nothing.
func (s *localFeatureService) recordChecked(id string) error {
	run, _ := s.runs.Get(id)
	tips := map[string]string{}
	for name, lr := range run.Land.Repos {
		if !lr.Lands() || lr.Merge != nil && lr.Merge.Merged {
			continue
		}
		tip, err := git.ResolveCommit(run.Repos[name].Path, "refs/heads/"+run.Branch)
		if err != nil {
			return fmt.Errorf("%s: the run's branch %s: %w", name, run.Branch, err)
		}
		tips[name] = tip
	}
	return s.saveLand(id, func(run *featurerun.Run) {
		for name, tip := range tips {
			run.Land.Repos[name].Checked = tip
		}
	})
}

// runCheck runs the check command with sh in dir and fills in the result.
func runCheck(ctx context.Context, dir string, check *featurerun.LandCheck, timeout time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", check.Command)
	cmd.Dir = dir
	cmd.Env = os.Environ()
	// A child that keeps the output open after a kill must not hold the land.
	cmd.WaitDelay = 5 * time.Second
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	inGroup(cmd)
	started := time.Now()
	err := cmd.Run()
	check.DurationSecs = time.Since(started).Round(10 * time.Millisecond).Seconds()
	check.TimedOut = ctx.Err() == context.DeadlineExceeded
	var exit *exec.ExitError
	switch {
	case err == nil:
		return
	case errors.As(err, &exit):
		check.Exit = exit.ExitCode()
	default:
		check.Exit = -1
		output.WriteString("\n" + err.Error())
	}
	lines := strings.Split(strings.TrimRight(output.String(), "\n"), "\n")
	if len(lines) > checkTail {
		lines = lines[len(lines)-checkTail:]
	}
	check.Output = strings.Join(lines, "\n")
}

// landMerge is step 6: merge each repo into its default branch, with a
// compare-and-swap on the default branch. A default branch that moved since
// the update stops the land: the check did not test what would be merged.
// Every repo is verified before the first ref moves, so that a move during
// the check (the long step) stops the land with nothing merged; only a move
// in the few milliseconds between that and the last ref can still leave a
// land partial.
func (s *localFeatureService) landMerge(ctx context.Context, id string) error {
	run, _ := s.runs.Get(id)
	var names []string
	for _, name := range slices.Sorted(maps.Keys(run.Repos)) {
		if lr := run.Land.Repos[name]; lr.Lands() && (lr.Merge == nil || !lr.Merge.Merged) {
			names = append(names, name)
		}
	}
	for _, name := range names {
		if _, _, err := mergeReady(ctx, run, name, run.Land.Repos[name]); err != nil {
			return s.stopMerge(id, name, err)
		}
	}
	for _, name := range names {
		if err := s.mergeRepo(ctx, run, name, run.Land.Repos[name]); err != nil {
			return s.stopMerge(id, name, err)
		}
		run, _ = s.runs.Get(id)
	}
	return nil
}

// stopMerge ends a land whose merge of repo name failed with err.
func (s *localFeatureService) stopMerge(id, name string, err error) error {
	reason := fmt.Sprintf("%s: %v", name, err)
	if saveErr := s.saveLand(id, func(run *featurerun.Run) { run.Land.Repos[name].Error = err.Error() }); saveErr != nil {
		return saveErr
	}
	run, _ := s.runs.Get(id)
	outcome := featurerun.LandMergeFailed
	switch {
	case errors.Is(err, errBranchMoved):
		outcome = featurerun.LandBranchMoved
		reason += ". No check ran on that commit and no bead accounts for it: look at it (git log), " +
			"remove it or keep it, then land again to check and merge what the branch has then"
	case errors.Is(err, git.ErrRefMoved):
		outcome = featurerun.LandDefaultMoved
		reason += ". The default branch moved during the land; land again to update and check again"
	}
	if run.Land.AnyMerged() {
		outcome = featurerun.LandPartial
		reason += ". Other repos are merged already; land again to merge the rest (after a conflict or a " +
			"failed check there, an update flow fixes the repos that are not merged)"
	}
	return s.stopLand(id, outcome, reason)
}

// mergeReady checks that the default branch of repo name is still where
// the update saw it, and the run's branch at the commit the check ran on
// and containing the default branch. It answers both commits.
func mergeReady(ctx context.Context, run *featurerun.Run, name string,
	lr *featurerun.LandRepo) (before, feature string, err error) {
	repo := run.Repos[name]
	before, err = git.ResolveCommit(repo.Path, "refs/heads/"+repo.DefaultBranch)
	if err != nil {
		return "", "", err
	}
	if before != lr.DefaultAtUpdate {
		return "", "", fmt.Errorf("%w: %s is at %s, and the update brought in %s", git.ErrRefMoved,
			repo.DefaultBranch, short(before), short(lr.DefaultAtUpdate))
	}
	feature, err = git.ResolveCommit(repo.Path, "refs/heads/"+run.Branch)
	if err != nil {
		return "", "", err
	}
	if feature != lr.Checked {
		return "", "", fmt.Errorf("%w: %s is at %s, and the check ran on %s", errBranchMoved, run.Branch,
			short(feature), short(lr.Checked))
	}
	if has, err := git.IsAncestor(ctx, repo.Path, before, feature); err != nil || !has {
		return "", "", errors.Join(fmt.Errorf("the branch %s does not contain %s", run.Branch, repo.DefaultBranch), err)
	}
	return before, feature, nil
}

// mergeRepo merges the run's branch into the default branch of one repo,
// only when the branch is still at the commit the check ran on. The new
// commit is built without a worktree (the update made the default
// branch part of the branch, so it cannot conflict) and recorded; then the
// default branch moves, only if it is still where the update saw it. Where
// it is checked out, its index and files move with it.
func (s *localFeatureService) mergeRepo(ctx context.Context, run *featurerun.Run, name string,
	lr *featurerun.LandRepo) error {
	repo := run.Repos[name]
	ref := "refs/heads/" + repo.DefaultBranch
	before, feature, err := mergeReady(ctx, run, name, lr)
	if err != nil {
		return err
	}
	style := run.Land.MergeStyle
	tip := feature
	switch style {
	case project.MergeStyleMerge:
		tip, err = git.CommitTree(ctx, repo.Path, feature, []string{before, feature}, mergeMessage(run, repo, style))
	case project.MergeStyleSquash:
		tip, err = git.CommitTree(ctx, repo.Path, feature, []string{before}, mergeMessage(run, repo, style))
	}
	if err != nil {
		return err
	}
	where, err := git.CheckedOutAt(ctx, repo.Path, repo.DefaultBranch)
	if err != nil {
		return err
	}
	merge := &featurerun.LandMerge{Style: style, Commit: tip, DefaultBefore: before, Feature: feature, CheckedOut: where}
	if err := s.saveLand(run.ID, func(run *featurerun.Run) { run.Land.Repos[name].Merge = merge }); err != nil {
		return err
	}
	if where == "" {
		err = git.UpdateRef(ctx, repo.Path, ref, tip, before, fmt.Sprintf("singl feature land %s (%s)", run.ID, style))
	} else {
		err = git.FastForwardCheckout(ctx, where, repo.DefaultBranch, before, tip)
	}
	if err != nil {
		return err
	}
	if err := s.saveLand(run.ID, func(run *featurerun.Run) { run.Land.Repos[name].Merge.Merged = true }); err != nil {
		// The ref moved: a restart reads that from git.
		log.Printf("feature runs: %s: %s is merged, but the record could not be saved: %v", run.ID, name, err)
		return err
	}
	return nil
}

func mergeMessage(run *featurerun.Run, repo featurerun.Repo, style string) string {
	var beadIDs []string
	for _, id := range slices.SortedFunc(maps.Keys(run.Beads), beads.CompareIDs) {
		if run.Beads[id].Done() {
			beadIDs = append(beadIDs, id)
		}
	}
	title := fmt.Sprintf("Merge branch '%s' into %s", run.Branch, repo.DefaultBranch)
	if style == project.MergeStyleSquash {
		title = fmt.Sprintf("%s (squash of branch '%s')", run.Target, run.Branch)
	}
	body := fmt.Sprintf("Feature run %s, target %s.", run.ID, run.Target)
	if len(beadIDs) > 0 {
		body += "\nBeads: " + strings.Join(beadIDs, ", ") + "."
	}
	return title + "\n\n" + body + "\n"
}

func short(hash string) string {
	if len(hash) > 12 {
		return hash[:12]
	}
	return hash
}
