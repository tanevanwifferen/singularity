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
	// FeatureListEntry is one run of `feature list`.
	FeatureListEntry = featurerun.ListEntry
	// FeatureRunInfo is the run of an answer.
	FeatureRunInfo = featurerun.Info
	// FeatureStatusBead is one bead of `feature status`.
	FeatureStatusBead = featurerun.StatusBead
	// FeatureFlowInfo is one flow of a run.
	FeatureFlowInfo = featurerun.FlowInfo
	// FeatureLand is the record of the last land of a run.
	FeatureLand = featurerun.Land
	// FeatureCommandRun is one run of a setup or a teardown.
	FeatureCommandRun = featurerun.CommandRun
	// FeatureLandRepo is one repo of a land.
	FeatureLandRepo = featurerun.LandRepo
	// FeatureLandHookResult is one pre-land hook in one repo.
	FeatureLandHookResult = featurerun.LandHookResult
	// FeatureLandHeadMove is a worktree whose HEAD a hook moved.
	FeatureLandHeadMove = featurerun.HeadMove
	// FeatureLandCheck is the check command of a land.
	FeatureLandCheck = featurerun.LandCheck
	// FeatureRuntime is what a run has of the project's runtime block.
	FeatureRuntime = featurerun.Runtime
	// FeatureNext lists the beads to look at for the next step.
	FeatureNext = featurerun.Next
	// FeatureScopeChange is a bead that joined or left the scope.
	FeatureScopeChange = featurerun.ScopeChange
	// FeatureProgressCount counts the beads that are a run's own work.
	FeatureProgressCount = featurerun.Progress
)

// FeatureNoteCarried marks a bead that left the scope after its work was
// done on the branch; it lands with the branch.
const FeatureNoteCarried = featurerun.NoteCarried

// The run states, mirroring internal/featurerun.
const (
	FeatureActive      = featurerun.StateActive
	FeatureWaiting     = featurerun.StateWaiting
	FeatureStopped     = featurerun.StateStopped
	FeatureReadyToLand = featurerun.StateReadyToLand
	FeatureLanding     = featurerun.StateLanding
	FeatureLandFailed  = featurerun.StateLandFailed
	FeatureLanded      = featurerun.StateLanded
	FeatureAbandoned   = featurerun.StateAbandoned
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
