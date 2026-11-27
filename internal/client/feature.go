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

// FeatureAbandon calls Feature.Abandon.
func (c *Client) FeatureAbandon(ctx context.Context, req api.FeatureAbandonRequest) (*api.FeatureAbandonResult, error) {
	var res api.FeatureAbandonResult
	if err := c.post(ctx, "/api/feature/abandon", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}
