package local

// `feature start` (plan section 3.2): the checks, the workflow, the claims
// and the record. A start that fails leaves nothing behind.

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// maxSlug bounds the title part of a default branch name.
const maxSlug = 40

// runBranch is the branch of a run by the project's branch_template, or the
// built-in feat/{target}-{slug}. {slug} is the target's title, cut at 40
// characters; where it is empty, the "-" or "/" before it goes too.
func runBranch(template, target, title string) string {
	if template == "" {
		template = project.DefaultBranchTemplate
	}
	slug := project.SlugifyForPath(title)
	if len(slug) > maxSlug {
		slug = strings.TrimRight(slug[:maxSlug], "-")
	}
	if slug == "" {
		for _, sep := range []string{"-{slug}", "_{slug}", "/{slug}", "{slug}"} {
			template = strings.ReplaceAll(template, sep, "")
		}
	}
	return strings.NewReplacer("{target}", target, "{slug}", slug).Replace(template)
}

func checkBranchName(branch string) error {
	if strings.HasPrefix(branch, "-") || exec.Command("git", "check-ref-format", "refs/heads/"+branch).Run() != nil {
		return invalidBeads("%q is not a valid branch name; pass another with --branch", branch)
	}
	return nil
}

// Start creates a feature run.
func (s *localFeatureService) Start(ctx context.Context, target service.BeadsTarget,
	opts service.FeatureStartOptions) (*service.FeatureStartResult, error) {
	if err := s.available(ctx); err != nil {
		return nil, err
	}
	if !beads.ValidID(opts.Target) {
		return nil, invalidBeads("a target bead is required, got %q", opts.Target)
	}
	res, ws, err := s.beads.one(ctx, target, opts.Target)
	if err != nil {
		return nil, err
	}
	if res.Project == "" {
		return nil, invalidBeads("a feature run needs a configured project, and %s belongs to none", res.Repo)
	}

	defer s.lock(ws.BeadsDir)()
	// Once something is written, the run is recorded or all of it undone,
	// whether or not the caller is still there.
	ctx = context.WithoutCancel(ctx)
	issues, index, err := s.listing(ctx, ws.BeadsDir)
	if err != nil {
		return nil, err
	}
	graph, err := beads.BuildGraph(issues, opts.Target, beads.GraphOptions{AllStates: true})
	var cycle *beads.CycleError
	switch {
	case errors.As(err, &cycle):
		return nil, errFromSentinel{sentinel: service.ErrConflict, original: err}
	case err != nil:
		return nil, mapBeadsErr(err)
	}
	if err := s.checkStart(ws.BeadsDir, graph, index[opts.Target], opts); err != nil {
		return nil, err
	}
	cfg, err := s.proj.featureRuns(service.ProjectHandle(res.Project))
	if err != nil {
		return nil, err
	}
	branch := opts.Branch
	if branch == "" {
		branch = runBranch(cfg.BranchTemplate, opts.Target, index[opts.Target].Title)
	}
	if err := checkBranchName(branch); err != nil {
		return nil, err
	}

	handle := service.ProjectHandle(res.Project)
	wf, err := s.proj.createRunWorkflow(handle, branch, opts.BaseDir)
	if err != nil {
		return nil, err
	}
	run := s.newRun(res.Project, ws.BeadsDir, wf, graph, opts)
	run.Settings = &featurerun.Settings{MergeStyle: cfg.MergeStyle()}
	if err := s.runs.Put(run); err != nil {
		s.runs.Delete(run.ID)
		return nil, errors.Join(err, s.proj.discardWorkflow(handle, wf))
	}

	result := &service.FeatureStartResult{
		Project: res.Project, BeadsDir: ws.BeadsDir,
		Claimed: []string{}, NotClaimed: []featurerun.NotClaimed{}, Warnings: []beads.GraphWarning{},
	}
	for _, id := range slices.SortedFunc(slices.Values(scopeIDs(graph)), beads.CompareIDs) {
		ok, why := beads.Claimable(index[id])
		switch {
		case ok:
			if err := s.claim(ctx, run, index[id]); err != nil {
				return nil, s.undoStart(ctx, run, wf, err)
			}
			result.Claimed = append(result.Claimed, id)
		case index[id].Status != "closed":
			result.NotClaimed = append(result.NotClaimed, featurerun.NotClaimed{Bead: id, Why: why})
		}
	}
	view, err := featurerun.Derive(run, issues)
	if err == nil {
		run.State, run.Progress = view.State, view.Progress
		err = s.runs.Put(run)
	}
	if err != nil {
		return nil, s.undoStart(ctx, run, wf, err)
	}

	result.Run = run.Info()
	result.Warnings = append(result.Warnings, baseWarnings(wf)...)
	for _, w := range view.Graph.Warnings {
		// not_claimed has these already, with the reason.
		if w.Code != beads.WarnDecisionOpen && w.Code != featurerun.WarnNotClaimed {
			result.Warnings = append(result.Warnings, w)
		}
	}
	return result, nil
}

