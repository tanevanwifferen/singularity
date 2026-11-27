package main

// What happens to a run's flow after another flow has worked: its commit step
// cannot be retried, no commit of another flow counts as its own, and its end,
// written again, does not make it the last flow.

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
)

// queueCmd runs `singl queue <args>` against the daemon.
func (h *featureHarness) queueCmd(args ...string) (int, string) {
	h.t.Helper()
	code, _, errOut := capture(h.t, func() int { return cmdQueue(context.Background(), args[0], args[1:]) })
	return code, errOut
}

func (h *featureHarness) flowCmd(args ...string) (int, string) {
	h.t.Helper()
	code, _, errOut := capture(h.t, func() int { return cmdFlow(context.Background(), args[0], args[1:]) })
	return code, errOut
}

// noRetry wants `queue retry` of the task to be refused, with each of wants,
// and to leave the task as it was.
func (h *featureHarness) noRetry(task string, wants ...string) {
	h.t.Helper()
	before := h.task(task).State
	code, errOut := h.queueCmd("retry", "--id", task)
	if code != 1 {
		h.t.Errorf("queue retry %s: exit %d, want 1: %s", task, code, errOut)
	}
	mustContain(h.t, "retry of "+task, errOut, wants...)
	if got := h.task(task).State; got != before {
		h.t.Errorf("refused retry of %s: the task went from %s to %s", task, before, got)
	}
}

// failedCommit runs a flow for ids that writes file, is accepted, and whose
// commit step errors. It returns the flow and the commit task.
func (h *featureHarness) failedCommit(file string, ids ...string) (string, string) {
	h.t.Helper()
	f := h.flow("--beads", strings.Join(ids, ","))
	results := make([]string, len(ids))
	for i, id := range ids {
		results[i] = id + "=met"
	}
	h.round(f.ID, 1, h.writes(file), verdict("accept", results...))
	h.await("the commit step", func() bool { return h.getFlow(f.ID).CommitTaskID != "" })
	commit := h.getFlow(f.ID).CommitTaskID
	h.finishTask(commit, "error", nil)
	h.sweepBeads()
	return f.ID, commit
}

func (h *featureHarness) assertNotOnBranch(id string) {
	h.t.Helper()
	run, _ := h.runs.Get("fr1")
	if entry := run.Beads[id]; entry.State != "failed" || len(entry.Commits) != 0 {
		h.t.Errorf("%s = %+v, want failed with no commit", id, entry)
	}
	got := h.bd.Issue(id)
	if got.Metadata.String("singl.state") != "failed" || got.Metadata.String("singl.commits") != "" ||
		slices.Contains(got.Labels, "singl:on-branch") {
		h.t.Errorf("%s in bd = %v %v", id, got.Labels, got.Metadata)
	}
}

// A's commit step fails, B removes A's file and commits its own. A's commit
// step, retried, must not mark A's bead done with B's commit.
func TestFeatureNoCommitRetryAfterALaterFlow(t *testing.T) {
	h := startSmall(t)
	a, commit := h.failedCommit("api/a.txt", "px-e1.4")
	b := h.flow("--beads", "px-e1.1")
	mustContain(t, "goal of the second flow", b.Goal, "in: api.",
		"These earlier flows of the run marked nothing as done, so changes may be theirs:\n\n"+
			"- flow "+a+" (beads px-e1.4) was accepted in round 1 but its commit step "+commit+" ended failed",
		"What belongs to any other bead is that bead's work, also when it was rejected or never committed. "+
			"Do not remove, revert or rewrite it.")
	h.round(b.ID, 1, func(task queue.Task) {
		if err := os.Remove(filepath.Join(task.WorkDir, "api/a.txt")); err != nil {
			t.Fatal(err)
		}
		h.writes("api/b.txt")(task)
	}, verdict("accept", "px-e1.1=met"))
	h.commitStep(b.ID, h.worktree("api"))
	h.sweepBeads()

	h.noRetry(commit, "no task of flow "+a+" can be retried", "flow "+b.ID+" of feature run fr1 has worked since",
		"singl feature flow --run fr1")
	h.assertNotOnBranch("px-e1.4")

	// Should the task run all the same, its end marks nothing either.
	written := func() string {
		run, _ := h.runs.Get("fr1")
		got := run.FlowResults[a]
		return got.Outcome + " " + got.Reason + " " + got.At.String()
	}
	before := written()
	if err := h.queue.Retry(commit); err != nil {
		t.Fatal(err)
	}
	h.finishTask(commit, "complete", nil)
	h.restartDaemon()
	h.sweepBeads()
	h.assertNotOnBranch("px-e1.4")
	h.assertComments("px-e1.4", "ended failed")
	if got := written(); got != before {
		t.Errorf("written = %q, want %q", got, before)
	}
	got := h.wait(0)
	if got.Outcome != "idle" || got.Flow == nil || got.Flow.ID != b.ID || !slices.Equal(got.Next.Failed, []string{"px-e1.4"}) {
		t.Errorf("wait = %+v %+v", got.FeatureProgress, got.Flow)
	}
}

