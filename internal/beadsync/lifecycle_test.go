package beadsync

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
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
}

func (b *fakeBeads) ShowIn(context.Context, string, string) (*beads.Issue, error) {
	return &beads.Issue{ID: "t-1", Status: b.status}, b.showErr
}

func (b *fakeBeads) CloseAsDaemon(_ context.Context, dir, id, reason string) error {
	if b.failing != nil {
		return b.failing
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
	w.life.commits = func(context.Context, string, time.Time) (string, error) { return "commit abc123", nil }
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

func headHash(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func TestWorkDirCommits(t *testing.T) {
	ctx := context.Background()
	repo := filepath.Join(t.TempDir(), "repo")
	beadstest.GitRepo(t, repo)
	got, err := WorkDirCommits(ctx, repo, time.Now())
	if err != nil || got != "commit "+headHash(t, repo) {
		t.Errorf("single repo: %q, %v", got, err)
	}

	// A workflow directory: only the repos committed to since the work
	// started are named.
	wf := t.TempDir()
	api, web := filepath.Join(wf, "api"), filepath.Join(wf, "group", "web")
	beadstest.GitRepo(t, api)
	beadstest.GitRepo(t, web)
	since := time.Now().Add(time.Hour)
	got, err = WorkDirCommits(ctx, wf, since)
	if err != nil || !strings.Contains(got, headHash(t, api)) || !strings.Contains(got, headHash(t, web)) {
		t.Errorf("nothing new names all: %q, %v", got, err)
	}
	t.Setenv("GIT_COMMITTER_DATE", fmt.Sprintf("@%d +0000", since.Add(time.Hour).Unix()))
	beadstest.Git(t, web, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "work")
	got, err = WorkDirCommits(ctx, wf, since)
	if err != nil || got != fmt.Sprintf("commit %s (%s)", headHash(t, web), filepath.Join("group", "web")) {
		t.Errorf("one new commit: %q, %v", got, err)
	}

	if _, err := WorkDirCommits(ctx, filepath.Join(wf, "missing"), since); err == nil {
		t.Error("a missing directory must be an error")
	}
}
