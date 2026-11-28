package local

// `feature flow --update` (plan section 6b): a flow with no beads that brings
// the default branch into the run's branch, and the house rules that every
// flow of a run gets (plan section 5.2).

import (
	"context"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/beadsync"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// maxHouseRulesFile bounds the house_rules_file that goes into every goal.
const maxHouseRulesFile = 256 << 10

// UpdateFlow starts an update flow of a run.
func (s *localFeatureService) UpdateFlow(ctx context.Context, target service.BeadsTarget, runID string,
	req service.FlowStartRequest) (*service.FeatureFlowResult, error) {
	if err := s.available(ctx); err != nil {
		return nil, err
	}
	if s.flows == nil {
		return nil, service.ErrUnavailable
	}
	if req.BeadID != "" || req.IssueKey != "" {
		return nil, invalidBeads("an update flow has no bead and no Jira issue")
	}
	var out *service.FeatureFlowResult
	err := s.withRun(target, runID, func(run *featurerun.Run) error {
		if err := s.working(run, true); err != nil {
			return err
		}
		if err := s.busy(run, ""); err != nil {
			return err
		}
		var err error
		out, err = s.startUpdateFlow(context.WithoutCancel(ctx), run, req)
		return err
	})
	return out, err
}

func (s *localFeatureService) startUpdateFlow(ctx context.Context, run *featurerun.Run,
	req service.FlowStartRequest) (*service.FeatureFlowResult, error) {
	view, _, err := s.syncListing(ctx, run)
	if err != nil {
		return nil, err
	}
	switch run.State {
	case featurerun.StateActive, featurerun.StateWaiting, featurerun.StateStopped, featurerun.StateReadyToLand,
		featurerun.StateLandFailed:
	default:
		return nil, conflictf("feature run %s is %s: it takes no update flow", run.ID, run.State)
	}
	cfg, err := s.proj.featureRuns(service.ProjectHandle(run.Project))
	if err != nil {
		return nil, err
	}
	if req.WorkDir = strings.TrimSpace(req.WorkDir); req.WorkDir == "" {
		req.WorkDir = run.WorkflowDir
	}
	if !run.Holds(req.WorkDir) {
		return nil, invalidBeads("work_dir %s is not in the workflow of feature run %s, which is %s",
			req.WorkDir, run.ID, run.WorkflowDir)
	}
	rules, warnings := houseRules(run, cfg)
	spec := flow.UpdateGoalSpec{RunID: run.ID, Branch: run.Branch, Target: run.Target, MergeRules: cfg.MergeRules,
		Check: cfg.Check, LastLand: lastLand(run), Rules: rules, Extra: req.Goal}
	if view != nil {
		for _, b := range view.Beads {
			if b.ID == run.Target {
				spec.TargetTitle = b.Title
			}
		}
	}
	moved, merged := defaultMoved(run), mergedRepos(run)
	for _, name := range slices.Sorted(maps.Keys(run.Repos)) {
		repo := run.Repos[name]
		spec.Repos = append(spec.Repos, flow.UpdateRepo{Name: name, Worktree: repo.Worktree,
			DefaultBranch: repo.DefaultBranch, Behind: moved[name], Merged: slices.Contains(merged, name)})
	}
	if dirty := dirtyRepos(ctx, run); len(dirty) > 0 {
		warnings = append(warnings, fmt.Sprintf("the tree has uncommitted changes in %s from earlier work: the "+
			"commit step of the update flow commits whatever is in it", strings.Join(dirty, ", ")))
	}

	req.Goal = flow.UpdateGoal(spec)
	req.RunID, req.BeadIDs, req.BeadsDir, req.Project = run.ID, nil, run.BeadsDir, ""
	req.BeadHeads = beadsync.RunHeads(ctx, worktrees(run))
	if strings.TrimSpace(req.Title) == "" {
		req.Title = run.ID + ": update from the default branch"
	}
	f, err := s.flows.Start(req)
	if err != nil {
		return nil, mapFlowErr(err)
	}
	addFlow(run, f)
	// A fix flow takes a land_failed run back (plan section 2.5); the
	// sync below sets the state the graph gives.
	run.State = featurerun.StateActive
	if err := s.runs.Put(run); err != nil {
		return nil, fmt.Errorf("recording flow %s on run %s: %w", f.ID, run.ID, err)
	}
	if _, err := s.sync(ctx, run); err != nil {
		log.Printf("feature runs: %s: after update flow %s: %v", run.ID, f.ID, err)
	}
	return &service.FeatureFlowResult{Project: run.Project, BeadsDir: run.BeadsDir, Flow: f,
		Warnings: append([]string{}, warnings...)}, nil
}

// lastLand says how the last land of the run failed, for the goal of an
// update flow, or "".
func lastLand(run *featurerun.Run) string {
	l := run.Land
	if l == nil || run.State != featurerun.StateLandFailed {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "It ended %s: %s\n", l.Outcome, l.Error)
	for _, name := range slices.Sorted(maps.Keys(l.Repos)) {
		r := l.Repos[name]
		if len(r.Conflicts) > 0 {
			fmt.Fprintf(&b, "\nConflicts in %s: %s\n", name, strings.Join(r.Conflicts, ", "))
		}
		for _, h := range r.Hooks {
			if h.Failed() {
				fmt.Fprintf(&b, "\nThe pre-land hook %s (%s) failed in %s (exit %d); its output ends with:\n\n```\n%s\n```\n",
					h.Name, h.Kind, name, h.Exit, h.Output)
			}
		}
	}
	if c := l.Check; c != nil && c.Output != "" {
		fmt.Fprintf(&b, "\nThe output of `%s` ends with:\n\n```\n%s\n```\n", c.Command, c.Output)
	}
	return b.String()
}

// houseRules joins the house rules of a run's flows, in the order of plan
// section 5.2: the project's house_rules, its house_rules_file (read from
// the main checkout, so that a flow cannot change its own rules), and the
// run's --rules-file. The flow's --prompt comes after them in the goal.
// warnings say what could not be read.
func houseRules(run *featurerun.Run, cfg project.FeatureRunsConfig) (string, []string) {
	var parts, warnings []string
	if text := strings.TrimSpace(cfg.HouseRules); text != "" {
		parts = append(parts, text)
	}
	if file := strings.TrimSpace(cfg.HouseRulesFile); file != "" {
		path := file
		if strings.HasPrefix(path, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				path = filepath.Join(home, path[2:])
			}
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(mainRoot(run), path)
		}
		data, err := os.ReadFile(path)
		switch {
		case err != nil:
			warnings = append(warnings, fmt.Sprintf("feature_runs.house_rules_file %s: %v", file, err))
		case len(data) > maxHouseRulesFile:
			warnings = append(warnings, fmt.Sprintf("feature_runs.house_rules_file %s is %d bytes, over the limit "+
				"of %d: it is left out", file, len(data), maxHouseRulesFile))
		case strings.TrimSpace(string(data)) != "":
			parts = append(parts, strings.TrimSpace(string(data)))
		}
	}
	if text := strings.TrimSpace(run.Rules); text != "" {
		parts = append(parts, text)
	}
	return strings.Join(parts, "\n\n"), warnings
}

