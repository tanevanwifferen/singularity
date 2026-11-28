package main

// How the end of a run flow is written: once, across restarts and half-done
// writes; and what `flow continue`, a retried commit step and an abandon do.

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
)

// acceptedAndCommitted runs a flow for ids to its commit, unwritten yet.
func (h *featureHarness) acceptedAndCommitted(file string, ids ...string) string {
	h.t.Helper()
	f := h.flow("--beads", strings.Join(ids, ","))
	results := make([]string, len(ids))
	for i, id := range ids {
		results[i] = id + "=met"
	}
	h.round(f.ID, 1, h.writes(filepath.Join("api", file)), verdict("accept", results...))
	h.commitStep(f.ID, h.worktree("api"))
	return f.ID
}

// assertComments wants each bead to have exactly one comment with each of
// the texts, in order.
func (h *featureHarness) assertComments(id string, wants ...string) {
	h.t.Helper()
	got := h.bd.Comments(id)
	if len(got) != len(wants) {
		h.t.Errorf("%s has comments %q, want %d", id, got, len(wants))
		return
	}
	for i, want := range wants {
		if !strings.Contains(got[i], want) {
			h.t.Errorf("%s comment %d = %q, want %q", id, i, got[i], want)
		}
	}
}

func TestFeatureMarksOnceAcrossRestarts(t *testing.T) {
	h := startSmall(t)
	id := h.acceptedAndCommitted("a.txt", "px-e1.1", "px-e1.4")

	// The daemon dies before the lifecycle wrote anything.
	h.restartDaemon()
	h.sweepBeads()
	writes := len(h.bd.Writes())
	for _, bead := range []string{"px-e1.1", "px-e1.4"} {
		h.assertComments(bead, "done on branch")
		if got := h.bd.Issue(bead).Metadata.String("singl.state"); got != "done_on_branch" {
			t.Errorf("%s = %s", bead, got)
		}
	}
	mark := h.getFlow(id).BeadSynced
	if !strings.HasPrefix(mark, "accepted:") || !strings.Contains(mark, ":done:") {
		t.Errorf("mark = %q", mark)
	}
	// Restarted again, and again: nothing more is written.
	for range 2 {
		h.restartDaemon()
		h.sweepBeads()
		h.sweep()
	}
	// The daemon dies after the run was saved and before the flow was marked.
	if err := h.flows.MarkBeadSynced(id, ""); err != nil {
		t.Fatal(err)
	}
	h.restartDaemon()
	h.sweepBeads()
	if got := h.bd.Writes(); len(got) != writes {
		t.Errorf("written again: %v", got[writes:])
	}
	if got := h.getFlow(id).BeadSynced; got != mark {
		t.Errorf("mark = %q, want %q", got, mark)
	}
	if got := h.wait(0); got.Outcome != "idle" || got.Run.State != "active" {
		t.Errorf("wait = %+v", got.FeatureProgress)
	}
}

// A write that fails half-way is finished later, and no bead gets a comment
// twice, also when bd wrote it and then reported a failure.
func TestFeatureMarkIsFinishedAfterAFailure(t *testing.T) {
	for name, applied := range map[string]bool{"nothing written": false, "written, then failed": true} {
		t.Run(name, func(t *testing.T) {
			h := startSmall(t)
			id := h.acceptedAndCommitted("a.txt", "px-e1.1", "px-e1.4")
			h.bd.FailWhen(applied, "comment", "px-e1.4")
			h.sweepBeads()
			if got := h.getFlow(id).BeadSynced; got != "" {
				t.Fatalf("marked although it failed: %q", got)
			}
			got := h.wait(1, "--timeout", "1")
			if got.Outcome != "timeout" || !strings.Contains(got.Reason, "the last try failed") {
				t.Errorf("wait = %+v", got.FeatureProgress)
			}
			// The first bead is written and recorded, the flow is not done.
			run, _ := h.runs.Get("fr1")
			if run.Beads["px-e1.1"].State != "done_on_branch" || run.Beads["px-e1.4"].State != "in_flow" ||
				run.FlowResults[id] != nil {
				t.Errorf("record = %+v %+v %+v", run.Beads["px-e1.1"], run.Beads["px-e1.4"], run.FlowResults[id])
			}
			h.restartDaemon()
			h.bd.Heal()
			h.sweepBeads()
			h.assertComments("px-e1.1", "done on branch")
			h.assertComments("px-e1.4", "done on branch")
			if got := h.wait(0); got.Outcome != "idle" {
				t.Errorf("wait = %+v", got.FeatureProgress)
			}
		})
	}
}

