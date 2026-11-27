package remote

import (
	"context"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
	"gitlab.com/tanevanwifferen1/singularity/internal/client"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// remoteBeadsService implements service.BeadsService as a straight
// call-through. The not-ready sentinels arrive intact (client.mapError).
type remoteBeadsService struct {
	c *client.Client
}

var _ service.BeadsService = (*remoteBeadsService)(nil)

func (s *remoteBeadsService) Resolve(ctx context.Context, t service.BeadsTarget) (*service.BeadsResolution, error) {
	return s.c.BeadsResolve(ctx, t)
}

func (s *remoteBeadsService) ResolvePath(ctx context.Context, path string) (*service.BeadsResolution, error) {
	return s.c.BeadsResolvePath(ctx, path)
}

func (s *remoteBeadsService) States(ctx context.Context) ([]service.BeadsProjectState, error) {
	return s.c.BeadsStates(ctx)
}

func (s *remoteBeadsService) Status(ctx context.Context, t service.BeadsTarget) (*service.BeadsStatus, error) {
	return s.c.BeadsStatus(ctx, t)
}

func (s *remoteBeadsService) List(ctx context.Context, t service.BeadsTarget, f service.BeadsListFilter) (*service.BeadsResult, error) {
	return s.c.BeadsList(ctx, api.BeadsListRequest{BeadsTarget: t, Filter: f})
}

func (s *remoteBeadsService) Ready(ctx context.Context, t service.BeadsTarget, f service.BeadsListFilter) (*service.BeadsResult, error) {
	return s.c.BeadsReady(ctx, api.BeadsListRequest{BeadsTarget: t, Filter: f})
}

func (s *remoteBeadsService) Show(ctx context.Context, t service.BeadsTarget, id string) (*service.BeadsResult, error) {
	return s.c.BeadsShow(ctx, api.BeadsIssueRequest{BeadsTarget: t, ID: id})
}

func (s *remoteBeadsService) Graph(ctx context.Context, t service.BeadsTarget, id string, opts service.BeadsGraphOptions) (*service.BeadsGraph, error) {
	return s.c.BeadsGraph(ctx, api.BeadsGraphRequest{BeadsTarget: t, ID: id, Options: opts})
}

func (s *remoteBeadsService) Create(ctx context.Context, t service.BeadsTarget, spec service.BeadsCreateSpec, repoName string) (*service.BeadsResult, error) {
	return s.c.BeadsCreate(ctx, api.BeadsCreateRequest{BeadsTarget: t, Spec: spec, RepoName: repoName})
}

func (s *remoteBeadsService) Update(ctx context.Context, t service.BeadsTarget, id string, spec service.BeadsUpdateSpec) (*service.BeadsResult, error) {
	return s.c.BeadsUpdate(ctx, api.BeadsUpdateRequest{BeadsTarget: t, ID: id, Spec: spec})
}

func (s *remoteBeadsService) Close(ctx context.Context, t service.BeadsTarget, id, reason string, force bool) (*service.BeadsResult, error) {
	return s.c.BeadsClose(ctx, api.BeadsCloseRequest{BeadsTarget: t, ID: id, Reason: reason, Force: force})
}

func (s *remoteBeadsService) Comment(ctx context.Context, t service.BeadsTarget, id, body string) (*service.BeadsResult, error) {
	return s.c.BeadsAddComment(ctx, api.BeadsCommentRequest{BeadsTarget: t, ID: id, Body: body})
}

func (s *remoteBeadsService) DepAdd(ctx context.Context, t service.BeadsTarget, id, dependsOn, kind string) (*service.BeadsResult, error) {
	return s.c.BeadsDepAdd(ctx, api.BeadsDepRequest{BeadsTarget: t, ID: id, DependsOn: dependsOn, Type: kind})
}

func (s *remoteBeadsService) DepRemove(ctx context.Context, t service.BeadsTarget, id, dependsOn string) (*service.BeadsResult, error) {
	return s.c.BeadsDepRemove(ctx, api.BeadsDepRequest{BeadsTarget: t, ID: id, DependsOn: dependsOn})
}

func (s *remoteBeadsService) Export(ctx context.Context, t service.BeadsTarget, repoName string) (*service.BeadsResult, error) {
	return s.c.BeadsExport(ctx, api.BeadsExportRequest{BeadsTarget: t, RepoName: repoName})
}

func (s *remoteBeadsService) Init(ctx context.Context, t service.BeadsTarget, prefix string, run bool) (*service.BeadsInitResult, error) {
	return s.c.BeadsInit(ctx, api.BeadsInitRequest{BeadsTarget: t, Prefix: prefix, Run: run})
}

func (s *remoteBeadsService) Refresh(ctx context.Context, t service.BeadsTarget) error {
	return s.c.BeadsRefresh(ctx, t)
}
