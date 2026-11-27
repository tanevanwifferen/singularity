package local

import (
	"context"
	"errors"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

type startEnv struct {
	*beadsEnv
	apiBeads string
	flows    *localFlowService
	queue    *localQueueService
}

// newStartEnv has a ready bead t-47v and flow and queue services that
// record work without running it.
func newStartEnv(t *testing.T) *startEnv {
	t.Helper()
	e := newBeadsEnv(t)
	s := &startEnv{beadsEnv: e, apiBeads: beadstest.Workspace(t, e.api, "t")}
	e.fake.Set("show", beadstest.Fixture("show_comments.json"))
	q := queue.NewManager(nil, nil)
	store, err := flow.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.queue = &localQueueService{mgr: q, beads: e.beads}
	s.flows = &localFlowService{mgr: flow.NewManager(q, store), beads: e.beads, queue: q}
	return s
}

// writes lists the bd commands that changed something, as argv strings.
func (s *startEnv) writes() []string {
	var out []string
	for _, c := range s.fake.Calls() {
		switch c.Command() {
		case "update", "close", "comment", "create":
			out = append(out, strings.Join(c.Args, " "))
		}
	}
	return out
}

const claimArgv = "update t-47v --status=in_progress --assignee=singularity --actor=singularity --json"

func TestFlowStartFromBead(t *testing.T) {
	s := newStartEnv(t)
	ctx := context.Background()
	f, err := s.flows.Start(ctx, service.FlowStartRequest{
		BeadID: "t-47v", WorkDir: s.api, Goal: "mind the edge cases", Project: "x",
	})
	if err != nil {
		t.Fatal(err)
	}
	if f.BeadID != "t-47v" || f.BeadsDir != s.apiBeads || f.Title != "t-47v: First issue" {
		t.Errorf("flow = %+v", f)
	}
	for _, want := range []string{"Bead: t-47v", "Do the first thing", "## Acceptance criteria", "It works", "## Design", "## Notes",
		"## Additional instructions\n\nmind the edge cases"} {
		if !strings.Contains(f.Goal, want) {
			t.Errorf("goal lacks %q:\n%s", want, f.Goal)
		}
	}
	if got := s.writes(); len(got) != 1 || got[0] != claimArgv {
		t.Errorf("bd writes = %q", got)
	}

	// An explicit title wins.
	f, err = s.flows.Start(ctx, service.FlowStartRequest{BeadID: "t-47v", WorkDir: s.api, Title: "mine"})
	if err != nil || f.Title != "mine" {
		t.Errorf("title = %v, %v", f, err)
	}
}

func TestFlowStartFromBeadRefusals(t *testing.T) {
	s := newStartEnv(t)
	ctx := context.Background()
	flows := func() int { got, _ := s.flows.mgr.List(nil); return len(got) }
	start := func(req service.FlowStartRequest) error {
		_, err := s.flows.Start(ctx, req)
		return err
	}

	// The bead belongs to the project that owns the work dir.
	err := start(service.FlowStartRequest{BeadID: "t-47v", WorkDir: s.api, Project: "proj-y"})
	if !errors.Is(err, service.ErrInvalidRequest) || !strings.Contains(err.Error(), "proj-y") || !strings.Contains(err.Error(), "proj-x") {
		t.Errorf("wrong project = %v", err)
	}
	// y has no beads, whatever the caller's cwd or other projects have.
	if err := start(service.FlowStartRequest{BeadID: "t-47v", WorkDir: s.other}); !errors.Is(err, service.ErrBeadsNotInitialized) {
		t.Errorf("not initialised = %v", err)
	}
	if err := start(service.FlowStartRequest{BeadID: "t-47v", WorkDir: s.api, IssueKey: "PROJ-1"}); !errors.Is(err, service.ErrInvalidRequest) {
		t.Errorf("bead and jira = %v", err)
	}
	// A request that cannot start leaves the bead alone.
	if err := start(service.FlowStartRequest{BeadID: "t-47v", WorkDir: s.api, Opts: service.TaskOptions{UseWorktree: true}}); !errors.Is(err, service.ErrInvalidRequest) {
		t.Errorf("worktree = %v", err)
	}
	if got := s.writes(); len(got) != 0 {
		t.Errorf("refused starts wrote %q", got)
	}

	// Another actor holds the bead: bd's reason comes through.
	s.fake.Fail("update", 1, beadstest.Fixture("update_refused.json"), beadstest.Fixture("update_refused.err"))
	err = start(service.FlowStartRequest{BeadID: "t-47v", WorkDir: s.api})
	if !errors.Is(err, service.ErrBeadsFailed) || !strings.Contains(err.Error(), `held by "bob"`) {
		t.Errorf("held = %v", err)
	}
	s.fake.Set("show", beadstest.Fixture("close.json"))
	if err := start(service.FlowStartRequest{BeadID: "t-47v", WorkDir: s.api}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("closed bead = %v", err)
	}
	s.fake.Fail("show", 1, beadstest.Fixture("show_missing.json"), beadstest.Fixture("show_missing.err"))
	if err := start(service.FlowStartRequest{BeadID: "t-zzz", WorkDir: s.api}); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("missing bead = %v", err)
	}
	if n := flows(); n != 0 {
		t.Errorf("%d flows were recorded by refused starts", n)
	}
}

