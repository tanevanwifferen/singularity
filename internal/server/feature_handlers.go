package server

// The feature run routes. Each takes a beads target, which is cleaned like
// every other request path.

import (
	"net/http"
	"path/filepath"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
)

// requireRun rejects a request that names no run.
func (s *Server) requireRun(w http.ResponseWriter, run string) bool {
	if run == "" {
		s.writeCoded(w, api.ErrCodeBadRequest, "run required")
		return false
	}
	return true
}

// handleFeatureStart handles POST /api/feature/start.
func (s *Server) handleFeatureStart(w http.ResponseWriter, r *http.Request) {
	var req api.FeatureStartRequest
	if !s.beadsPost(w, r, &req, &req.BeadsTarget) || !s.requireBeadIDs(w, req.Options.Target) {
		return
	}
	if dir := req.Options.BaseDir; dir != "" {
		cleaned, err := s.validateRepoPath(dir)
		if err != nil || !filepath.IsAbs(cleaned) {
			s.writeCoded(w, api.ErrCodeBadRequest, "invalid base_dir: an absolute path is required")
			return
		}
		req.Options.BaseDir = cleaned
	}
	res, err := s.Services.Feature.Start(r.Context(), req.BeadsTarget, req.Options)
	s.beadsReply(w, res, err)
}

// handleFeatureStatus handles POST /api/feature/status. It is a POST because
// a status brings the run's claims up to date.
func (s *Server) handleFeatureStatus(w http.ResponseWriter, r *http.Request) {
	var req api.FeatureRunRequest
	if !s.beadsPost(w, r, &req, &req.BeadsTarget) || !s.requireRun(w, req.Run) {
		return
	}
	res, err := s.Services.Feature.Status(r.Context(), req.BeadsTarget, req.Run)
	s.beadsReply(w, res, err)
}

// handleFeatureFlow handles POST /api/feature/flow.
func (s *Server) handleFeatureFlow(w http.ResponseWriter, r *http.Request) {
	var req api.FeatureFlowRequest
	if !s.beadsPost(w, r, &req, &req.BeadsTarget) || !s.requireRun(w, req.Run) {
		return
	}
	switch {
	case req.Update && len(req.Beads) > 0:
		s.writeCoded(w, api.ErrCodeBadRequest, "an update flow has no beads")
		return
	case !req.Update && len(req.Beads) == 0:
		s.writeCoded(w, api.ErrCodeBadRequest, "beads required")
		return
	case !req.Update && !s.requireBeadIDs(w, req.Beads...):
		return
	}
	// An empty work_dir stays empty: it means the run's workflow dir.
	if dir := req.Flow.WorkDir; dir != "" {
		cleaned, err := s.validateRepoPath(dir)
		if err != nil || !filepath.IsAbs(cleaned) {
			s.writeCoded(w, api.ErrCodeBadRequest, "invalid work_dir: an absolute path is required")
			return
		}
		req.Flow.WorkDir = cleaned
	}
	if req.Update {
		res, err := s.Services.Feature.UpdateFlow(r.Context(), req.BeadsTarget, req.Run, req.Flow)
		s.beadsReply(w, res, err)
		return
	}
	res, err := s.Services.Feature.Flow(r.Context(), req.BeadsTarget, req.Run, req.Beads, req.Flow)
	s.beadsReply(w, res, err)
}

// handleFeatureProgress handles POST /api/feature/progress. Like status it
// may bring the run up to date.
func (s *Server) handleFeatureProgress(w http.ResponseWriter, r *http.Request) {
	var req api.FeatureRunRequest
	if !s.beadsPost(w, r, &req, &req.BeadsTarget) || !s.requireRun(w, req.Run) {
		return
	}
	res, err := s.Services.Feature.Progress(r.Context(), req.BeadsTarget, req.Run)
	s.beadsReply(w, res, err)
}

// handleFeatureList handles POST /api/feature/list.
func (s *Server) handleFeatureList(w http.ResponseWriter, r *http.Request) {
	var req api.FeatureListRequest
	if !s.beadsPost(w, r, &req, &req.BeadsTarget) {
		return
	}
	res, err := s.Services.Feature.List(r.Context(), req.BeadsTarget, req.States)
	s.beadsReply(w, res, err)
}

// handleFeatureAbandon handles POST /api/feature/abandon.
func (s *Server) handleFeatureAbandon(w http.ResponseWriter, r *http.Request) {
	var req api.FeatureAbandonRequest
	if !s.beadsPost(w, r, &req, &req.BeadsTarget) || !s.requireRun(w, req.Run) {
		return
	}
	res, err := s.Services.Feature.Abandon(r.Context(), req.BeadsTarget, req.Run, req.RemoveWorkflow)
	s.beadsReply(w, res, err)
}

// handleFeatureLand handles POST /api/feature/land. It returns when the land
// has ended, which takes as long as the project's check.
func (s *Server) handleFeatureLand(w http.ResponseWriter, r *http.Request) {
	var req api.FeatureLandRequest
	if !s.beadsPost(w, r, &req, &req.BeadsTarget) || !s.requireRun(w, req.Run) {
		return
	}
	res, err := s.Services.Feature.Land(r.Context(), req.BeadsTarget, req.Run, req.Options)
	s.beadsReply(w, res, err)
}
