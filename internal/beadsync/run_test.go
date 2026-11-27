package beadsync

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
)

// fakeRuns records every settle.
type fakeRuns struct {
	calls []string
	err   error
}

func (r *fakeRuns) SettleRunFlow(_ context.Context, flowID, sig string) error {
	r.calls = append(r.calls, flowID+" "+sig)
	return r.err
}

// runWorld is a world with an accepted flow of a feature run whose commit
// step is t9.
func runWorld(t *testing.T) (*world, *fakeRuns, *flow.Flow) {
	w := newWorld(t)
	runs := &fakeRuns{}
	w.life.SetRunSettler(runs)
	f := w.addFlow(flow.StateAccepted)
	f.BeadID, f.RunID, f.BeadIDs, f.CommitTaskID = "", "fr1", []string{"t-1", "t-2"}, "t9"
	w.tasks.tasks["t9"] = &queue.Task{ID: "t9", State: queue.StateRunning}
	return w, runs, f
}

// restart is a new lifecycle over the same records, as after a daemon restart.
func (w *world) restart(runs RunSettler) {
	w.life = New(w.flows, w.tasks, w.beads)
	w.life.SetRunSettler(runs)
}

func TestRunFlowIsSettledOnceAcrossRestarts(t *testing.T) {
	w, runs, f := runWorld(t)
	w.life.Sweep(context.Background())
	if len(runs.calls) != 0 {
		t.Fatalf("settled before the commit step ended: %v", runs.calls)
	}
	task := w.tasks.tasks["t9"]
	task.State, task.EndedAt = queue.StateDone, w.ends(200)
	for range 3 {
		w.life.Sweep(context.Background())
		w.restart(runs)
	}
	if !slices.Equal(runs.calls, []string{"f1 accepted:t9:done:200000000000"}) {
		t.Fatalf("calls = %v", runs.calls)
	}
	if f.BeadSynced != "accepted:t9:done:200000000000" {
		t.Errorf("mark = %q", f.BeadSynced)
	}
	// It writes no bead itself: that is the service's, behind its lock.
	if len(w.beads.writes) != 0 {
		t.Errorf("the lifecycle wrote %v", w.beads.writes)
	}
	// A retried commit step ends again.
	task.EndedAt = w.ends(300)
	w.life.Sweep(context.Background())
	if len(runs.calls) != 2 {
		t.Errorf("calls = %v", runs.calls)
	}
}

func TestRunFlowSettleIsRetried(t *testing.T) {
	w, runs, f := runWorld(t)
	f.State, f.CommitTaskID = flow.StateRejected, ""
	runs.err = errors.New("bd is down")
	w.life.Sweep(context.Background())
	w.life.Sweep(context.Background()) // backed off
	if len(runs.calls) != 1 || f.BeadSynced != "" {
		t.Fatalf("calls %v, mark %q", runs.calls, f.BeadSynced)
	}
	// A restart forgets the back-off, not that nothing was written.
	runs.err = nil
	w.restart(runs)
	w.life.Sweep(context.Background())
	if len(runs.calls) != 2 || f.BeadSynced != "rejected:100000000000" {
		t.Errorf("calls %v, mark %q", runs.calls, f.BeadSynced)
	}
}

// An end the flow has left is not marked as reported.
func TestRunFlowEndMoved(t *testing.T) {
	w, runs, f := runWorld(t)
	f.State = flow.StateCancelled
	runs.err = ErrRunEndMoved
	w.life.Sweep(context.Background())
	w.life.Sweep(context.Background())
	if len(runs.calls) != 2 || f.BeadSynced != "" {
		t.Errorf("calls %v, mark %q", runs.calls, f.BeadSynced)
	}
}

func TestRunFlowsWithoutASettlerAreLeftAlone(t *testing.T) {
	w, _, f := runWorld(t)
	f.State = flow.StateRejected
	w.life = New(w.flows, w.tasks, w.beads)
	w.expect(w.sweep())
	if f.BeadSynced != "" {
		t.Errorf("mark = %q", f.BeadSynced)
	}
}

func TestRunFlowEnd(t *testing.T) {
	w, _, f := runWorld(t)
	task := w.tasks.tasks["t9"]
	end := func() (RunEnd, bool) { return RunFlowEnd(*f, w.tasks) }
	for _, state := range []flow.State{flow.StatePending, flow.StateRunning} {
		f.State = state
		if _, ok := end(); ok {
			t.Errorf("a %s flow has no end", state)
		}
	}
	for _, state := range []flow.State{flow.StateRejected, flow.StateErrored, flow.StateCancelled} {
		f.State = state
		got, ok := end()
		if !ok || !strings.Contains(got.Why, "ended "+string(state)+" after 2 round(s)") ||
			got.Hint != "Continue it with: singl flow continue --id f1" {
			t.Errorf("%s: %+v %v", state, got, ok)
		}
	}
	f.State = flow.StateAccepted
	if _, ok := end(); ok {
		t.Error("a running commit step is no end")
	}
	for state, want := range map[queue.State]string{
		queue.StateFailed: "its commit step t9 ended failed", queue.StateCancelled: "ended cancelled",
		queue.StateDone: "",
	} {
		task.State, task.EndedAt = state, w.ends(200)
		got, ok := end()
		if !ok || (want == "") != (got.Why == "") || !strings.Contains(got.Why, want) ||
			!strings.Contains(got.Hint, "singl queue retry --id t9") {
			t.Errorf("commit %s: %+v %v", state, got, ok)
		}
	}
	task.State = queue.StateDone
	if got, _ := end(); !got.Until.Equal(*w.ends(200)) {
		t.Errorf("until = %v", got.Until)
	}
	delete(w.tasks.tasks, "t9")
	if got, ok := end(); !ok || got.Sig != "accepted:t9:gone" {
		t.Errorf("gone: %+v %v", got, ok)
	}
	f.CommitTaskID = ""
	if got, ok := end(); !ok || !strings.Contains(got.Why, "no commit step was recorded") {
		t.Errorf("none: %+v %v", got, ok)
	}
}

// RunCommits names one commit per repo that the work added one to.
func TestRunCommits(t *testing.T) {
	api, web := t.TempDir()+"/api", t.TempDir()+"/web"
	for _, dir := range []string{api, web} {
		beadstest.GitRepo(t, dir)
	}
	worktrees := map[string]string{"api": api, "web": web, "gone": web + "-gone"}
	span := WorkSpan{Since: time.Now().Add(-time.Minute), Heads: RunHeads(context.Background(), worktrees)}
	if span.Heads["api"] == "" || span.Heads["gone"] != "" {
		t.Fatalf("heads = %v", span.Heads)
	}
	span.Heads = map[string]string{"api": span.Heads["api"], "web": span.Heads["web"]}
	if _, err := RunCommits(context.Background(), worktrees, span); !errors.Is(err, ErrNoNewCommit) {
		t.Errorf("no work: %v", err)
	}
	beadstest.Git(t, api, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q",
		"--allow-empty", "-m", "work")
	head, err := headOf(context.Background(), api)
	if err != nil {
		t.Fatal(err)
	}
	got, err := RunCommits(context.Background(), worktrees, span)
	if err != nil || len(got) != 1 || got["api"] != head {
		t.Errorf("commits = %v %v, want api %s", got, err, head)
	}
}
