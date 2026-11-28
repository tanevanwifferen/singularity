package main

// The tests of feature flows drive the daemon's own parts: the flow
// reconciler, the queue scheduler and the bead lifecycle. Only the agents are
// scripted: a test does an agent's work (files, a verdict, a commit) and then
// completes it.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
	"gitlab.com/tanevanwifferen1/singularity/internal/beadsync"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// scriptedAgents is a queue.AgentRunner whose agents do nothing until the
// test says how they end.
type scriptedAgents struct {
	mu    sync.Mutex
	state map[string]string
	text  map[string]string
}

func newScriptedAgents() *scriptedAgents {
	return &scriptedAgents{state: map[string]string{}, text: map[string]string{}}
}

func (a *scriptedAgents) StartTask(_ context.Context, t queue.Task) (string, error) {
	a.set("agent-"+t.ID, "running", "")
	return "agent-" + t.ID, nil
}

func (a *scriptedAgents) set(agent, state, text string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state[agent], a.text[agent] = state, text
}

func (a *scriptedAgents) AgentState(agent string) (string, string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	state, ok := a.state[agent]
	return state, a.text[agent], ok
}

func (a *scriptedAgents) Capacity() (int, int)           { return 0, 100 }
func (a *scriptedAgents) WorkDirBusy(string) bool        { return false }
func (a *scriptedAgents) SendInput(string, string) error { return nil }
func (a *scriptedAgents) TerminateAgent(string) error    { return nil }

// newFlowHarness is a feature harness whose queue and flow reconciler run.
func newFlowHarness(t *testing.T, h *featureHarness) *featureHarness {
	t.Helper()
	h.queue.AddChangeObserver(h.flows.Notify)
	h.queue.Start()
	h.flows.StartReconciler()
	t.Cleanup(func() {
		h.flows.StopReconciler()
		h.queue.Stop()
	})
	return h
}

// restartDaemon reloads the flows and the runs from disk, as a daemon restart
// does. The queue stands for its own persisted tasks.
func (h *featureHarness) restartDaemon() {
	h.t.Helper()
	h.flows.StopReconciler()
	h.flows = flow.NewManager(h.queue, h.flowStore)
	h.flows.Restore()
	h.queue.AddChangeObserver(h.flows.Notify)
	h.restart()
	h.flows.StartReconciler()
	h.t.Cleanup(func(m *flow.Manager) func() { return func() { m.StopReconciler() } }(h.flows))
}

// sweepBeads is one pass of a new bead lifecycle: a new one has no back-off,
// and knows only what is on the records.
func (h *featureHarness) sweepBeads() {
	h.t.Helper()
	life := beadsync.New(h.flows, h.queue, h.svc.Beads.(beadsync.Beads))
	life.SetRunSettler(h.svc.Feature.(beadsync.RunSettler))
	life.Sweep(context.Background())
}

func (h *featureHarness) await(what string, ok func() bool) {
	h.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); {
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s", what)
		}
		h.queue.Wake()
		h.flows.Wake()
		time.Sleep(10 * time.Millisecond)
	}
}

func (h *featureHarness) getFlow(id string) flow.Flow {
	h.t.Helper()
	f, err := h.flows.Get(id)
	if err != nil {
		h.t.Fatal(err)
	}
	return f
}

func (h *featureHarness) task(id string) queue.Task {
	h.t.Helper()
	task, err := h.queue.Get(id)
	if err != nil {
		h.t.Fatal(err)
	}
	return task
}

// finishTask waits until the task's agent runs, lets work do the agent's job
// and ends the agent in state.
func (h *featureHarness) finishTask(id, state string, work func(queue.Task)) {
	h.t.Helper()
	h.await("task "+id+" to run", func() bool { return h.task(id).State == queue.StateRunning })
	task := h.task(id)
	if work != nil {
		work(task)
	}
	h.agents.set(task.AgentID, state, "")
	h.await("task "+id+" to end", func() bool { return h.task(id).State.Terminal() })
}

// writes makes a work step that puts a file into a worktree of the run.
func (h *featureHarness) writes(path string) func(queue.Task) {
	return func(task queue.Task) {
		if err := os.WriteFile(filepath.Join(task.WorkDir, path), []byte(path+"\n"), 0o644); err != nil {
			h.t.Fatal(err)
		}
	}
}

