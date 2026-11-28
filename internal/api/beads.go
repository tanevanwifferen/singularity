package api

import "gitlab.com/tanevanwifferen1/singularity/internal/service"

// Beads DTOs. The domain types are aliased through internal/service, as the
// Jira ones are.
type (
	BeadsIssue        = service.BeadsIssue
	BeadsComment      = service.BeadsComment
	BeadsState        = service.BeadsState
	BeadsWorkspace    = service.BeadsWorkspace
	BeadsResolution   = service.BeadsResolution
	BeadsProjectState = service.BeadsProjectState
	BeadsStatus       = service.BeadsStatus
	BeadsResult       = service.BeadsResult
	BeadsListFilter   = service.BeadsListFilter
	BeadsCreateSpec   = service.BeadsCreateSpec
	BeadsUpdateSpec   = service.BeadsUpdateSpec
	BeadsInitResult   = service.BeadsInitResult
	BeadsGraph        = service.BeadsGraph
	BeadsGraphBead    = service.BeadsGraphBead
	BeadsGraphOptions = service.BeadsGraphOptions
	// BeadsTarget is {project, repo}; every beads request embeds it.
	BeadsTarget = service.BeadsTarget
)

// BeadsStatesResponse is the body for GET /api/beads/states.
type BeadsStatesResponse struct {
	Projects []BeadsProjectState `json:"projects"`
}

// BeadsListRequest is the body for POST /api/beads/list and /ready.
type BeadsListRequest struct {
	BeadsTarget
	Filter BeadsListFilter `json:"filter"`
}

// BeadsIssueRequest is the body for POST /api/beads/show.
type BeadsIssueRequest struct {
	BeadsTarget
	ID string `json:"id"`
}

// BeadsGraphRequest is the body for POST /api/beads/graph.
type BeadsGraphRequest struct {
	BeadsTarget
	ID      string            `json:"id"`
	Options BeadsGraphOptions `json:"options"`
}

// BeadsCreateRequest is the body for POST /api/beads/create.
type BeadsCreateRequest struct {
	BeadsTarget
	Spec BeadsCreateSpec `json:"spec"`
	// RepoName picks the workspace when several repos have their own.
	RepoName string `json:"repo_name,omitempty"`
}

// BeadsUpdateRequest is the body for POST /api/beads/update.
type BeadsUpdateRequest struct {
	BeadsTarget
	ID   string          `json:"id"`
	Spec BeadsUpdateSpec `json:"spec"`
}

// BeadsCloseRequest is the body for POST /api/beads/close.
type BeadsCloseRequest struct {
	BeadsTarget
	ID     string `json:"id"`
	Reason string `json:"reason,omitempty"`
	Force  bool   `json:"force,omitempty"`
}

// BeadsCommentRequest is the body for POST /api/beads/comment.
type BeadsCommentRequest struct {
	BeadsTarget
	ID   string `json:"id"`
	Body string `json:"body"`
}

// BeadsDepRequest is the body for POST /api/beads/dep/add and /dep/remove.
type BeadsDepRequest struct {
	BeadsTarget
	ID        string `json:"id"`
	DependsOn string `json:"depends_on"`
	Type      string `json:"type,omitempty"`
}

// BeadsExportRequest is the body for POST /api/beads/export.
type BeadsExportRequest struct {
	BeadsTarget
	RepoName string `json:"repo_name,omitempty"`
}

// BeadsInitRequest is the body for POST /api/beads/init. With Run false
// only the plan comes back.
type BeadsInitRequest struct {
	BeadsTarget
	Prefix string `json:"prefix,omitempty"`
	Run    bool   `json:"run,omitempty"`
}