// mainRoot is the directory of the main checkouts that the run's workflow
// dir stands for: a relative house_rules_file is read there. It is found by
// taking a worktree's place in the workflow dir off its repo's main path.
func mainRoot(run *featurerun.Run) string {
	names := slices.Sorted(maps.Keys(run.Repos))
	for _, name := range names {
		repo := run.Repos[name]
		rel, err := filepath.Rel(run.WorkflowDir, repo.Worktree)
		if err != nil || !featurerun.Within(repo.Worktree, run.WorkflowDir) {
			continue
		}
		root := filepath.Clean(repo.Path)
		ok := true
		for _, part := range slices.Backward(strings.Split(rel, string(filepath.Separator))) {
			if part == "." {
				continue
			}
			if filepath.Base(root) != part {
				ok = false
				break
			}
			root = filepath.Dir(root)
		}
		if ok {
			return root
		}
	}
	if len(names) > 0 {
		return run.Repos[names[0]].Path
	}
	return run.WorkflowDir
}

// mergedRepos are the repos that a land of the run merged, sorted.
func mergedRepos(run *featurerun.Run) []string {
	var merged []string
	if run.Land == nil {
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(run.Land.Repos)) {
		if m := run.Land.Repos[name].Merge; m != nil && m.Merged {
			merged = append(merged, name)
		}
	}
	return merged
}

// landMergedNote is why a run whose land merged a part takes no flow of
// this kind, or "". While repos are left to merge, an update flow fixes a
// conflict or a failed check in them (its goal tells the agent to leave the
// merged repos alone, and a land refuses a commit there); a bead flow takes
// no turn, as its beads are done and in part merged. When every repo is
// merged, only the close is left and no flow runs.
func landMergedNote(run *featurerun.Run, update bool) string {
	if run.Land == nil || run.State.Terminal() || !run.Land.AnyMerged() {
		return ""
	}
	merged := strings.Join(mergedRepos(run), ", ")
	switch {
	case update && !run.Land.Merged():
		return ""
	case update:
		return fmt.Sprintf("feature run %s is merged into every default branch already (%s); it takes no flow. "+
			"Land again to close its beads (singl feature land --run %s)", run.ID, merged, run.ID)
	}
	return fmt.Sprintf("feature run %s is merged into the default branch of %s already; it takes no bead flow. "+
		"Land again to finish (singl feature land --run %s); when that land stops with a conflict or a failed "+
		"check, `singl feature flow --run %s --update` fixes the repos that are not merged", run.ID, merged,
		run.ID, run.ID)
}
