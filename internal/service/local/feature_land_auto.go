package local

// The push of a land (plan section 3.6, step 7: only when land.push says
// so) and the land that the daemon starts by itself (land.auto, "merge when
// green", decision 7).

import (
	"context"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/git"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// pushTimeout bounds the push of one default branch.
const pushTimeout = 2 * time.Minute

// landPush is step 7: each default branch that this run merged goes to
// origin, as the commit the land made, never by force. It runs only when
// projects.json says land.push now. A repo whose origin has that commit
// already counts as pushed.
func (s *localFeatureService) landPush(ctx context.Context, id string, cfg project.FeatureRunsConfig) error {
	if !cfg.Push() {
		return nil
	}
	if err := s.saveLand(id, func(run *featurerun.Run) { run.Land.Push = true }); err != nil {
		return err
	}
	run, _ := s.runs.Get(id)
	var failed []string
	for _, name := range slices.Sorted(maps.Keys(run.Land.Repos)) {
		lr := run.Land.Repos[name]
		if lr.Merge == nil || !lr.Merge.Merged || lr.Pushed {
			continue
		}
		err := pushMerge(ctx, run.Repos[name], lr.Merge.Commit)
		if saveErr := s.saveLand(id, func(run *featurerun.Run) {
			r := run.Land.Repos[name]
			r.Pushed, r.PushError = err == nil, ""
			if err != nil {
				r.PushError = err.Error()
			}
		}); saveErr != nil {
			return saveErr
		}
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", name, err))
		}
	}
	if len(failed) == 0 {
		return nil
	}
	return s.stopLand(id, featurerun.LandPushFailed, "everything is merged into the local default branches, but "+
		"the push to origin failed: "+strings.Join(failed, "; ")+". Nothing is forced: when origin has commits "+
		"that the merge lacks, bring them into the local default branch and push it yourself; then land again, "+
		"which pushes what origin lacks and closes the beads")
}

// pushMerge pushes commit to the default branch of repo on origin, unless
// origin has it already.
func pushMerge(ctx context.Context, repo featurerun.Repo, commit string) error {
	if !git.HasRemote(repo.Path, "origin") {
		return fmt.Errorf("the repo has no remote origin")
	}
	if err := git.FetchBranch(repo.Path, "origin", repo.DefaultBranch, fetchTimeout); err == nil {
		if has, err := git.IsAncestor(ctx, repo.Path, commit, "refs/remotes/origin/"+repo.DefaultBranch); err == nil && has {
			return nil
		}
	}
	return git.PushCommit(ctx, repo.Path, "origin", commit, repo.DefaultBranch, pushTimeout)
}

// autoLand says whether the daemon lands run by itself, or why not: the
// run must be ready_to_land (every bead done), the project or the run must
// ask for it, and a check must be configured, as "green" needs a check.
func autoLand(run *featurerun.Run, cfg project.FeatureRunsConfig) (bool, string) {
	asked := cfg.AutoLand() || run.Settings != nil && run.Settings.AutoLand
	switch {
	case !asked || run.State != featurerun.StateReadyToLand || run.Releasing:
		return false, ""
	case strings.TrimSpace(cfg.Check) == "":
		return false, "land.auto is set, but the project sets no feature_runs.check, and a land by itself " +
			"needs a green check: land it with `singl feature land --run " + run.ID + "`"
	}
	return true, ""
}

// autoLands starts, per project, a goroutine that lands, one after the
// other, each run that is ready_to_land and whose project (or start) asks
// for it. So a long check of one project (check_timeout_secs) holds up
// neither the sweep nor the lands of other projects. A project whose auto
// lands still run from an earlier sweep, or whose land lock is held, is left
// for the next sweep. A land that fails leaves the run land_failed, and the
// daemon does not try again: a run is landed by itself again only after it
// is ready_to_land again (an update flow). A refusal changes nothing, so
// the next sweep tries again.
func (s *localFeatureService) autoLands(ctx context.Context) {
	due := map[string][]*featurerun.Run{}
	var projects []string
	for _, listed := range s.runs.List() {
		if listed.State != featurerun.StateReadyToLand {
			s.autoLogged.Delete(listed.ID)
			continue
		}
		cfg, err := s.proj.featureRuns(service.ProjectHandle(listed.Project))
		why := ""
		if err != nil {
			why = err.Error()
		}
		ok, reason := autoLand(listed, cfg)
		if why == "" {
			why = reason
		}
		if ok && why == "" {
			if _, seen := due[listed.Project]; !seen {
				projects = append(projects, listed.Project)
			}
			due[listed.Project] = append(due[listed.Project], listed)
			continue
		}
		s.logAuto(listed.ID, why)
	}
	for _, p := range projects {
		if _, busy := s.autoBusy.LoadOrStore(p, true); busy {
			continue
		}
		s.background.Add(1)
		go func(runs []*featurerun.Run) {
			defer s.background.Done()
			defer s.autoBusy.Delete(p)
			for _, listed := range runs {
				if ctx.Err() != nil {
					return
				}
				cfg, err := s.proj.featureRuns(service.ProjectHandle(listed.Project))
				why := ""
				if err != nil {
					why = err.Error()
				} else {
					why = s.autoLandOne(ctx, listed, cfg)
				}
				s.logAuto(listed.ID, why)
			}
		}(due[p])
	}
}

// WaitAutoLands waits until the auto lands and the teardowns that a sweep
// started have ended (tests; a stop of the daemon leaves a land to the
// recovery of a land, and a teardown to the next sweep, note 102).
func (s *localFeatureService) WaitAutoLands() { s.background.Wait() }

// logAuto logs why run id is not landed by itself, when that changes.
func (s *localFeatureService) logAuto(id, why string) {
	if previous, _ := s.autoLogged.Swap(id, why); why != "" && previous != why {
		log.Printf("feature runs: %s is not landed by itself: %s", id, why)
	}
}

// autoLandOne lands one run as `feature land` does, and says why it did
// not, or "".
func (s *localFeatureService) autoLandOne(ctx context.Context, listed *featurerun.Run,
	cfg project.FeatureRunsConfig) string {
	release, err := s.landLock(ctx, listed.Project, true)
	if err != nil {
		return ""
	}
	defer release()
	s.landing.Store(listed.ID, true)
	defer s.landing.Delete(listed.ID)
	res, err := s.land(context.WithoutCancel(ctx), listed.ID, cfg, service.FeatureLandOptions{}, true)
	switch {
	case err != nil:
		return err.Error()
	case res.Outcome == featurerun.LandRefused:
		return "refused: " + res.Reason
	case !res.Outcome.Success():
		log.Printf("feature runs: %s: the land by itself ended %s: %s", listed.ID, res.Outcome, res.Reason)
	default:
		log.Printf("feature runs: %s landed by itself", listed.ID)
	}
	return ""
}
