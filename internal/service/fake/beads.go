package fake

import (
	"context"

	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// BeadsStub is a settable service.BeadsService fake, a struct of function
// fields like FlowStub. An unset field answers service.ErrUnavailable.
// Only the methods tests drive have hooks.
//
// Not safe for concurrent mutation: set the hooks before use.
type BeadsStub struct {
	ResolveFn func(ctx context.Context, t service.BeadsTarget) (*service.BeadsResolution, error)
	ListFn    func(ctx context.Context, t service.BeadsTarget, f service.BeadsListFilter) (*service.BeadsResult, error)
	ReadyFn   func(ctx context.Context, t service.BeadsTarget, f service.BeadsListFilter) (*service.BeadsResult, error)
	ShowFn    func(ctx context.Context, t service.BeadsTarget, id string) (*service.BeadsResult, error)
	GraphFn   func(ctx context.Context, t service.BeadsTarget, id string, opts service.BeadsGraphOptions) (*service.BeadsGraph, error)
	ExportFn  func(ctx context.Context, t service.BeadsTarget, repoName string) (*service.BeadsResult, error)
	InitFn    func(ctx context.Context, t service.BeadsTarget, prefix string, run bool) (*service.BeadsInitResult, error)
	RefreshFn func(ctx context.Context, t service.BeadsTarget) error
}

var _ service.BeadsService = (*BeadsStub)(nil)

// NewBeadsStub returns a stub with no hooks set.
func NewBeadsStub() *BeadsStub { return &BeadsStub{} }

func (b *BeadsStub) Resolve(ctx context.Context, t service.BeadsTarget) (*service.BeadsResolution, error) {
	if b.ResolveFn == nil {
		return nil, unavail()
	}
	return b.ResolveFn(ctx, t)
}

func (b *BeadsStub) ResolvePath(ctx context.Context, path string) (*service.BeadsResolution, error) {
	return b.Resolve(ctx, service.BeadsTarget{Repo: path})
}

func (b *BeadsStub) States(context.Context) ([]service.BeadsProjectState, error) {
	return nil, unavail()
}

func (b *BeadsStub) Status(context.Context, service.BeadsTarget) (*service.BeadsStatus, error) {
	return nil, unavail()
}

func (b *BeadsStub) List(ctx context.Context, t service.BeadsTarget, f service.BeadsListFilter) (*service.BeadsResult, error) {
	if b.ListFn == nil {
		return nil, unavail()
	}
	return b.ListFn(ctx, t, f)
}

func (b *BeadsStub) Ready(ctx context.Context, t service.BeadsTarget, f service.BeadsListFilter) (*service.BeadsResult, error) {
	if b.ReadyFn == nil {
		return nil, unavail()
	}
	return b.ReadyFn(ctx, t, f)
}

func (b *BeadsStub) Show(ctx context.Context, t service.BeadsTarget, id string) (*service.BeadsResult, error) {
	if b.ShowFn == nil {
		return nil, unavail()
	}
	return b.ShowFn(ctx, t, id)
}

func (b *BeadsStub) Graph(ctx context.Context, t service.BeadsTarget, id string, opts service.BeadsGraphOptions) (*service.BeadsGraph, error) {
	if b.GraphFn == nil {
		return nil, unavail()
	}
	return b.GraphFn(ctx, t, id, opts)
}

func (b *BeadsStub) Create(context.Context, service.BeadsTarget, service.BeadsCreateSpec, string) (*service.BeadsResult, error) {
	return nil, unavail()
}

func (b *BeadsStub) Update(context.Context, service.BeadsTarget, string, service.BeadsUpdateSpec) (*service.BeadsResult, error) {
	return nil, unavail()
}

func (b *BeadsStub) Close(context.Context, service.BeadsTarget, string, string, bool) (*service.BeadsResult, error) {
	return nil, unavail()
}

func (b *BeadsStub) Comment(context.Context, service.BeadsTarget, string, string) (*service.BeadsResult, error) {
	return nil, unavail()
}

func (b *BeadsStub) DepAdd(context.Context, service.BeadsTarget, string, string, string) (*service.BeadsResult, error) {
	return nil, unavail()
}

func (b *BeadsStub) DepRemove(context.Context, service.BeadsTarget, string, string) (*service.BeadsResult, error) {
	return nil, unavail()
}

func (b *BeadsStub) Export(ctx context.Context, t service.BeadsTarget, repoName string) (*service.BeadsResult, error) {
	if b.ExportFn == nil {
		return nil, unavail()
	}
	return b.ExportFn(ctx, t, repoName)
}

func (b *BeadsStub) Init(ctx context.Context, t service.BeadsTarget, prefix string, run bool) (*service.BeadsInitResult, error) {
	if b.InitFn == nil {
		return nil, unavail()
	}
	return b.InitFn(ctx, t, prefix, run)
}

func (b *BeadsStub) Refresh(ctx context.Context, t service.BeadsTarget) error {
	if b.RefreshFn == nil {
		return unavail()
	}
	return b.RefreshFn(ctx, t)
}
