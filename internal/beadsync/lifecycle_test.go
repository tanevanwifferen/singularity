package beadsync

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
)

type fakeFlows struct{ flows map[string]*flow.Flow }

func (f *fakeFlows) List([]flow.State) ([]flow.Flow, error) {
	var out []flow.Flow
	for _, fl := range f.flows {
		out = append(out, *fl)
	}
	return out, nil
}

func (f *fakeFlows) MarkBeadSynced(id, sig string) error {
	f.flows[id].BeadSynced = sig
	return nil
}

type fakeTasks struct{ tasks map[string]*queue.Task }

func (q *fakeTasks) Get(id string) (queue.Task, error) {
	t, ok := q.tasks[id]
	if !ok {
		return queue.Task{}, queue.ErrNotFound
	}
	return *t, nil
}

func (q *fakeTasks) List(string, []queue.State) ([]queue.Task, error) {
	var out []queue.Task
	for _, t := range q.tasks {
		out = append(out, *t)
	}
	return out, nil
}

func (q *fakeTasks) MarkBeadSynced(id, sig string) error {
	q.tasks[id].BeadSynced = sig
	return nil
}

// fakeBeads records every write.
type fakeBeads struct {
	status  string
	writes  []string
	showErr error
	failing error
	refusal error
}

func (b *fakeBeads) ShowIn(context.Context, string, string) (*beads.Issue, error) {
	return &beads.Issue{ID: "t-1", Status: b.status}, b.showErr
}

func (b *fakeBeads) CloseAsDaemon(_ context.Context, dir, id, reason string) error {
	if b.failing != nil {
		return b.failing
	}
	if b.refusal != nil {
		return b.refusal
	}
	b.writes, b.status = append(b.writes, fmt.Sprintf("close %s %s: %s", dir, id, reason)), "closed"
	return nil
}

func (b *fakeBeads) CommentAsDaemon(_ context.Context, dir, id, text string) error {
	if b.failing != nil {
		return b.failing
	}
	b.writes = append(b.writes, fmt.Sprintf("comment %s %s: %s", dir, id, text))
	return nil
}

type world struct {
	t     *testing.T
	flows *fakeFlows
	tasks *fakeTasks
	beads *fakeBeads
	life  *Lifecycle
	clock time.Time
	// commitErr is what reading the commit of the work fails with.
	commitErr error
}

func newWorld(t *testing.T) *world {
	w := &world{
		t:     t,
		flows: &fakeFlows{flows: map[string]*flow.Flow{}},
		tasks: &fakeTasks{tasks: map[string]*queue.Task{}},
		beads: &fakeBeads{status: "in_progress"},
		clock: time.Unix(1_800_000_000, 0),
	}
	w.life = New(w.flows, w.tasks, w.beads)
	w.life.now = func() time.Time { return w.clock }
	w.life.commits = func(context.Context, string, WorkSpan) (string, error) {
		return "commit abc123", w.commitErr
	}
	return w
}

// sweep runs one sweep and returns what it wrote.
func (w *world) sweep() []string {
	before := len(w.beads.writes)
	w.life.Sweep(context.Background())
	return w.beads.writes[before:]
}

func (w *world) ends(at int64) *time.Time { t := time.Unix(at, 0); return &t }

func (w *world) addFlow(state flow.State) *flow.Flow {
	f := &flow.Flow{ID: "f1", BeadID: "t-1", BeadsDir: "/x/.beads", State: state,
		WorkDir: "/x/wt", Rounds: []*flow.Round{{N: 1}, {N: 2}}, EndedAt: w.ends(100)}
	w.flows.flows[f.ID] = f
	return f
}

func (w *world) expect(got []string, wants ...string) {
	w.t.Helper()
	if len(wants) == 0 {
		if len(got) != 0 {
			w.t.Errorf("wrote %q, want nothing", got)
		}
		return
	}
	if len(got) != 1 {
		w.t.Fatalf("wrote %q, want one write", got)
	}
	for _, want := range wants {
		if !strings.Contains(got[0], want) {
			w.t.Errorf("write %q lacks %q", got[0], want)
		}
	}
}

func TestAcceptedFlowClosesAfterCommit(t *testing.T) {
	w := newWorld(t)
	f := w.addFlow(flow.StateAccepted)
	f.CommitTaskID = "t5"
	commit := &queue.Task{ID: "t5", State: queue.StateRunning}
	w.tasks.tasks["t5"] = commit

	w.expect(w.sweep()) // the commit step is still running

	commit.State, commit.EndedAt = queue.StateDone, w.ends(200)
	w.expect(w.sweep(), "close /x/.beads t-1", "flow f1 accepted in round 2", "commit abc123")
	w.expect(w.sweep())

	// Removing the flow's queue later must not comment on a closed bead.
	delete(w.tasks.tasks, "t5")
	w.expect(w.sweep())
}