// The answer of a flow that makes a retry impossible says so.
func TestFeatureFlowSaysWhatCannotBeRetried(t *testing.T) {
	h := startSmall(t)
	a, _ := h.failedCommit("api/a.txt", "px-e1.4")
	code, out, errOut := h.feature("flow", "--run", "fr1", "--beads", "px-e1.1")
	if code != 0 {
		t.Fatal(errOut)
	}
	mustContain(t, "markdown", out, "flow "+a+" was accepted, but its commit step did not mark its beads")
}

// A flow that goes on after another one has worked counts its commits from
// that point, also after a restart: the other flow's commit is not its own.
func TestFeatureContinueAfterAnotherFlow(t *testing.T) {
	for name, commits := range map[string]bool{"without a commit of its own": false, "with its own commit": true} {
		t.Run(name, func(t *testing.T) {
			h := startSmall(t)
			a := h.flow("--beads", "px-e1.4", "--max-rounds", "1")
			h.round(a.ID, 1, nil, verdict("reject", "px-e1.4=not_met"))
			h.sweepBeads()
			b := h.acceptedAndCommitted("b.txt", "px-e1.1")
			h.sweepBeads()
			if code, errOut := h.flowCmd("continue", "--id", a.ID); code != 0 {
				t.Fatal(errOut)
			}
			h.restartDaemon()
			h.round(a.ID, 2, h.writes("api/a.txt"), verdict("accept", "px-e1.4=met"))
			if commits {
				h.commitStep(a.ID, h.worktree("api"))
			} else {
				h.commitStep(a.ID) // the agent says it is done and committed nothing
			}
			h.sweepBeads()
			got := h.wait(map[bool]int{true: 0, false: 1}[commits])
			if got.Flow == nil || got.Flow.ID != a.ID {
				t.Errorf("wait names %+v, want %s, which went on after %s", got.Flow, a.ID, b)
			}
			if !commits {
				if !strings.Contains(got.Reason, "no new commit") {
					t.Errorf("reason = %q", got.Reason)
				}
				h.assertNotOnBranch("px-e1.4")
				return
			}
			head := gitOut(t, h.worktree("api"), "rev-parse", "HEAD")
			if got := h.bd.Issue("px-e1.4").Metadata.String("singl.commits"); got != "api@"+head {
				t.Errorf("singl.commits = %q, want api@%s", got, head)
			}
		})
	}
}

// A flow that goes on with no other flow in between still counts what it
// committed before.
func TestFeatureContinueAloneKeepsItsCommits(t *testing.T) {
	h := startSmall(t)
	f := h.flow("--beads", "px-e1.4", "--max-rounds", "1")
	h.round(f.ID, 1, func(task queue.Task) {
		h.writes("api/a.txt")(task)
		commitAll(t, h.worktree("api"))
	}, verdict("reject", "px-e1.4=not_met"))
	h.sweepBeads()
	if code, errOut := h.flowCmd("continue", "--id", f.ID); code != 0 {
		t.Fatal(errOut)
	}
	h.round(f.ID, 2, nil, verdict("accept", "px-e1.4=met"))
	h.commitStep(f.ID)
	h.sweepBeads()
	h.assertComments("px-e1.4", "ended rejected", "done on branch")
}

// A refused `flow continue` leaves the point to count from as it was.
func TestFeatureRefusedContinueChangesNoRecord(t *testing.T) {
	h := startSmall(t)
	a := h.flow("--beads", "px-e1.4", "--max-rounds", "1")
	h.round(a.ID, 1, nil, verdict("reject", "px-e1.4=not_met"))
	h.sweepBeads()
	b := h.acceptedAndCommitted("b.txt", "px-e1.1")
	h.sweepBeads()
	if code, errOut := h.flowCmd("continue", "--id", a.ID, "--rounds", "50"); code != 1 {
		t.Fatalf("continue past the ceiling: %d %s", code, errOut)
	}
	run, _ := h.runs.Get("fr1")
	if run.LastWorker() != b || len(run.WorkBases) != 0 || run.FlowResults[a.ID] == nil {
		t.Errorf("record = last %s, bases %v, result %v", run.LastWorker(), run.WorkBases, run.FlowResults[a.ID])
	}
}

