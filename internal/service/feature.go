package service

import (
	"context"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
)

// Feature run DTOs, aliased from internal/featurerun the way the beads ones
// alias internal/beads.
type (
	// FeatureStartOptions is what `feature start` takes.
	FeatureStartOptions = featurerun.StartOptions
	// FeatureStartResult is the answer to `feature start`.
	FeatureStartResult = featurerun.StartResult
	// FeatureStatus is the answer to `feature status`.
	FeatureStatus = featurerun.StatusResult
	// FeatureList is the answer to `feature list`.
	FeatureList = featurerun.ListResult
	// FeatureAbandonResult is the answer to `feature abandon`.
	FeatureAbandonResult = featurerun.AbandonResult
	// FeatureRunState is a run state.
	FeatureRunState = featurerun.State
	// FeatureProgress is what `feature wait` polls.
	FeatureProgress = featurerun.ProgressResult
	// FeatureLandOptions is what `feature land` takes.
	FeatureLandOptions = featurerun.LandOptions
	// FeatureLandResult is the answer to `feature land`.
	FeatureLandResult = featurerun.LandResult
)

// FeatureFlowResult is the answer to `feature flow`: the flow as recorded,
// like `flow start`'s, and what the daemon noticed on the way.
type FeatureFlowResult struct {
	Project  string   `json:"project"`
	BeadsDir string   `json:"beads_dir"`
	Flow     Flow     `json:"flow"`
	Warnings []string `json:"warnings"`
}

// FeatureService covers feature runs: one target bead and everything it
// needs, built on one workflow (docs/plans/beads-feature-runs.md). The daemon
// keeps the facts; it plans nothing.
//
// A verb that names a run takes a target only to check it: a project or repo
// that is not the run's is ErrInvalidRequest. An unknown run is ErrNotFound.
type FeatureService interface {
	// Start creates the workflow, claims the scope and records the run. It
	// needs a project or a repo of one. A start that fails leaves nothing
	// behind; when the undo itself fails, the error names the run that is
	// kept so that Abandon can finish it.
	Start(ctx context.Context, target BeadsTarget, opts FeatureStartOptions) (*FeatureStartResult, error)

	// Status brings the run up to date with bd, claiming and releasing as
	// the scope changed, and returns its graph.
	Status(ctx context.Context, target BeadsTarget, runID string) (*FeatureStatus, error)

	// List returns the runs as of their last update. It runs no bd. An
	// empty target and no states mean every run.
	List(ctx context.Context, target BeadsTarget, states []FeatureRunState) (*FeatureList, error)

	// Flow starts one flow for the beads beadIDs of the run. In req, Goal is
	// the extra instructions: the daemon builds the goal. An empty WorkDir
	// is the workflow dir; any other must be inside it. BeadID and IssueKey
	// are refused. ErrConflict when the run takes no flow now, has a flow at
	// work, or a bead is not ready.
	Flow(ctx context.Context, target BeadsTarget, runID string, beadIDs []string,
		req FlowStartRequest) (*FeatureFlowResult, error)

	// UpdateFlow starts an update flow of the run (plan section 6b): one
	// flow with no beads that brings the default branch into the run's
	// branch, resolves conflicts with the project's merge rules, and makes
	// the check pass. In req, Goal is the extra instructions.
	UpdateFlow(ctx context.Context, target BeadsTarget, runID string, req FlowStartRequest) (*FeatureFlowResult, error)

	// Land lands the run (plan section 3.6): update, check, merge into each
	// local default branch, close the beads, remove the workflow. A land
	// that does not land is an answer with its outcome, not an error. One
	// land per project runs at a time: another waits, or with NoWait is
	// ErrConflict. DryRun changes nothing but a fetch.
	Land(ctx context.Context, target BeadsTarget, runID string, opts FeatureLandOptions) (*FeatureLandResult, error)

	// Progress says whether the current flow of the run has ended and its
	// outcome is written, or what is awaited.
	Progress(ctx context.Context, target BeadsTarget, runID string) (*FeatureProgress, error)

	// Abandon releases the run's claims and ends it. The workflow is kept
	// unless removeWorkflow is set, which deletes the branch.
	Abandon(ctx context.Context, target BeadsTarget, runID string, removeWorkflow bool) (*FeatureAbandonResult, error)
}