func TestFeatureFlowContinue(t *testing.T) {
	h := startSmall(t)
	f := h.flow("--beads", "px-e1.1,px-e1.4", "--max-rounds", "1")
	h.round(f.ID, 1, h.writes("api/a.txt"), verdict("reject", "px-e1.1=not_met", "px-e1.4=met"))
	h.sweepBeads()
	for _, id := range f.BeadIDs {
		h.assertComments(id, "feature run fr1: flow f1 ended rejected after 1 round(s); the bead is left in_progress. "+
			"Continue it with: singl flow continue --id f1")
		if got := h.bd.Issue(id); got.Status != "in_progress" || got.Metadata.String("singl.state") != "failed" ||
			len(got.Labels) != 0 {
			t.Errorf("%s = %s %v %v", id, got.Status, got.Metadata, got.Labels)
		}
	}
	got := h.wait(1)
	if got.Outcome != "flow_failed" || !strings.Contains(got.Reason, "flow f1 ended rejected") ||
		got.Run.State != "stopped" || !slices.Equal(got.Next.Failed, []string{"px-e1.1", "px-e1.4"}) {
		t.Errorf("wait = %+v next %+v", got.FeatureProgress, got.Next)
	}
	_, out, errOut := h.feature("wait", "--run", "fr1")
	mustContain(t, "markdown", out, "Feature run `fr1`: flow_failed", "Failed: px-e1.1, px-e1.4")
	mustContain(t, "stderr", errOut, "flow f1 ended rejected")

	cont := func(id string) (int, string) {
		code, _, errOut := capture(t, func() int { return cmdFlow(context.Background(), "continue", []string{"--id", id}) })
		return code, errOut
	}
	if code, errOut := cont(f.ID); code != 0 {
		t.Fatal(errOut)
	}
	run, _ := h.runs.Get("fr1")
	for _, id := range f.BeadIDs {
		if run.Beads[id].State != "in_flow" || run.Beads[id].Flow != "f1" ||
			h.bd.Issue(id).Metadata.String("singl.state") != "in_flow" {
			t.Errorf("continued %s = %+v %v", id, run.Beads[id], h.bd.Issue(id).Metadata)
		}
	}
	if run.State != "active" || run.FlowResults["f1"] != nil {
		t.Errorf("run = %s %v", run.State, run.FlowResults)
	}
	h.refused([]string{"flow f1 of feature run fr1 is live"}, "flow", "--run", "fr1", "--beads", "px-e1.4")
	h.round(f.ID, 2, h.writes("api/b.txt"), verdict("accept", "px-e1.1=met", "px-e1.4=met"))
	h.commitStep(f.ID, h.worktree("api"))
	h.sweepBeads()
	h.assertComments("px-e1.4", "ended rejected", "done on branch")
	if got := h.wait(0); got.Outcome != "idle" || got.Flow.Rounds != 2 {
		t.Errorf("wait = %+v", got.FeatureProgress)
	}

	// A retried step cannot take back what is marked.
	review := h.getFlow(f.ID).Rounds[1].ReviewTaskID
	code, _, errOut := capture(t, func() int {
		return cmdFlow(context.Background(), "retry-step", []string{"--id", f.ID, "--task", review})
	})
	if code != 1 || !strings.Contains(errOut, "px-e1.1 is done_on_branch") {
		t.Errorf("retry-step: %d %s", code, errOut)
	}
}

