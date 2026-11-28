package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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
	decorate := beadsDecorator(host, heads, flows, nil)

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
	decorate := beadsDecorator(host, heads, oneFlow{}, nil)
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

// An agent of a feature run's flow is told that it works in the run.
func TestDecoratorNamesTheFeatureRun(t *testing.T) {
	host, dir := &contextHost{}, t.TempDir()
	flows := oneFlow{flow.Flow{ID: "f1", QueueID: "flow-f1", WorkDir: dir, BeadsDir: "/p/.beads", RunID: "fr7"}}
	decorate := beadsDecorator(host, headLog{}, flows, nil)
	paragraph, _ := decorate(context.Background(), queue.Task{ID: "t1", QueueID: "flow-f1", WorkDir: dir})
	for _, want := range []string{"paragraph\n\nYou work in feature run fr7.", "--deps discovered-from:<bead>",
		"Do not close, reopen or reassign"} {
		if !strings.Contains(paragraph, want) {
			t.Errorf("paragraph lacks %q: %q", want, paragraph)
		}
	}
	if host.beadsDir != "/p/.beads" {
		t.Errorf("beads dir = %q", host.beadsDir)
	}
	// Somebody else's task in that queue is not of the run.
	if paragraph, _ := decorate(context.Background(),
		queue.Task{ID: "t2", QueueID: "flow-f1", WorkDir: "/elsewhere"}); paragraph != "paragraph" {
		t.Errorf("a stranger's paragraph = %q", paragraph)
	}
}

// Every agent of a feature run's flow gets the run's runtime environment;
// other agents do not.
func TestDecoratorGivesTheRunEnv(t *testing.T) {
	host, dir := &contextHost{}, t.TempDir()
	flows := oneFlow{flow.Flow{ID: "f1", QueueID: "flow-f1", WorkDir: dir, BeadsDir: "/p/.beads", RunID: "fr7"}}
	asked := ""
	decorate := beadsDecorator(host, headLog{}, flows, func(run string) []string {
		asked = run
		return []string{"API_PORT=18110", "SINGL_RUN=" + run}
	})
	_, env := decorate(context.Background(), queue.Task{ID: "t1", QueueID: "flow-f1", WorkDir: dir})
	if asked != "fr7" || strings.Join(env, " ") != "API_PORT=18110 SINGL_RUN=fr7" {
		t.Errorf("asked %q, env %v", asked, env)
	}
	asked = ""
	if _, env := decorate(context.Background(), queue.Task{ID: "t2", QueueID: "q1", WorkDir: dir}); len(env) != 0 ||
		asked != "" {
		t.Errorf("a plain task got %v (asked %q)", env, asked)
	}
}
