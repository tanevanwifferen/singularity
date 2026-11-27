package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beadsync"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
)

// contextHost records what the decorator asks for.
type contextHost struct {
	beadsync.Beads
	workDir, beadsDir string
}

func (h *contextHost) AgentContext(_ context.Context, workDir, beadsDir string) (string, []string) {
	h.workDir, h.beadsDir = workDir, beadsDir
	return "paragraph", nil
}

type oneFlow struct{ f flow.Flow }

func (o oneFlow) Get(id string) (flow.Flow, error) {
	if id != o.f.ID {
		return flow.Flow{}, flow.ErrNotFound
	}
	return o.f, nil
}

type headLog map[string]map[string]string

func (h headLog) SetBeadHeads(id string, heads map[string]string) error {
	h[id] = heads
	return nil
}

// A flow's step tasks carry no bead of their own, so the agent's beads
// database comes from the flow.
func TestDecoratorUsesTheBeadOfTheWork(t *testing.T) {
	host, heads := &contextHost{}, headLog{}
	dir := t.TempDir()
	flows := oneFlow{flow.Flow{ID: "f1", QueueID: "flow-f1", WorkDir: dir, BeadsDir: "/p/web/.beads"}}
	decorate := beadsDecorator(host, heads, flows)

	for name, c := range map[string]struct {
		task queue.Task
		want string
	}{
		"flow step":                    {queue.Task{ID: "t1", QueueID: "flow-f1", WorkDir: dir}, "/p/web/.beads"},
		"queue --bead task":            {queue.Task{ID: "t2", QueueID: "q1", WorkDir: dir, BeadsDir: "/p/api/.beads"}, "/p/api/.beads"},
		"plain task":                   {queue.Task{ID: "t3", QueueID: "q1", WorkDir: dir}, ""},
		"unknown flow queue":           {queue.Task{ID: "t4", QueueID: "flow-f9", WorkDir: dir}, ""},
		"stranger in the flow's queue": {queue.Task{ID: "t5", QueueID: "flow-f1", WorkDir: "/elsewhere"}, ""},
	} {
		host.beadsDir = "unset"
		if paragraph, _ := decorate(context.Background(), c.task); paragraph != "paragraph" {
			t.Errorf("%s: paragraph %q", name, paragraph)
		}
		if host.beadsDir != c.want || host.workDir != c.task.WorkDir {
			t.Errorf("%s: asked for (%s, %q), want beads dir %q", name, host.workDir, host.beadsDir, c.want)
		}
	}
	if len(heads) != 0 {
		t.Errorf("heads recorded for tasks without a bead: %v", heads)
	}
}

// The starting commits of a --bead task are taken before its first agent
// and kept for its retries.
func TestDecoratorRecordsHeadsOnce(t *testing.T) {
	host, heads := &contextHost{}, headLog{}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	decorate := beadsDecorator(host, heads, oneFlow{})
	task := queue.Task{ID: "t1", WorkDir: dir, BeadID: "t-1", BeadsDir: "/x/.beads"}
	decorate(context.Background(), task)
	if _, ok := heads["t1"]["."]; !ok {
		t.Fatalf("heads = %v", heads)
	}
	delete(heads, "t1")
	task.BeadHeads = map[string]string{".": "abc"}
	decorate(context.Background(), task)
	if len(heads) != 0 {
		t.Errorf("a retry recorded heads again: %v", heads)
	}
}