// `queue retry` puts an agent into the run's worktree, so it must not make a
// second flow of the run work.
func TestFeatureQueueRetryKeepsOneLiveFlow(t *testing.T) {
	h := startSmall(t)
	a, commit := h.failedCommit("api/a.txt", "px-e1.4")
	b := h.flow("--beads", "px-e1.1")
	h.await("round 1", func() bool { return len(h.getFlow(b.ID).Rounds) == 1 })
	work := h.getFlow(b.ID).Rounds[0].WorkTaskID
	h.await("the work step", func() bool { return h.task(work).State == queue.StateRunning })
	h.noRetry(commit, "flow "+b.ID+" of feature run fr1 is live")
	h.noRetry(h.getFlow(a).Rounds[0].WorkTaskID, "flow "+b.ID+" of feature run fr1 is live")

	// Ended, and not written yet.
	h.round(b.ID, 1, h.writes("api/b.txt"), verdict("accept", "px-e1.1=met"))
	h.commitStep(b.ID, h.worktree("api"))
	h.noRetry(commit, "flow "+b.ID+" of feature run fr1 has ended, but what that means for its beads is not written yet")
	h.sweepBeads()
	h.noRetry(commit, "has worked since")

	// Of the last flow, only the commit step: the flow learns of no other.
	last := h.getFlow(b.ID)
	h.noRetry(last.Rounds[0].WorkTaskID, "only the commit step of an accepted flow can be retried",
		"singl flow retry-step --id "+b.ID)
	h.noRetry(last.Rounds[0].ReviewTaskID, "only the commit step")
	if code, errOut := h.queueCmd("retry", "--id", last.CommitTaskID); code != 0 {
		t.Fatalf("retry of the last commit step: %s", errOut)
	}
	h.await("the retry", func() bool { return h.task(last.CommitTaskID).State == queue.StateRunning })
	h.refused([]string{"flow " + b.ID + " of feature run fr1 is live"}, "flow", "--run", "fr1", "--beads", "px-e1.4")
}

// A task that was in the directory before the run cannot come back into it,
// and an ended run's flows take no retry.
func TestFeatureQueueRetryOfOtherTasks(t *testing.T) {
	h := startSmall(t)
	run, _ := h.runs.Get("fr1")
	tasks, err := h.queue.Add([]queue.TaskSpec{{QueueID: "old", Prompt: "p", WorkDir: run.WorkflowDir}})
	if err != nil {
		t.Fatal(err)
	}
	h.finishTask(tasks[0].ID, "error", nil)
	h.noRetry(tasks[0].ID, "singl feature flow --run fr1")

	_, commit := h.failedCommit("api/a.txt", "px-e1.4")
	if code, _, errOut := h.feature("abandon", "--run", "fr1"); code != 0 {
		t.Fatal(errOut)
	}
	h.noRetry(commit, "feature run fr1 is abandoned")
	// With the run over, the old task is nobody's concern.
	if code, errOut := h.queueCmd("retry", "--id", tasks[0].ID); code != 0 {
		t.Errorf("retry after the run: %s", errOut)
	}
}

// An old flow's end is written again when its queue is removed. The flow that
// worked last still decides what `feature wait` says.
func TestFeatureWaitAfterAnOldFlowEndsAgain(t *testing.T) {
	removeQueue := func(h *featureHarness, flowID string) {
		h.t.Helper()
		if code, errOut := h.queueCmd("remove", "--queue", "flow-"+flowID); code != 0 {
			h.t.Fatal(errOut)
		}
		h.restartDaemon()
		h.sweepBeads()
		h.sweepBeads()
	}
	at := func(h *featureHarness, flowID string) string {
		run, _ := h.runs.Get("fr1")
		return run.FlowResults[flowID].At.String()
	}
	t.Run("marked, then rejected", func(t *testing.T) {
		h := startSmall(t)
		first := h.acceptedAndCommitted("a.txt", "px-e1.4")
		h.sweepBeads()
		second := h.flow("--beads", "px-e1.1", "--max-rounds", "1")
		h.round(second.ID, 1, nil, verdict("reject", "px-e1.1=not_met"))
		h.sweepBeads()
		written, mark := at(h, first), h.getFlow(first).BeadSynced
		removeQueue(h, first)
		if got := h.getFlow(first).BeadSynced; got == mark {
			t.Fatalf("the end of %s was not written again: %q", first, got)
		}
		if got := at(h, first); got != written {
			t.Errorf("an end that changed no bead moved from %s to %s", written, got)
		}
		check := func() {
			got := h.wait(1)
			if got.Outcome != "flow_failed" || got.Flow == nil || got.Flow.ID != second.ID || got.Run.State != "stopped" {
				t.Errorf("wait = %+v %+v", got.FeatureProgress, got.Flow)
			}
		}
		check()
		// Also with the record of the last flow gone.
		if code, errOut := h.flowCmd("remove", "--id", second.ID); code != 0 {
			t.Fatal(errOut)
		}
		check()
	})
	t.Run("commit failed, then marked", func(t *testing.T) {
		h := startSmall(t)
		first, _ := h.failedCommit("api/a.txt", "px-e1.4")
		second := h.acceptedAndCommitted("b.txt", "px-e1.1")
		h.sweepBeads()
		writes := len(h.bd.Writes())
		removeQueue(h, first)
		if got := h.bd.Writes(); len(got) != writes {
			t.Errorf("written for a late end: %v", got[writes:])
		}
		h.assertNotOnBranch("px-e1.4")
		got := h.wait(0)
		if got.Outcome != "idle" || got.Flow == nil || got.Flow.ID != second {
			t.Errorf("wait = %+v %+v", got.FeatureProgress, got.Flow)
		}
	})
}
