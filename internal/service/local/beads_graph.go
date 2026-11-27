package local

import (
	"context"
	"errors"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// Graph computes the graph of bead id: it reads every issue of the bead's
// workspace in one call and leaves the rest to beads.BuildGraph. The graph
// never leaves that workspace.
func (s *localBeadsService) Graph(ctx context.Context, target service.BeadsTarget, id string, opts service.BeadsGraphOptions) (*service.BeadsGraph, error) {
	if opts.Depth < 0 {
		return nil, invalidBeads("depth must be 0 or more")
	}
	res, ws, err := s.one(ctx, target, id)
	if err != nil {
		return nil, err
	}
	issues, err := s.runner.Every(ctx, ws)
	if err != nil {
		return nil, mapBeadsErr(err)
	}
	graph, err := beads.BuildGraph(issues, id, opts)
	var cycle *beads.CycleError
	switch {
	case errors.As(err, &cycle):
		return nil, errFromSentinel{sentinel: service.ErrConflict, original: err}
	case err != nil:
		return nil, mapBeadsErr(err)
	}
	graph.Project, graph.Repo, graph.BeadsDir = res.Project, res.Repo, ws.BeadsDir
	if run, ok := s.runs.ForTarget(ws.BeadsDir, id); ok {
		graph.Run = &run.ID
	}
	return graph, nil
}