// bd refuses to close a blocked issue, so work on one is refused before
// anything is claimed: the bead could never be closed afterwards.
func TestBlockedBeadIsRefused(t *testing.T) {
	s := newStartEnv(t)
	ctx := context.Background()
	s.fake.Set("show", beadstest.Fixture("show.json")) // t-2f0, blocked by the open t-47v

	_, flowErr := s.flows.Start(ctx, service.FlowStartRequest{BeadID: "t-2f0", WorkDir: s.api})
	_, queueErr := s.queue.Add(ctx, []service.TaskSpec{{BeadID: "t-2f0", WorkDir: s.api}})
	for name, err := range map[string]error{"flow": flowErr, "queue": queueErr} {
		if !errors.Is(err, service.ErrConflict) {
			t.Fatalf("%s: err = %v", name, err)
		}
		for _, want := range []string{"t-2f0 is blocked by t-47v", "singl beads dep remove --project proj-x --id t-2f0 --on t-47v"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: error lacks %q: %v", name, want, err)
			}
		}
	}
	if got := s.writes(); len(got) != 0 {
		t.Errorf("a refused start wrote %q", got)
	}

	// A finished blocker blocks nothing.
	s.fake.Set("show", strings.Replace(beadstest.Fixture("show.json"),
		"\"status\": \"open\",\n        \"priority\": 1", "\"status\": \"closed\",\n        \"priority\": 1", 1))
	if _, err := s.flows.Start(ctx, service.FlowStartRequest{BeadID: "t-2f0", WorkDir: s.api}); err != nil {
		t.Errorf("closed blocker: %v", err)
	}
}

// A flow from a bead records where its repositories stood before any agent
// ran, which is what "a new commit" is measured against.
func TestFlowStartFromBeadRecordsHeads(t *testing.T) {
	s := newStartEnv(t)
	f, err := s.flows.Start(context.Background(), service.FlowStartRequest{BeadID: "t-47v", WorkDir: s.api})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.BeadHeads) != 1 || len(f.BeadHeads["."]) != 40 {
		t.Errorf("bead heads = %v", f.BeadHeads)
	}
}

func TestQueueAddFromBead(t *testing.T) {
	s := newStartEnv(t)
	tasks, err := s.queue.Add(context.Background(), []service.TaskSpec{{BeadID: "t-47v", WorkDir: s.api, Prompt: "also test it"}})
	if err != nil {
		t.Fatal(err)
	}
	task := tasks[0]
	if task.BeadID != "t-47v" || task.BeadsDir != s.apiBeads || task.Title != "t-47v: First issue" {
		t.Errorf("task = %+v", task)
	}
	for _, want := range []string{"Bead: t-47v", "## Additional instructions\n\nalso test it", queuedCommitSentence} {
		if !strings.Contains(task.Prompt, want) {
			t.Errorf("prompt lacks %q:\n%s", want, task.Prompt)
		}
	}
	if got := s.writes(); len(got) != 1 || got[0] != claimArgv {
		t.Errorf("bd writes = %q", got)
	}
}

func TestQueueAddFromBeadIsAllOrNothing(t *testing.T) {
	s := newStartEnv(t)
	ctx := context.Background()
	// A bad bead anywhere in a batch: nothing is claimed.
	_, err := s.queue.Add(ctx, []service.TaskSpec{
		{BeadID: "t-47v", WorkDir: s.api},
		{BeadID: "bad id", WorkDir: s.api},
	})
	if !errors.Is(err, service.ErrInvalidRequest) || len(s.writes()) != 0 {
		t.Errorf("err = %v, writes = %q", err, s.writes())
	}
	// A task that merges back by itself cannot say whether it did.
	_, err = s.queue.Add(ctx, []service.TaskSpec{{BeadID: "t-47v", WorkDir: s.api, Opts: service.TaskOptions{UseWorktree: true}}})
	if !errors.Is(err, service.ErrInvalidRequest) || !strings.Contains(err.Error(), "use_worktree") || len(s.writes()) != 0 {
		t.Errorf("use_worktree = %v, writes = %q", err, s.writes())
	}
	// The queue refusing the batch after the claim releases the claim.
	_, err = s.queue.Add(ctx, []service.TaskSpec{{BeadID: "t-47v", WorkDir: s.api, After: []string{"t999"}}})
	if !errors.Is(err, service.ErrInvalidRequest) {
		t.Fatalf("err = %v", err)
	}
	got := s.writes()
	if len(got) != 3 || got[0] != claimArgv ||
		got[1] != "update t-47v --status=open --assignee= --actor=singularity --json" ||
		!strings.HasPrefix(got[2], "comment t-47v --stdin --actor=singularity") {
		t.Errorf("writes = %q", got)
	}
}

// An accepted flow whose commit step is still running is what the bead
// lifecycle works from, so it cannot be removed yet.
func TestRemoveWaitsForBeadCommit(t *testing.T) {
	s := newStartEnv(t)
	ctx := context.Background()
	f, err := s.flows.Start(ctx, service.FlowStartRequest{BeadID: "t-47v", WorkDir: s.api})
	if err != nil {
		t.Fatal(err)
	}
	commit, err := s.queue.mgr.Add([]queue.TaskSpec{{Prompt: "commit", WorkDir: s.api, QueueID: f.QueueID}})
	if err != nil {
		t.Fatal(err)
	}
	// An accepted record with a live commit task, as the reconciler
	// leaves one.
	store, err := flow.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	accepted := *f
	accepted.State, accepted.CommitTaskID = flow.StateAccepted, commit[0].ID
	if err := store.Save(&accepted); err != nil {
		t.Fatal(err)
	}
	mgr := flow.NewManager(s.queue.mgr, store)
	mgr.Restore()
	s.flows.mgr = mgr

	err = s.flows.Remove(ctx, f.ID)
	if !errors.Is(err, service.ErrConflict) || !strings.Contains(err.Error(), commit[0].ID) {
		t.Fatalf("remove = %v", err)
	}
	if err := s.queue.mgr.Cancel(commit[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := s.flows.Remove(ctx, f.ID); err != nil {
		t.Errorf("remove after the commit step ended = %v", err)
	}
}
