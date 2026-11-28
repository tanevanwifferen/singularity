package fake

import (
	"context"

	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// featureStub answers ErrUnavailable to every feature run verb.
type featureStub struct{}

func (featureStub) Start(context.Context, service.BeadsTarget, service.FeatureStartOptions) (*service.FeatureStartResult, error) {
	return nil, unavail()
}

func (featureStub) Status(context.Context, service.BeadsTarget, string) (*service.FeatureStatus, error) {
	return nil, unavail()
}

func (featureStub) List(context.Context, service.BeadsTarget, []service.FeatureRunState) (*service.FeatureList, error) {
	return nil, unavail()
}

func (featureStub) Flow(context.Context, service.BeadsTarget, string, []string,
	service.FlowStartRequest) (*service.FeatureFlowResult, error) {
	return nil, unavail()
}

func (featureStub) Progress(context.Context, service.BeadsTarget, string) (*service.FeatureProgress, error) {
	return nil, unavail()
}

func (featureStub) Abandon(context.Context, service.BeadsTarget, string, bool) (*service.FeatureAbandonResult, error) {
	return nil, unavail()
}

func (featureStub) UpdateFlow(context.Context, service.BeadsTarget, string,
	service.FlowStartRequest) (*service.FeatureFlowResult, error) {
	return nil, unavail()
}

func (featureStub) Land(context.Context, service.BeadsTarget, string,
	service.FeatureLandOptions) (*service.FeatureLandResult, error) {
	return nil, unavail()
}
