package api

import "gitlab.com/tanevanwifferen1/singularity/internal/service"

// Feature run DTOs, aliased through internal/service.
type (
	FeatureStartResult   = service.FeatureStartResult
	FeatureStatus        = service.FeatureStatus
	FeatureList          = service.FeatureList
	FeatureAbandonResult = service.FeatureAbandonResult
	FeatureRunState      = service.FeatureRunState
	FeatureStartOptions  = service.FeatureStartOptions
	FeatureFlowResult    = service.FeatureFlowResult
	FeatureProgress      = service.FeatureProgress
)

// FeatureFlowRequest is the body for POST /api/feature/flow. Flow is a flow
// start whose goal is the extra instructions; its work_dir is optional.
type FeatureFlowRequest struct {
	BeadsTarget
	Run   string           `json:"run"`
	Beads []string         `json:"beads"`
	Flow  FlowStartRequest `json:"flow"`
}

// FeatureStartRequest is the body for POST /api/feature/start.
type FeatureStartRequest struct {
	BeadsTarget
	Options FeatureStartOptions `json:"options"`
}

// FeatureRunRequest is the body for POST /api/feature/status and
// /api/feature/progress. The target is
// optional; when set it must be the run's project.
type FeatureRunRequest struct {
	BeadsTarget
	Run string `json:"run"`
}

// FeatureListRequest is the body for POST /api/feature/list. An empty target
// and no states list every run.
type FeatureListRequest struct {
	BeadsTarget
	States []FeatureRunState `json:"states,omitempty"`
}

// FeatureAbandonRequest is the body for POST /api/feature/abandon.
type FeatureAbandonRequest struct {
	BeadsTarget
	Run            string `json:"run"`
	RemoveWorkflow bool   `json:"remove_workflow,omitempty"`
}
