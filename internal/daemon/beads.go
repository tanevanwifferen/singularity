package daemon

import (
	"context"
	"log"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/beadsync"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// beadsHost is what the daemon needs of the local beads service beyond what
// clients may call.
type beadsHost interface {
	beadsync.Beads
	AgentContext(ctx context.Context, workDir, beadsDir string) (paragraph string, env []string)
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
	runner.SetTaskDecorator(beadsDecorator(host, tasks, flows))
	lifecycle := beadsync.New(flows, tasks, host)
	tasks.AddChangeObserver(func(queue.Task) { lifecycle.Notify() })
	flows.OnFlowChange(func(f flow.Flow) {
		flowHook(f)
		lifecycle.Notify()
	})
	return lifecycle
}

type headRecorder interface {
	SetBeadHeads(taskID string, heads map[string]string) error
}

type flowGetter interface {
	Get(flowID string) (flow.Flow, error)
}

// beadsDecorator runs just before a task's agent is spawned.
func beadsDecorator(host beadsHost, tasks headRecorder, flows flowGetter) queue.TaskDecorator {
	return func(ctx context.Context, t queue.Task) (string, []string) {
		// Taken now, with no agent of the task having run, so a commit
		// made by earlier work in the directory is not credited to it.
		if t.BeadID != "" && t.BeadHeads == nil {
			if err := tasks.SetBeadHeads(t.ID, beadsync.SnapshotHeads(ctx, t.WorkDir)); err != nil {
				log.Printf("beads: recording the starting commits of task %s: %v", t.ID, err)
			}
		}
		return host.AgentContext(ctx, t.WorkDir, taskBeadsDir(flows, t))
	}
}

// taskBeadsDir is the database of the bead a task works on: its own, or for
// a flow's step, which carries none, the flow's. A task someone else added
// to a flow's queue for another directory is not a step of the flow.
func taskBeadsDir(flows flowGetter, t queue.Task) string {
	if t.BeadsDir != "" {
		return t.BeadsDir
	}
	id, ok := strings.CutPrefix(t.QueueID, "flow-")
	if !ok {
		return ""
	}
	f, err := flows.Get(id)
	if err != nil || f.QueueID != t.QueueID || f.WorkDir != t.WorkDir {
		return ""
	}
	return f.BeadsDir
}
