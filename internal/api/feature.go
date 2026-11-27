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
)

// FeatureStartRequest is the body for POST /api/feature/start.
type FeatureStartRequest struct {
	BeadsTarget
	Options FeatureStartOptions `json:"options"`
}

// FeatureRunRequest is the body for POST /api/feature/status. The target is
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
