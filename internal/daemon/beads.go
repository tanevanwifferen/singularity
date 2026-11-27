package daemon

import (
	"context"

	"gitlab.com/tanevanwifferen1/singularity/internal/beadsync"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// beadsHost is what the daemon needs of the local beads service beyond what
// clients may call.
type beadsHost interface {
	beadsync.Beads
	AgentContext(ctx context.Context, workDir string) (paragraph string, env []string)
}

// wireBeads connects the beads support: agents spawned for queued tasks
// (flow steps included) are told about the beads of their work directory,
// and the lifecycle hears of every task and flow change. The flow manager
// has a single change slot, so the WebSocket hook is chained with it.
func wireBeads(services *service.Services, runner *queue.EngineRunner, tasks *queue.Manager,
	flows *flow.Manager, flowHook func(flow.Flow)) *beadsync.Lifecycle {
	host, ok := services.Beads.(beadsHost)
	if !ok {
		return beadsync.New(nil, nil, nil)
	}
	runner.SetTaskDecorator(func(ctx context.Context, t queue.Task) (string, []string) {
		return host.AgentContext(ctx, t.WorkDir)
	})
	lifecycle := beadsync.New(flows, tasks, host)
	tasks.AddChangeObserver(func(queue.Task) { lifecycle.Notify() })
	flows.OnFlowChange(func(f flow.Flow) {
		flowHook(f)
		lifecycle.Notify()
	})
	return lifecycle
}
