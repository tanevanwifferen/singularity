package server

import (
	"net/http"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// cleanBeadsTarget passes a request's repo path through validateRepoPath,
// as every other request path is. An empty path stays empty: beads has no
// fallback repo, a request names its target.
func (s *Server) cleanBeadsTarget(w http.ResponseWriter, t *api.BeadsTarget) bool {
	if t.Repo == "" {
		return true
	}
	cleaned, err := s.validateRepoPath(t.Repo)
	if err != nil {
		s.writeCoded(w, api.ErrCodeBadRequest, "invalid repo path")
		return false
	}
	t.Repo = cleaned
	return true
}

// beadsPost decodes a beads POST body and cleans its target.
func (s *Server) beadsPost(w http.ResponseWriter, r *http.Request, req any, target *api.BeadsTarget) bool {
	if !s.requireMethod(w, r, http.MethodPost) || !s.requireServices(w) {
		return false
	}
	if err := s.parseJSON(r, req); err != nil {
		s.writeCoded(w, api.ErrCodeBadRequest, "invalid request body")
		return false
	}
	return s.cleanBeadsTarget(w, target)
}

// requireBeadIDs rejects anything that is not an issue ID before it can be
// put on a command line.
func (s *Server) requireBeadIDs(w http.ResponseWriter, ids ...string) bool {
	for _, id := range ids {
		if !beads.ValidID(id) {
			s.writeCoded(w, api.ErrCodeBadRequest, "valid issue id required")
			return false
		}
	}
	return true
}

func (s *Server) beadsReply(w http.ResponseWriter, data any, err error) {
	if err != nil {
		s.writeServiceErr(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, api.APIResponse{Success: true, Data: data})
}

func beadsQueryTarget(r *http.Request) api.BeadsTarget {
	q := r.URL.Query()
	return api.BeadsTarget{Project: service.ProjectHandle(q.Get("project")), Repo: q.Get("repo")}
}

// handleBeadsResolve handles GET /api/beads/resolve?project=&repo= and
// ?path=, the latter mapping a directory to its project.
func (s *Server) handleBeadsResolve(w http.ResponseWriter, r *http.Request) {
	if !s.requireMethod(w, r, http.MethodGet) || !s.requireServices(w) {
		return
	}
	target := beadsQueryTarget(r)
	if path := r.URL.Query().Get("path"); path != "" {
		target = api.BeadsTarget{Repo: path}
	}
	if !s.cleanBeadsTarget(w, &target) {
		return
	}
	res, err := s.Services.Beads.Resolve(r.Context(), target)
	s.beadsReply(w, res, err)
}

// handleBeadsStates handles GET /api/beads/states.
func (s *Server) handleBeadsStates(w http.ResponseWriter, r *http.Request) {
	if !s.requireMethod(w, r, http.MethodGet) || !s.requireServices(w) {
		return
	}
	states, err := s.Services.Beads.States(r.Context())
	s.beadsReply(w, api.BeadsStatesResponse{Projects: states}, err)
}

// handleBeadsStatus handles GET /api/beads/status?project=&repo=.
func (s *Server) handleBeadsStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireMethod(w, r, http.MethodGet) || !s.requireServices(w) {
		return
	}
	target := beadsQueryTarget(r)
	if !s.cleanBeadsTarget(w, &target) {
		return
	}
	res, err := s.Services.Beads.Status(r.Context(), target)
	s.beadsReply(w, res, err)
}

// handleBeadsList handles POST /api/beads/list.
func (s *Server) handleBeadsList(w http.ResponseWriter, r *http.Request) {
	var req api.BeadsListRequest
	if !s.beadsPost(w, r, &req, &req.BeadsTarget) {
		return
	}
	res, err := s.Services.Beads.List(r.Context(), req.BeadsTarget, req.Filter)
	s.beadsReply(w, res, err)
}

// handleBeadsReady handles POST /api/beads/ready.
func (s *Server) handleBeadsReady(w http.ResponseWriter, r *http.Request) {
	var req api.BeadsListRequest
	if !s.beadsPost(w, r, &req, &req.BeadsTarget) {
		return
	}
	res, err := s.Services.Beads.Ready(r.Context(), req.BeadsTarget, req.Filter)
	s.beadsReply(w, res, err)
}

// handleBeadsShow handles POST /api/beads/show.
func (s *Server) handleBeadsShow(w http.ResponseWriter, r *http.Request) {
	var req api.BeadsIssueRequest
	if !s.beadsPost(w, r, &req, &req.BeadsTarget) || !s.requireBeadIDs(w, req.ID) {
		return
	}
	res, err := s.Services.Beads.Show(r.Context(), req.BeadsTarget, req.ID)
	s.beadsReply(w, res, err)
}

// handleBeadsGraph handles POST /api/beads/graph.
func (s *Server) handleBeadsGraph(w http.ResponseWriter, r *http.Request) {
	var req api.BeadsGraphRequest
	if !s.beadsPost(w, r, &req, &req.BeadsTarget) || !s.requireBeadIDs(w, req.ID) {
		return
	}
	res, err := s.Services.Beads.Graph(r.Context(), req.BeadsTarget, req.ID, req.Options)
	s.beadsReply(w, res, err)
}

// handleBeadsCreate handles POST /api/beads/create.
func (s *Server) handleBeadsCreate(w http.ResponseWriter, r *http.Request) {
	var req api.BeadsCreateRequest
	if !s.beadsPost(w, r, &req, &req.BeadsTarget) {
		return
	}
	if req.Spec.Title == "" {
		s.writeCoded(w, api.ErrCodeBadRequest, "title required")
		return
	}
	res, err := s.Services.Beads.Create(r.Context(), req.BeadsTarget, req.Spec, req.RepoName)
	s.beadsReply(w, res, err)
}

// handleBeadsUpdate handles POST /api/beads/update.
func (s *Server) handleBeadsUpdate(w http.ResponseWriter, r *http.Request) {
	var req api.BeadsUpdateRequest
	if !s.beadsPost(w, r, &req, &req.BeadsTarget) || !s.requireBeadIDs(w, req.ID) {
		return
	}
	res, err := s.Services.Beads.Update(r.Context(), req.BeadsTarget, req.ID, req.Spec)
	s.beadsReply(w, res, err)
}

// handleBeadsClose handles POST /api/beads/close.
func (s *Server) handleBeadsClose(w http.ResponseWriter, r *http.Request) {
	var req api.BeadsCloseRequest
	if !s.beadsPost(w, r, &req, &req.BeadsTarget) || !s.requireBeadIDs(w, req.ID) {
		return
	}
	res, err := s.Services.Beads.Close(r.Context(), req.BeadsTarget, req.ID, req.Reason, req.Force)
	s.beadsReply(w, res, err)
}

// handleBeadsComment handles POST /api/beads/comment.
func (s *Server) handleBeadsComment(w http.ResponseWriter, r *http.Request) {
	var req api.BeadsCommentRequest
	if !s.beadsPost(w, r, &req, &req.BeadsTarget) || !s.requireBeadIDs(w, req.ID) {
		return
	}
	if req.Body == "" {
		s.writeCoded(w, api.ErrCodeBadRequest, "body required")
		return
	}
	res, err := s.Services.Beads.Comment(r.Context(), req.BeadsTarget, req.ID, req.Body)
	s.beadsReply(w, res, err)
}

// handleBeadsDepAdd handles POST /api/beads/dep/add.
func (s *Server) handleBeadsDepAdd(w http.ResponseWriter, r *http.Request) {
	var req api.BeadsDepRequest
	if !s.beadsPost(w, r, &req, &req.BeadsTarget) || !s.requireBeadIDs(w, req.ID, req.DependsOn) {
		return
	}
	res, err := s.Services.Beads.DepAdd(r.Context(), req.BeadsTarget, req.ID, req.DependsOn, req.Type)
	s.beadsReply(w, res, err)
}

// handleBeadsDepRemove handles POST /api/beads/dep/remove.
func (s *Server) handleBeadsDepRemove(w http.ResponseWriter, r *http.Request) {
	var req api.BeadsDepRequest
	if !s.beadsPost(w, r, &req, &req.BeadsTarget) || !s.requireBeadIDs(w, req.ID, req.DependsOn) {
		return
	}
	res, err := s.Services.Beads.DepRemove(r.Context(), req.BeadsTarget, req.ID, req.DependsOn)
	s.beadsReply(w, res, err)
}

// handleBeadsExport handles POST /api/beads/export.
func (s *Server) handleBeadsExport(w http.ResponseWriter, r *http.Request) {
	var req api.BeadsExportRequest
	if !s.beadsPost(w, r, &req, &req.BeadsTarget) {
		return
	}
	res, err := s.Services.Beads.Export(r.Context(), req.BeadsTarget, req.RepoName)
	s.beadsReply(w, res, err)
}

// handleBeadsInit handles POST /api/beads/init.
func (s *Server) handleBeadsInit(w http.ResponseWriter, r *http.Request) {
	var req api.BeadsInitRequest
	if !s.beadsPost(w, r, &req, &req.BeadsTarget) {
		return
	}
	res, err := s.Services.Beads.Init(r.Context(), req.BeadsTarget, req.Prefix, req.Run)
	s.beadsReply(w, res, err)
}

// handleBeadsRefresh handles POST /api/beads/refresh.
func (s *Server) handleBeadsRefresh(w http.ResponseWriter, r *http.Request) {
	var req api.BeadsTarget
	if !s.beadsPost(w, r, &req, &req) {
		return
	}
	if err := s.Services.Beads.Refresh(r.Context(), req); err != nil {
		s.writeServiceErr(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, api.APIResponse{Success: true})
}