func scopeIDs(graph *beads.Graph) []string {
	out := make([]string, len(graph.Beads))
	for i, b := range graph.Beads {
		out[i] = b.ID
	}
	return out
}

// checkStart refuses a start that must not happen. It changes nothing.
func (s *localFeatureService) checkStart(beadsDir string, graph *beads.Graph, target *beads.Issue,
	opts service.FeatureStartOptions) error {
	if run, ok := s.runs.ForTarget(beadsDir, target.ID); ok {
		return conflictf("target %s is the target of feature run %s already (see `singl feature status --run %s`)",
			target.ID, run.ID, run.ID)
	}
	if ok, why := beads.Claimable(target); !ok {
		return conflictf("target %s cannot be claimed: %s", target.ID, why)
	}
	if opts.NoOverlap && len(graph.Overlaps) > 0 {
		held := make([]string, len(graph.Overlaps))
		for i, o := range graph.Overlaps {
			held[i] = fmt.Sprintf("%s (run %s)", o.Bead, o.Run)
		}
		return conflictf("--no-overlap: other runs hold %s", strings.Join(held, ", "))
	}
	return nil
}

func (s *localFeatureService) newRun(projectHandle, beadsDir string, wf *service.FeatureWorkflow,
	graph *beads.Graph, opts service.FeatureStartOptions) *featurerun.Run {
	now := s.now()
	run := &featurerun.Run{
		ID: s.runs.NextID(), Project: projectHandle, Target: opts.Target, BeadsDir: beadsDir,
		Branch: wf.BranchName, WorkflowDir: wf.WorkflowDir(),
		Repos: map[string]featurerun.Repo{}, Base: map[string]featurerun.Base{},
		State: featurerun.StateActive, Beads: map[string]*featurerun.Bead{},
		Flows: []string{}, ScopeLog: []featurerun.ScopeChange{}, Rules: opts.Rules, CreatedAt: now,
	}
	for name, wr := range wf.Repos {
		branch := wr.DefaultBranch
		if branch == "" {
			branch = "main"
		}
		run.Repos[name] = featurerun.Repo{Path: wr.OriginalPath, Worktree: wr.WorktreePath, DefaultBranch: branch}
		run.Base[name] = featurerun.Base{Ref: wr.BaseRef, Commit: wr.BaseCommit}
	}
	for _, b := range graph.Beads {
		run.Beads[b.ID] = &featurerun.Bead{AddedAt: now, AddedBy: featurerun.AddedByStart}
	}
	return run
}

// baseWarnings are what the workflow create said about the commits the
// branches were cut from.
func baseWarnings(wf *service.FeatureWorkflow) []beads.GraphWarning {
	var out []beads.GraphWarning
	for name, wr := range wf.Repos {
		if wr.Warning != "" {
			out = append(out, beads.GraphWarning{Code: "base", Detail: name + ": " + wr.Warning})
		}
	}
	slices.SortFunc(out, func(a, b beads.GraphWarning) int { return strings.Compare(a.Detail, b.Detail) })
	return out
}

// undoStart releases every claim of a start that failed, removes its
// workflow and forgets the run, and returns the cause. Claims left in bd
// without a record would be held for good, so when any part of the undo
// fails the run is kept for `feature abandon` to finish.
func (s *localFeatureService) undoStart(ctx context.Context, run *featurerun.Run,
	wf *service.FeatureWorkflow, cause error) error {
	if errors.Is(cause, beads.ErrGuard) {
		cause = errFromSentinel{sentinel: service.ErrConflict, original: cause}
	} else {
		cause = mapBeadsErr(cause)
	}
	run.Releasing = true
	if err := s.runs.Put(run); err != nil {
		cause = errors.Join(cause, err)
	}
	_, problems := s.releaseAll(ctx, run)
	if problems == nil {
		problems = s.proj.discardWorkflow(service.ProjectHandle(run.Project), wf)
	}
	if problems == nil {
		problems = s.runs.Delete(run.ID)
	}
	if problems == nil {
		return cause
	}
	run.ReleaseError = problems.Error()
	saveErr := s.runs.Put(run)
	return errors.Join(fmt.Errorf("%w\nthe undo of this start is incomplete, so feature run %s is kept: "+
		"finish it with `singl feature abandon --run %s --remove-workflow`", cause, run.ID, run.ID),
		problems, saveErr)
}
