package remote

import (
	"context"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
	"gitlab.com/tanevanwifferen1/singularity/internal/client"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// remoteFeatureService implements service.FeatureService as a straight
// call-through.
type remoteFeatureService struct {
	c *client.Client
}

var _ service.FeatureService = (*remoteFeatureService)(nil)

func (s *remoteFeatureService) Start(ctx context.Context, t service.BeadsTarget, opts service.FeatureStartOptions) (*service.FeatureStartResult, error) {
	return s.c.FeatureStart(ctx, api.FeatureStartRequest{BeadsTarget: t, Options: opts})
}

func (s *remoteFeatureService) Status(ctx context.Context, t service.BeadsTarget, run string) (*service.FeatureStatus, error) {
	return s.c.FeatureStatus(ctx, api.FeatureRunRequest{BeadsTarget: t, Run: run})
}

func (s *remoteFeatureService) List(ctx context.Context, t service.BeadsTarget, states []service.FeatureRunState) (*service.FeatureList, error) {
	return s.c.FeatureList(ctx, api.FeatureListRequest{BeadsTarget: t, States: states})
}

func (s *remoteFeatureService) Flow(ctx context.Context, t service.BeadsTarget, run string, ids []string,
	req service.FlowStartRequest) (*service.FeatureFlowResult, error) {
	return s.c.FeatureFlow(ctx, api.FeatureFlowRequest{BeadsTarget: t, Run: run, Beads: ids, Flow: req})
}

func (s *remoteFeatureService) Progress(ctx context.Context, t service.BeadsTarget, run string) (*service.FeatureProgress, error) {
	return s.c.FeatureProgress(ctx, api.FeatureRunRequest{BeadsTarget: t, Run: run})
}

func (s *remoteFeatureService) Abandon(ctx context.Context, t service.BeadsTarget, run string, removeWorkflow bool) (*service.FeatureAbandonResult, error) {
	return s.c.FeatureAbandon(ctx, api.FeatureAbandonRequest{BeadsTarget: t, Run: run, RemoveWorkflow: removeWorkflow})
}

func (s *remoteFeatureService) UpdateFlow(ctx context.Context, t service.BeadsTarget, run string,
	req service.FlowStartRequest) (*service.FeatureFlowResult, error) {
	return s.c.FeatureFlow(ctx, api.FeatureFlowRequest{BeadsTarget: t, Run: run, Update: true, Flow: req})
}

func (s *remoteFeatureService) Land(ctx context.Context, t service.BeadsTarget, run string,
	opts service.FeatureLandOptions) (*service.FeatureLandResult, error) {
	return s.c.FeatureLand(ctx, api.FeatureLandRequest{BeadsTarget: t, Run: run, Options: opts})
}