// A stopped run takes a fix flow for a failed bead; the flow that failed
// cannot go on after that, and not while another flow is at work.
func TestFeatureFixFlowInAStoppedRun(t *testing.T) {
	h := newFlowHarness(t, newFeatureHarness(t,
		testIssue("px-e1", "epic", "E"), testIssue("px-e1.1", "task", "A", dependsOn("parent-child", "px-e1"))))
	h.start()
	f := h.flow("--beads", "px-e1.1")
	if code, _, errOut := capture(t, func() int { return cmdFlow(t.Context(), "cancel", []string{"--id", f.ID}) }); code != 0 {
		t.Fatal(errOut)
	}
	h.sweepBeads()
	h.assertComments("px-e1.1", "flow f1 ended cancelled")
	if got := h.wait(1); got.Run.State != "stopped" || got.Outcome != "flow_failed" {
		t.Errorf("wait = %+v", got.FeatureProgress)
	}
	second := h.flow("--beads", "px-e1.1")
	cont := func() (int, string) {
		code, _, errOut := capture(t, func() int { return cmdFlow(t.Context(), "continue", []string{"--id", f.ID}) })
		return code, errOut
	}
	if code, errOut := cont(); code != 1 || !strings.Contains(errOut, "flow f2 of feature run fr1 is live") {
		t.Errorf("continue beside a live flow: %d %s", code, errOut)
	}
	h.round(second.ID, 1, h.writes("api/a.txt"), verdict("accept", "px-e1.1=met"))
	h.commitStep(second.ID, h.worktree("api"))
	h.sweepBeads()
	if code, errOut := cont(); code != 1 || !strings.Contains(errOut, "px-e1.1 is done_on_branch with flow f2 now") {
		t.Errorf("continue of a flow whose bead moved on: %d %s", code, errOut)
	}
	if got := h.getFlow(f.ID); got.State != "cancelled" {
		t.Errorf("f1 = %s", got.State)
	}
	// The last flow to end counts, and a removed one still does.
	if code, _, errOut := capture(t, func() int { return cmdFlow(t.Context(), "remove", []string{"--id", second.ID}) }); code != 0 {
		t.Fatal(errOut)
	}
	got := h.wait(0)
	if got.Outcome != "idle" || got.Flow == nil || got.Flow.ID != "f2" || got.Run.State != "ready_to_land" {
		t.Errorf("after a removal: %+v", got.FeatureProgress)
	}
	if res := h.status("fr1"); len(res.Flows) != 2 || res.Flows[1].ID != "f2" || !res.Flows[1].Settled ||
		res.Flows[1].State != "accepted" {
		t.Errorf("flows = %+v", res.Flows)
	}
}

// A flow that was there before the run cannot come alive in its worktree.
func TestFeaturePlainFlowStaysOutOfTheRun(t *testing.T) {
	h := startSmall(t)
	run, _ := h.runs.Get("fr1")
	old, err := h.flows.Start(flowStart("an old flow", run.WorkflowDir))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.flows.Cancel(old.ID); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"continue", "--id", old.ID}, {"retry-step", "--id", old.ID, "--task", "t1"}} {
		code, _, errOut := capture(t, func() int { return cmdFlow(t.Context(), args[0], args[1:]) })
		if code != 1 || !strings.Contains(errOut, "singl feature flow --run fr1") {
			t.Errorf("%v: %d %s", args, code, errOut)
		}
	}
}

func TestFeatureCommitStepFails(t *testing.T) {
	h := startSmall(t)
	f := h.flow("--beads", "px-e1.4")
	h.round(f.ID, 1, h.writes("api/a.txt"), verdict("accept", "px-e1.4=met"))
	h.await("the commit step", func() bool { return h.getFlow(f.ID).CommitTaskID != "" })
	commit := h.getFlow(f.ID).CommitTaskID
	h.finishTask(commit, "error", nil)
	h.sweepBeads()
	h.assertComments("px-e1.4", "its commit step "+commit+" ended failed; the bead is left in_progress. "+
		"Retry the commit step with: singl queue retry --id "+commit+
		" (possible only until another flow of the run starts or goes on)")
	got := h.wait(1)
	// px-e1.1 can still run.
	if got.Outcome != "flow_failed" || !strings.Contains(got.Reason, "commit step") || got.Run.State != "active" {
		t.Errorf("wait = %+v", got.FeatureProgress)
	}

	if code, errOut := h.queueCmd("retry", "--id", commit); code != 0 {
		t.Fatal(errOut)
	}
	h.await("the retry", func() bool { return h.task(commit).State == queue.StateRunning })
	h.refused([]string{"is live"}, "flow", "--run", "fr1", "--beads", "px-e1.1")
	h.commitStep(f.ID, h.worktree("api"))
	h.sweepBeads()
	h.assertComments("px-e1.4", "ended failed", "done on branch")
	if got := h.wait(0); got.Outcome != "idle" {
		t.Errorf("wait = %+v", got.FeatureProgress)
	}
	// Retried once more, with nothing to commit: what is marked stays.
	if code, errOut := h.queueCmd("retry", "--id", commit); code != 0 {
		t.Fatal(errOut)
	}
	h.finishTask(commit, "error", nil)
	h.sweepBeads()
	h.assertComments("px-e1.4", "ended failed", "done on branch")
	if got := h.wait(0); got.Outcome != "idle" {
		t.Errorf("wait after a late failure = %+v", got.FeatureProgress)
	}
}

