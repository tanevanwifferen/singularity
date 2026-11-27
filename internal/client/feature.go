package client

import (
	"context"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
)

// FeatureStart calls Feature.Start. It can take minutes: it fetches, creates
// worktrees and claims every bead of the scope.
func (c *Client) FeatureStart(ctx context.Context, req api.FeatureStartRequest) (*api.FeatureStartResult, error) {
	var res api.FeatureStartResult
	if err := c.post(ctx, "/api/feature/start", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// FeatureStatus calls Feature.Status.
func (c *Client) FeatureStatus(ctx context.Context, req api.FeatureRunRequest) (*api.FeatureStatus, error) {
	var res api.FeatureStatus
	if err := c.post(ctx, "/api/feature/status", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// FeatureList calls Feature.List.
func (c *Client) FeatureList(ctx context.Context, req api.FeatureListRequest) (*api.FeatureList, error) {
	var res api.FeatureList
	if err := c.post(ctx, "/api/feature/list", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// FeatureFlow calls Feature.Flow.
func (c *Client) FeatureFlow(ctx context.Context, req api.FeatureFlowRequest) (*api.FeatureFlowResult, error) {
	var res api.FeatureFlowResult
	if err := c.post(ctx, "/api/feature/flow", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// FeatureProgress calls Feature.Progress.
func (c *Client) FeatureProgress(ctx context.Context, req api.FeatureRunRequest) (*api.FeatureProgress, error) {
	var res api.FeatureProgress
	if err := c.post(ctx, "/api/feature/progress", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// FeatureAbandon calls Feature.Abandon.
func (c *Client) FeatureAbandon(ctx context.Context, req api.FeatureAbandonRequest) (*api.FeatureAbandonResult, error) {
	var res api.FeatureAbandonResult
	if err := c.post(ctx, "/api/feature/abandon", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}
