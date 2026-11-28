package client

import (
	"context"
	"net/url"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
)

func beadsQuery(path string, params ...string) string {
	q := url.Values{}
	for i := 0; i+1 < len(params); i += 2 {
		if params[i+1] != "" {
			q.Set(params[i], params[i+1])
		}
	}
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}

// BeadsResolve calls Beads.Resolve.
func (c *Client) BeadsResolve(ctx context.Context, target api.BeadsTarget) (*api.BeadsResolution, error) {
	var res api.BeadsResolution
	path := beadsQuery("/api/beads/resolve", "project", string(target.Project), "repo", target.Repo)
	if err := c.get(ctx, path, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// BeadsResolvePath calls Beads.ResolvePath.
func (c *Client) BeadsResolvePath(ctx context.Context, dir string) (*api.BeadsResolution, error) {
	var res api.BeadsResolution
	if err := c.get(ctx, beadsQuery("/api/beads/resolve", "path", dir), &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// BeadsStates calls Beads.States.
func (c *Client) BeadsStates(ctx context.Context) ([]api.BeadsProjectState, error) {
	var resp api.BeadsStatesResponse
	if err := c.get(ctx, "/api/beads/states", &resp); err != nil {
		return nil, err
	}
	return resp.Projects, nil
}

// BeadsStatus calls Beads.Status.
func (c *Client) BeadsStatus(ctx context.Context, target api.BeadsTarget) (*api.BeadsStatus, error) {
	var res api.BeadsStatus
	path := beadsQuery("/api/beads/status", "project", string(target.Project), "repo", target.Repo)
	if err := c.get(ctx, path, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// beadsResult posts a beads operation that answers with a Result.
func (c *Client) beadsResult(ctx context.Context, path string, req any) (*api.BeadsResult, error) {
	var res api.BeadsResult
	if err := c.post(ctx, path, req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// BeadsList calls Beads.List.
func (c *Client) BeadsList(ctx context.Context, req api.BeadsListRequest) (*api.BeadsResult, error) {
	return c.beadsResult(ctx, "/api/beads/list", req)
}

// BeadsReady calls Beads.Ready.
func (c *Client) BeadsReady(ctx context.Context, req api.BeadsListRequest) (*api.BeadsResult, error) {
	return c.beadsResult(ctx, "/api/beads/ready", req)
}

// BeadsShow calls Beads.Show.
func (c *Client) BeadsShow(ctx context.Context, req api.BeadsIssueRequest) (*api.BeadsResult, error) {
	return c.beadsResult(ctx, "/api/beads/show", req)
}

// BeadsGraph calls Beads.Graph.
func (c *Client) BeadsGraph(ctx context.Context, req api.BeadsGraphRequest) (*api.BeadsGraph, error) {
	var res api.BeadsGraph
	if err := c.post(ctx, "/api/beads/graph", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// BeadsCreate calls Beads.Create.
func (c *Client) BeadsCreate(ctx context.Context, req api.BeadsCreateRequest) (*api.BeadsResult, error) {
	return c.beadsResult(ctx, "/api/beads/create", req)
}

// BeadsUpdate calls Beads.Update.
func (c *Client) BeadsUpdate(ctx context.Context, req api.BeadsUpdateRequest) (*api.BeadsResult, error) {
	return c.beadsResult(ctx, "/api/beads/update", req)
}

// BeadsClose calls Beads.Close.
func (c *Client) BeadsClose(ctx context.Context, req api.BeadsCloseRequest) (*api.BeadsResult, error) {
	return c.beadsResult(ctx, "/api/beads/close", req)
}

// BeadsAddComment calls Beads.Comment.
func (c *Client) BeadsAddComment(ctx context.Context, req api.BeadsCommentRequest) (*api.BeadsResult, error) {
	return c.beadsResult(ctx, "/api/beads/comment", req)
}

// BeadsDepAdd calls Beads.DepAdd.
func (c *Client) BeadsDepAdd(ctx context.Context, req api.BeadsDepRequest) (*api.BeadsResult, error) {
	return c.beadsResult(ctx, "/api/beads/dep/add", req)
}

// BeadsDepRemove calls Beads.DepRemove.
func (c *Client) BeadsDepRemove(ctx context.Context, req api.BeadsDepRequest) (*api.BeadsResult, error) {
	return c.beadsResult(ctx, "/api/beads/dep/remove", req)
}

// BeadsExport calls Beads.Export.
func (c *Client) BeadsExport(ctx context.Context, req api.BeadsExportRequest) (*api.BeadsResult, error) {
	return c.beadsResult(ctx, "/api/beads/export", req)
}

// BeadsInit calls Beads.Init.
func (c *Client) BeadsInit(ctx context.Context, req api.BeadsInitRequest) (*api.BeadsInitResult, error) {
	var res api.BeadsInitResult
	if err := c.post(ctx, "/api/beads/init", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// BeadsRefresh calls Beads.Refresh.
func (c *Client) BeadsRefresh(ctx context.Context, target api.BeadsTarget) error {
	return c.post(ctx, "/api/beads/refresh", target, nil)
}
