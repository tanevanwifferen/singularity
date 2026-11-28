package fake

import (
	"context"

	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// FeatureStub is a settable service.FeatureService fake, a struct of
// function fields like FlowStub. An unset field answers
// service.ErrUnavailable. Only the methods tests drive have hooks.
//
// Not safe for concurrent mutation: set the hooks before use.
type FeatureStub struct {
	ListFn   func(ctx context.Context, t service.BeadsTarget, states []service.FeatureRunState) (*service.FeatureList, error)
	StatusFn func(ctx context.Context, t service.BeadsTarget, runID string) (*service.FeatureStatus, error)
}

var _ service.FeatureService = (*FeatureStub)(nil)

// NewFeatureStub returns a stub with no hooks set.
func NewFeatureStub() *FeatureStub { return &FeatureStub{} }

func (f *FeatureStub) Start(context.Context, service.BeadsTarget, service.FeatureStartOptions) (*service.FeatureStartResult, error) {
	return nil, unavail()
}

func (f *FeatureStub) Status(ctx context.Context, t service.BeadsTarget, runID string) (*service.FeatureStatus, error) {
	if f.StatusFn == nil {
		return nil, unavail()
	}
	return f.StatusFn(ctx, t, runID)
}

func (f *FeatureStub) List(ctx context.Context, t service.BeadsTarget, states []service.FeatureRunState) (*service.FeatureList, error) {
	if f.ListFn == nil {
		return nil, unavail()
	}
	return f.ListFn(ctx, t, states)
}

func (f *FeatureStub) Flow(context.Context, service.BeadsTarget, string, []string,
	service.FlowStartRequest) (*service.FeatureFlowResult, error) {
	return nil, unavail()
}

func (f *FeatureStub) Progress(context.Context, service.BeadsTarget, string) (*service.FeatureProgress, error) {
	return nil, unavail()
}

func (f *FeatureStub) Abandon(context.Context, service.BeadsTarget, string, bool) (*service.FeatureAbandonResult, error) {
	return nil, unavail()
}

func (f *FeatureStub) UpdateFlow(context.Context, service.BeadsTarget, string,
	service.FlowStartRequest) (*service.FeatureFlowResult, error) {
	return nil, unavail()
}

func (f *FeatureStub) Land(context.Context, service.BeadsTarget, string,
	service.FeatureLandOptions) (*service.FeatureLandResult, error) {
	return nil, unavail()
}