// An accept without a new commit marks nothing.
func TestFeatureFlowWithoutACommit(t *testing.T) {
	h := startSmall(t)
	f := h.flow("--beads", "px-e1.4,px-e1.1")
	h.round(f.ID, 1, nil, verdict("accept", "px-e1.4=met", "px-e1.1=not_attempted"))
	h.commitStep(f.ID)
	h.sweepBeads()
	h.assertComments("px-e1.4", "there is no new commit")
	h.assertComments("px-e1.1", "without an attempt")
	got := h.wait(1)
	res := states(h.status("fr1"))
	if got.Outcome != "flow_failed" || !strings.Contains(got.Reason, "no new commit") || res["px-e1.4"] != "failed" ||
		res["px-e1.1"] != "ready" {
		t.Errorf("wait = %+v states %v", got.FeatureProgress, res)
	}
}

// What a flow left uncommitted is named to the next one.
func TestFeatureFlowOnADirtyTree(t *testing.T) {
	h := startSmall(t)
	f := h.flow("--beads", "px-e1.1", "--max-rounds", "1")
	h.round(f.ID, 1, h.writes("web/left.txt"), verdict("reject", "px-e1.1=not_met"))
	h.sweepBeads()
	code, out, errOut := h.feature("flow", "--run", "fr1", "--beads", "px-e1.4")
	if code != 0 {
		t.Fatal(errOut)
	}
	mustContain(t, "markdown", out, "## Flow `f2` started in feature run `fr1`",
		"Warning: the tree has uncommitted changes in web", "singl feature wait --run fr1")
	mustContain(t, "goal", h.getFlow("f2").Goal, "## Uncommitted changes from earlier work", "in: web.")
}

// Abandon during a flow: the flow is cancelled, and every bead with work
// says where it is.
func TestFeatureAbandonDuringAFlow(t *testing.T) {
	for name, duringCommit := range map[string]bool{"during a round": false, "during the commit step": true} {
		t.Run(name, func(t *testing.T) {
			h := startSmall(t)
			h.acceptedAndCommitted("a.txt", "px-e1.4")
			h.sweepBeads()
			head := strings.TrimSpace(gitOut(t, h.worktree("api"), "rev-parse", "HEAD"))
			f := h.flow("--beads", "px-e1.1")
			var live string
			if duringCommit {
				h.round(f.ID, 1, h.writes("api/b.txt"), verdict("accept", "px-e1.1=met"))
				h.await("the commit step", func() bool { return h.getFlow(f.ID).CommitTaskID != "" })
				live = h.getFlow(f.ID).CommitTaskID
			} else {
				h.await("round 1", func() bool { return len(h.getFlow(f.ID).Rounds) == 1 })
				live = h.getFlow(f.ID).Rounds[0].WorkTaskID
			}
			h.await("the step", func() bool { return h.task(live).State == queue.StateRunning })
			if code, _, errOut := h.feature("abandon", "--run", "fr1"); code != 0 {
				t.Fatal(errOut)
			}
			if got := h.task(live).State; got != queue.StateCancelled {
				t.Errorf("the live step is %s", got)
			}
			// The lifecycle has nothing to add to an abandoned run.
			writes := len(h.bd.Writes())
			h.restartDaemon()
			h.sweepBeads()
			if got := h.bd.Writes(); len(got) != writes {
				t.Errorf("written after the abandon: %v", got[writes:])
			}
			h.assertComments("px-e1.4", "done on branch", "work for this bead exists on branch `"+exportBranch+"` (commits api@"+head)
			h.assertComments("px-e1.1", "work for this bead exists on branch `"+exportBranch+"` and was not landed")
			done := h.bd.Issue("px-e1.4")
			if done.Status != "open" || len(done.Labels) != 0 || done.Metadata.String("singl.state") != "abandoned" ||
				done.Metadata.String("singl.run") != "fr1" || done.Metadata.String("singl.branch") != exportBranch ||
				done.Metadata.String("singl.commits") != "api@"+head {
				t.Errorf("px-e1.4 = %s %v %v", done.Status, done.Labels, done.Metadata)
			}
			if got := h.bd.Issue("px-e1.1"); got.Status != "open" || got.Metadata.String("singl.state") != "abandoned" {
				t.Errorf("px-e1.1 = %s %v", got.Status, got.Metadata)
			}
			if got := h.bd.Issue("px-e1.2"); got.Status != "open" || got.Metadata != nil {
				t.Errorf("px-e1.2 had no work: %s %v", got.Status, got.Metadata)
			}
		})
	}
}

