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
)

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

	// Abandon releases the run's claims and ends it. The workflow is kept
	// unless removeWorkflow is set, which deletes the branch.
	Abandon(ctx context.Context, target BeadsTarget, runID string, removeWorkflow bool) (*FeatureAbandonResult, error)
}