func TestAcceptedFlowWithFailedCommit(t *testing.T) {
	w := newWorld(t)
	f := w.addFlow(flow.StateAccepted)
	f.CommitTaskID = "t5"
	commit := &queue.Task{ID: "t5", State: queue.StateFailed, EndedAt: w.ends(200)}
	w.tasks.tasks["t5"] = commit
	w.expect(w.sweep(), "comment", "flow f1 was accepted", "commit step t5 ended failed", "left in_progress")
	w.expect(w.sweep())

	// A successful retry of the commit step then closes the bead.
	commit.State, commit.EndedAt = queue.StateDone, w.ends(300)
	w.expect(w.sweep(), "close", "commit abc123")
}

func TestAcceptedFlowWithoutCommitTask(t *testing.T) {
	w := newWorld(t)
	w.addFlow(flow.StateAccepted)
	w.expect(w.sweep(), "comment", "no commit step was recorded")
	w.expect(w.sweep())
}

func TestUnacceptedFlowCommentsOncePerEnding(t *testing.T) {
	for _, state := range []flow.State{flow.StateRejected, flow.StateErrored, flow.StateCancelled} {
		w := newWorld(t)
		f := w.addFlow(state)
		w.expect(w.sweep(), "comment /x/.beads t-1", "flow f1 ended "+string(state), "left in_progress", "flow continue --id f1")
		w.expect(w.sweep())

		// Restarting the daemon repeats nothing: the mark is on the record.
		again := New(w.flows, w.tasks, w.beads)
		again.Sweep(context.Background())
		if len(w.beads.writes) != 1 {
			t.Fatalf("%s: a new lifecycle wrote again: %q", state, w.beads.writes)
		}

		// Continued, then ended again: reported again.
		f.State = flow.StateRunning
		w.expect(w.sweep())
		f.State, f.EndedAt = state, w.ends(500)
		w.expect(w.sweep(), "ended "+string(state))
	}
}

func TestLiveAndBeadlessFlowsAreLeftAlone(t *testing.T) {
	w := newWorld(t)
	w.addFlow(flow.StateRunning)
	w.flows.flows["f2"] = &flow.Flow{ID: "f2", State: flow.StateRejected}
	w.expect(w.sweep())
}

func TestTaskLifecycle(t *testing.T) {
	w := newWorld(t)
	task := &queue.Task{ID: "t9", BeadID: "t-1", BeadsDir: "/x/.beads", State: queue.StateRunning}
	w.tasks.tasks["t9"] = task
	w.expect(w.sweep())

	task.State, task.Error, task.EndedAt = queue.StateFailed, "agent crashed", w.ends(10)
	w.expect(w.sweep(), "comment", "task t9 ended failed", "agent crashed", "left in_progress")
	w.expect(w.sweep())

	// `queue retry` and a second failure are a new ending.
	task.EndedAt = w.ends(20)
	w.expect(w.sweep(), "comment")

	task.State, task.EndedAt = queue.StateDone, w.ends(30)
	w.expect(w.sweep(), "close", "queue task t9 done", "commit abc123")
	w.expect(w.sweep())
}

func TestAlreadyClosedIsOnlyMarked(t *testing.T) {
	w := newWorld(t)
	w.beads.status = "closed"
	w.tasks.tasks["t9"] = &queue.Task{ID: "t9", BeadID: "t-1", BeadsDir: "/x/.beads", State: queue.StateDone, EndedAt: w.ends(1)}
	w.expect(w.sweep())
	if got := w.tasks.tasks["t9"].BeadSynced; !strings.HasSuffix(got, closedMark) {
		t.Errorf("mark = %q", got)
	}
}

func TestBdFailureIsRetriedWithBackoff(t *testing.T) {
	w := newWorld(t)
	f := w.addFlow(flow.StateRejected)
	w.beads.failing = errors.New("bd exploded")
	w.expect(w.sweep())
	if f.BeadSynced != "" {
		t.Fatalf("a failed write was marked: %q", f.BeadSynced)
	}
	w.beads.failing = nil
	w.expect(w.sweep()) // still backing off
	w.clock = w.clock.Add(sweepInterval + time.Second)
	w.expect(w.sweep(), "comment")
	if f.BeadSynced == "" {
		t.Error("not marked after succeeding")
	}
}