// A release gives back the singl.* metadata that a bead had before the claim,
// such as what an abandoned run noted about its work.
func TestFeatureReleaseRestoresEarlierRunMetadata(t *testing.T) {
	earlier := beads.Metadata{"singl.run": "fr7", "singl.branch": "feat/old", "singl.state": "abandoned",
		"singl.commits": "api@0ld", "team": "x"}
	old := func(i *beads.Issue) {
		i.Metadata = beads.Metadata{}
		for k, v := range earlier {
			i.Metadata[k] = v
		}
	}
	child := dependsOn("parent-child", "px-e1")
	issues := []beads.Issue{testIssue("px-e1", "epic", "E"),
		testIssue("px-e1.1", "task", "leaves the scope", child, old),
		testIssue("px-e1.2", "task", "abandoned without work", child, old)}
	h := newFeatureHarness(t, issues...)
	h.start()
	claimed := h.bd.Issue("px-e1.1")
	if claimed.Metadata.String("singl.run") != "fr1" || claimed.Metadata.String("singl.commits") != "" ||
		claimed.Metadata.String("team") != "x" {
		t.Errorf("claimed = %v", claimed.Metadata)
	}
	// Claimed again after its claim was lost in bd: the earlier values are
	// still the ones from before the run.
	h.bd.Change("px-e1.1", func(i *beads.Issue) { i.Status, i.Assignee = "open", "" })
	h.restart()
	h.sweep()
	h.bd.Change("px-e1.1", func(i *beads.Issue) { i.Dependencies = nil })
	h.sweep()
	same := func(id string) {
		t.Helper()
		got := h.bd.Issue(id)
		if got.Status != "open" || len(got.Metadata) != len(earlier) {
			t.Errorf("%s = %s %v", id, got.Status, got.Metadata)
		}
		for k, v := range earlier {
			if got.Metadata[k] != v {
				t.Errorf("%s: %s = %v, want %v", id, k, got.Metadata[k], v)
			}
		}
	}
	same("px-e1.1")
	if code, _, errOut := h.feature("abandon", "--run", "fr1"); code != 0 {
		t.Fatal(errOut)
	}
	same("px-e1.2")
}

// `queue remove` of a run flow's queue waits until the flow's end is
// written: without the commit task, the end would read as "gone" and the
// beads would be failed although their commit is on the branch.
func TestFeatureQueueRemoveWaitsForTheEnd(t *testing.T) {
	h := startSmall(t)
	id := h.acceptedAndCommitted("a.txt", "px-e1.1")
	queueID := h.getFlow(id).QueueID
	code, _, errOut := capture(t, func() int {
		return cmdQueue(context.Background(), "remove", []string{"--queue", queueID})
	})
	if code != 1 || !strings.Contains(errOut, "whose end is not written yet") {
		t.Fatalf("queue remove before the end is written: %d %s", code, errOut)
	}
	h.sweepBeads()
	code, _, errOut = capture(t, func() int {
		return cmdQueue(context.Background(), "remove", []string{"--queue", queueID})
	})
	if code != 0 {
		t.Fatalf("queue remove after the end is written: %s", errOut)
	}
	h.sweepBeads()
	if got := states(h.status("fr1")); got["px-e1.1"] != "done_on_branch" {
		t.Errorf("px-e1.1 = %s", got["px-e1.1"])
	}
}