// reviews is a reviewer that writes body to the path its prompt names.
func (h *featureHarness) reviews(body string) func(queue.Task) {
	return func(task queue.Task) {
		_, rest, _ := strings.Cut(task.Prompt, "Write your verdict as JSON to this absolute path:\n\n")
		path, _, _ := strings.Cut(rest, "\n")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			h.t.Fatalf("verdict path %q: %v", path, err)
		}
	}
}

// round runs one round of a flow: its work step and its review.
func (h *featureHarness) round(flowID string, n int, work func(queue.Task), verdict string) {
	h.t.Helper()
	h.await("round "+flowID, func() bool { return len(h.getFlow(flowID).Rounds) >= n })
	r := h.getFlow(flowID).Rounds[n-1]
	h.finishTask(r.WorkTaskID, "complete", work)
	h.finishTask(r.ReviewTaskID, "complete", h.reviews(verdict))
	h.await("the verdict", func() bool { return h.getFlow(flowID).Rounds[n-1].State.Terminal() })
}

// commitStep runs the commit step of an accepted flow: it commits what is in
// each of the repos named, worktree dirs of the run.
func (h *featureHarness) commitStep(flowID string, repos ...string) {
	h.t.Helper()
	h.await("the commit step", func() bool { return h.getFlow(flowID).CommitTaskID != "" })
	h.finishTask(h.getFlow(flowID).CommitTaskID, "complete", func(queue.Task) {
		for _, dir := range repos {
			commitAll(h.t, dir)
		}
	})
}

func commitAll(t *testing.T, dir string) {
	t.Helper()
	beadstest.Git(t, dir, "add", "-A")
	beadstest.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "work")
}

// verdict is a reviewer's accept or reject with a result per bead, given as
// "id=result".
func verdict(decision string, results ...string) string {
	var list []string
	for _, r := range results {
		id, result, _ := strings.Cut(r, "=")
		list = append(list, `{"id":"`+id+`","result":"`+result+`","detail":"about `+id+`"}`)
	}
	findings := ""
	if decision == "reject" {
		findings = `,"findings":[{"severity":"blocker","detail":"not yet"}]`
	}
	return `{"verdict":"` + decision + `","summary":"s"` + findings + `,"beads":[` + strings.Join(list, ",") + `]}`
}

// flow runs `feature flow` and wants it to start.
func (h *featureHarness) flow(args ...string) flow.Flow {
	h.t.Helper()
	var res flow.Flow
	h.featureJSON(&res, append([]string{"flow", "--run", "fr1"}, args...)...)
	return res
}

// refused runs a verb that must fail with exit 1 and say each of wants.
func (h *featureHarness) refused(wants []string, args ...string) {
	h.t.Helper()
	code, _, errOut := h.feature(args...)
	if code != 1 {
		h.t.Errorf("feature %v: exit %d, want 1: %s", args, code, errOut)
	}
	mustContain(h.t, strings.Join(args, " "), errOut, wants...)
}

// wait runs `feature wait --json` without waiting for time to pass: one poll
// when the daemon has an outcome, else until the timeout.
func (h *featureHarness) wait(wantCode int, args ...string) featureWaitEnvelope {
	h.t.Helper()
	globals.json = true
	defer func() { globals.json = false }()
	code, out, errOut := h.feature(append([]string{"wait", "--run", "fr1", "--interval", "1"}, args...)...)
	if code != wantCode {
		h.t.Fatalf("feature wait: exit %d, want %d: %s\n%s", code, wantCode, errOut, out)
	}
	var res featureWaitEnvelope
	res.FeatureProgress = &service.FeatureProgress{}
	decodeJSON(h.t, out, &res)
	return res
}

func (h *featureHarness) worktree(repo string) string {
	h.t.Helper()
	run, ok := h.runs.Get("fr1")
	if !ok {
		h.t.Fatal("no run fr1")
	}
	return run.Repos[repo].Worktree
}

func flowStart(goal, workDir string) service.FlowStartRequest {
	return service.FlowStartRequest{Goal: goal, WorkDir: workDir}
}

// gitMain names the repo's branch main, the default branch of the test
// projects.
func (h *beadsHarness) gitMain(t *testing.T, repo string) {
	t.Helper()
	beadstest.Git(t, repo, "branch", "-M", "main")
}