func TestDeletedBeadIsGivenUp(t *testing.T) {
	w := newWorld(t)
	w.tasks.tasks["t9"] = &queue.Task{ID: "t9", BeadID: "t-1", BeadsDir: "/x/.beads", State: queue.StateDone, EndedAt: w.ends(1)}
	w.beads.showErr = fmt.Errorf("%w: gone", beads.ErrIssueNotFound)
	w.expect(w.sweep())
	if w.tasks.tasks["t9"].BeadSynced == "" {
		t.Error("a bead that no longer exists must not be retried forever")
	}
}

func TestStartNotifyStop(t *testing.T) {
	w := newWorld(t)
	w.life.Notify()
	w.life.Notify() // never blocks
	w.life.Start()
	w.life.Stop()
	New(nil, nil, w.beads).Stop() // never started
}

// Work that ends well but added no commit must not close its bead with the
// hash of some earlier one.
func TestNoNewCommitLeavesTheBeadOpen(t *testing.T) {
	w := newWorld(t)
	w.commitErr = fmt.Errorf("%w in /x/wt since the work started", ErrNoNewCommit)
	task := &queue.Task{ID: "t9", BeadID: "t-1", BeadsDir: "/x/.beads", State: queue.StateDone, EndedAt: w.ends(1)}
	w.tasks.tasks["t9"] = task
	got := w.sweep()
	w.expect(got, "comment /x/.beads t-1", "queue task t9 done, but there is no new commit in /x/wt",
		"left in_progress", "singl beads close --repo /x --id t-1 --force")
	if strings.Contains(got[0], "abc123") {
		t.Errorf("the comment names a commit that is not the work's: %q", got[0])
	}
	w.expect(w.sweep()) // said once
	New(w.flows, w.tasks, w.beads).Sweep(context.Background())
	if len(w.beads.writes) != 1 || w.beads.status == "closed" {
		t.Fatalf("after a restart: %q, status %s", w.beads.writes, w.beads.status)
	}

	// A retry that commits closes the bead.
	w.commitErr, task.EndedAt = nil, w.ends(2)
	w.expect(w.sweep(), "close", "commit abc123")
}

func TestFlowWithoutNewCommit(t *testing.T) {
	w := newWorld(t)
	w.commitErr = ErrNoNewCommit
	f := w.addFlow(flow.StateAccepted)
	f.CommitTaskID = "t5"
	commit := &queue.Task{ID: "t5", State: queue.StateDone, EndedAt: w.ends(200)}
	w.tasks.tasks["t5"] = commit
	w.expect(w.sweep(), "comment", "flow f1 accepted in round 2, but there is no new commit")
	w.expect(w.sweep())

	// Removing the flow's queue afterwards adds no second explanation.
	delete(w.tasks.tasks, "t5")
	w.expect(w.sweep())

	// A retried commit step that does commit closes the bead.
	commit.EndedAt, w.commitErr = w.ends(300), nil
	w.tasks.tasks["t5"] = commit
	w.expect(w.sweep(), "close", "commit abc123")
}

func TestUnreadableCommitIsRetried(t *testing.T) {
	w := newWorld(t)
	w.commitErr = errors.New("git timed out")
	task := &queue.Task{ID: "t9", BeadID: "t-1", BeadsDir: "/x/.beads", State: queue.StateDone, EndedAt: w.ends(1)}
	w.tasks.tasks["t9"] = task
	w.expect(w.sweep())
	if task.BeadSynced != "" {
		t.Fatalf("marked without having written: %q", task.BeadSynced)
	}
	w.commitErr, w.clock = nil, w.clock.Add(sweepInterval+time.Second)
	w.expect(w.sweep(), "close", "commit abc123")
}

// A close bd refuses (an agent added a blocker or a child while it worked)
// is explained on the bead once instead of being retried silently.
func TestRefusedCloseIsExplainedOnce(t *testing.T) {
	w := newWorld(t)
	w.beads.refusal = &beads.BdError{Args: []string{"close"}, ExitCode: 1,
		Stderr: "cannot close blocked issue: t-1 is blocked by [t-2] (use --force to override)"}
	task := &queue.Task{ID: "t9", BeadID: "t-1", BeadsDir: "/x/.beads", State: queue.StateDone, EndedAt: w.ends(1)}
	w.tasks.tasks["t9"] = task
	w.expect(w.sweep(), "comment /x/.beads t-1", "bd refused to close the bead", "blocked by [t-2]",
		"commit abc123", "left in_progress")
	for range 3 {
		w.clock = w.clock.Add(maxBackoff)
		w.expect(w.sweep())
	}
	if !strings.Contains(task.BeadSynced, heldMark) {
		t.Errorf("mark = %q", task.BeadSynced)
	}
}
