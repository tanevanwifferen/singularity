package main

// `feature abandon`, and what a live run refuses to plain work.

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
)

func rulesFile(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rules.md")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFeatureAbandonRestoresThePriorStatus(t *testing.T) {
	h := newFeatureHarness(t)
	h.start()
	// One bead was taken over, one was closed, one has work on the branch.
	h.bd.Change("px-e1.4", func(i *beads.Issue) { i.Assignee = "bob" })
	h.bd.Change("px-e1.6", func(i *beads.Issue) { i.Status = "closed" })
	h.bd.Change("px-e1.1", func(i *beads.Issue) { i.Labels = []string{"migration", "singl:on-branch"} })
	run, _ := h.runs.Get("fr1")
	run.Beads["px-e1.1"].State = "done_on_branch"
	run.Beads["px-e1.1"].Commits = map[string]string{"web": "0c9a5b2", "api": "1a2b3c4"}
	if err := h.runs.Put(run); err != nil {
		t.Fatal(err)
	}

	var raw map[string]any
	h.featureJSON(&raw, "abandon", "--run", "fr1")
	if got, want := keys(raw), []string{"beads_dir", "left", "project", "released", "remove_command",
		"resolved_from", "run", "warnings", "workflow_removed"}; !reflect.DeepEqual(got, want) {
		t.Errorf("keys = %v", got)
	}
	if want := []any{"px-c9", "px-e1", "px-e1.1", "px-e1.2", "px-e1.3", "px-e1.5"}; !reflect.DeepEqual(raw["released"], want) {
		t.Errorf("released = %v", raw["released"])
	}
	if want := []any{
		map[string]any{"bead": "px-e1.4", "why": "the run does not hold it; bob has it"},
		map[string]any{"bead": "px-e1.6", "why": "closed"},
	}; !reflect.DeepEqual(raw["left"], want) {
		t.Errorf("left = %v", raw["left"])
	}
	if raw["remove_command"] != "singl workflows remove --project proj-x --branch "+exportBranch ||
		raw["workflow_removed"] != false || raw["run"].(map[string]any)["state"] != "abandoned" {
		t.Errorf("answer = %v", raw)
	}

	for id, assignee := range map[string]string{"px-c9": "alice", "px-e1": "", "px-e1.2": "", "px-e1.5": ""} {
		if got := h.bd.Issue(id); got.Status != "open" || got.Assignee != assignee || got.Metadata != nil {
			t.Errorf("%s = %s %q %v", id, got.Status, got.Assignee, got.Metadata)
		}
		if len(h.bd.Comments(id)) != 0 {
			t.Errorf("%s has a comment", id)
		}
	}
	if got := h.bd.Issue("px-e1.4"); got.Assignee != "bob" || got.Status != "in_progress" {
		t.Errorf("bob's bead = %+v", got)
	}
	if got := h.bd.Issue("px-e1.6"); got.Status != "closed" {
		t.Errorf("the closed bead was reopened: %+v", got)
	}
	// The bead with work says where it is.
	done := h.bd.Issue("px-e1.1")
	if done.Status != "open" || done.Metadata.String("singl.state") != "abandoned" ||
		done.Metadata.String("singl.run") != "fr1" || !reflect.DeepEqual(done.Labels, []string{"migration"}) {
		t.Errorf("px-e1.1 = %+v", done)
	}
	want := "work for this bead exists on branch `" + exportBranch + "` (commits api@1a2b3c4, web@0c9a5b2) " +
		"and was not landed; feature run fr1 was abandoned"
	if got := h.bd.Comments("px-e1.1"); len(got) != 1 || got[0] != want {
		t.Errorf("comments = %q", got)
	}

	// The branch is kept, the run is over, and the sweep leaves it alone.
	mustContain(t, "branches", branches(t, h.api), exportBranch)
	writes := len(h.bd.Writes())
	h.restart()
	h.sweep()
	if res := h.status("fr1"); res.Run.State != "abandoned" || len(h.bd.Writes()) != writes {
		t.Errorf("after abandon: %s, writes %v", res.Run.State, h.bd.Writes()[writes:])
	}
	code, _, errOut := h.feature("abandon", "--run", "fr1")
	if code != 1 || !strings.Contains(errOut, "abandoned already") {
		t.Errorf("second abandon: %d %s", code, errOut)
	}
}

func TestFeatureAbandonThatCannotReleaseIsNotDone(t *testing.T) {
	h := newFeatureHarness(t)
	h.start()
	h.bd.FailWhen(false, "update", "px-e1.2", "--status=open")
	code, _, errOut := h.feature("abandon", "--run", "fr1", "--remove-workflow")
	if code != 1 {
		t.Fatalf("exit %d", code)
	}
	mustContain(t, "error", errOut, "fr1 is not abandoned yet", "releasing px-e1.2", "run `singl feature abandon --run fr1` again")
	h.assertHeld("fr1", exportBranch, "px-e1.2")
	// The workflow is not removed, and nothing is claimed again.
	mustContain(t, "branches", branches(t, h.api), exportBranch)
	h.restart()
	h.sweep()
	res := h.status("fr1")
	if res.Run.State == "abandoned" || !strings.Contains(res.Run.ReleaseError, "px-e1.2") {
		t.Errorf("run = %+v", res.Run)
	}
	if got := h.bd.Issue("px-e1.1"); got.Status != "open" {
		t.Errorf("a released bead was claimed again: %+v", got)
	}
	h.bd.Heal()
	if code, _, errOut := h.feature("abandon", "--run", "fr1"); code != 0 {
		t.Fatal(errOut)
	}
	if got := h.bd.Issue("px-e1.2"); got.Status != "open" || got.Metadata != nil {
		t.Errorf("px-e1.2 = %+v", got)
	}
}

func TestFeatureAbandonRemovesTheWorkflowAfterAYes(t *testing.T) {
	h := newFeatureHarness(t)
	run := h.start().Run
	oldTTY, oldInput := stdinIsTTY, confirmInput
	t.Cleanup(func() { stdinIsTTY, confirmInput = oldTTY, oldInput })
	stdinIsTTY = func() bool { return true }

	confirmInput = strings.NewReader("n\n")
	code, _, errOut := h.feature("abandon", "--run", "fr1", "--remove-workflow")
	if code != 1 || !strings.Contains(errOut, "[y/N]") || !strings.Contains(errOut, "nothing was changed") {
		t.Errorf("no: %d %s", code, errOut)
	}
	h.assertHeld("fr1", exportBranch, claimedAtStart...)

	confirmInput = strings.NewReader("y\n")
	code, out, errOut := h.feature("abandon", "--run", "fr1", "--remove-workflow")
	if code != 0 {
		t.Fatalf("yes: %d %s", code, errOut)
	}
	mustContain(t, "markdown", out, "Feature run `fr1` abandoned", "are removed")
	if _, err := os.Stat(run.WorkflowDir); !os.IsNotExist(err) {
		t.Errorf("the workflow dir is still there: %v", err)
	}
	if got := branches(t, h.api); got != "main" {
		t.Errorf("branches = %q", got)
	}
}

// --remove-workflow deletes only the workflow the run made.
func TestFeatureAbandonLeavesAForeignWorkflowAlone(t *testing.T) {
	h := newFeatureHarness(t)
	h.start()
	remove := []string{"--project", "proj-x", "--branch", exportBranch}
	if code, _, errOut := capture(t, func() int { return cmdWorkflows(t.Context(), "remove", remove) }); code != 0 {
		t.Fatal(errOut)
	}
	create := append(remove, "--base-dir", t.TempDir())
	if code, _, errOut := capture(t, func() int { return cmdWorkflows(t.Context(), "create", create) }); code != 0 {
		t.Fatal(errOut)
	}
	code, out, errOut := h.feature("abandon", "--run", "fr1", "--remove-workflow")
	if code != 1 || !strings.Contains(errOut, "it is left alone") {
		t.Errorf("exit %d: %s", code, errOut)
	}
	mustContain(t, "answer", out, "abandoned", "singl workflows remove --project proj-x")
	mustContain(t, "branches", branches(t, h.api), exportBranch)
}

func TestPlainWorkIsRefusedInARunWorktree(t *testing.T) {
	h := newFeatureHarness(t, append(exportEpic(),
		testIssue("px-free", "task", "Free"), testIssue("px-free2", "task", "Free too"))...)
	run := h.start().Run
	inside := filepath.Join(run.WorkflowDir, "api")
	sub := filepath.Join(inside, "pkg", "deep")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(inside, link); err != nil {
		t.Fatal(err)
	}
	flowStart := func(args ...string) (int, string) {
		code, _, errOut := capture(t, func() int { return cmdFlow(t.Context(), "start", args) })
		return code, errOut
	}
	queueAdd := func(args ...string) (int, string) {
		code, _, errOut := capture(t, func() int { return cmdQueue(t.Context(), "add", args) })
		return code, errOut
	}
	writes := len(h.bd.Writes())
	for _, dir := range []string{run.WorkflowDir, inside, sub, link} {
		for name, call := range map[string]func() (int, string){
			"flow":           func() (int, string) { return flowStart("--workdir", dir, "--prompt", "p") },
			"flow with bead": func() (int, string) { return flowStart("--workdir", dir, "--bead", "px-free") },
			"queue":          func() (int, string) { return queueAdd("--workdir", dir, "--prompt", "p") },
			"queue bead":     func() (int, string) { return queueAdd("--workdir", dir, "--bead", "px-free") },
		} {
			code, errOut := call()
			if code != 1 || !strings.Contains(errOut, "singl feature flow --run fr1") {
				t.Errorf("%s in %s: %d %s", name, dir, code, errOut)
			}
		}
	}
	// One bad task refuses the whole batch, before any bead is claimed.
	batch := filepath.Join(t.TempDir(), "tasks.json")
	doc := `{"tasks":[{"work_dir":"` + h.api + `","bead_id":"px-free"},{"work_dir":"` + inside + `","prompt":"p"}]}`
	if err := os.WriteFile(batch, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, errOut := queueAdd("--file", batch); code != 1 || !strings.Contains(errOut, "fr1") {
		t.Errorf("batch: %d %s", code, errOut)
	}
	if tasks, _ := h.queue.List("", nil); len(tasks) != 0 || len(h.bd.Writes()) != writes {
		t.Errorf("a refused call left something: %v %v", tasks, h.bd.Writes()[writes:])
	}

	// A run's bead is refused anywhere else too: bd would let singularity
	// claim it again, and the plain flow would close it.
	for name, call := range map[string]func() (int, string){
		"flow":  func() (int, string) { return flowStart("--workdir", h.api, "--bead", "px-e1.1") },
		"queue": func() (int, string) { return queueAdd("--workdir", h.api, "--bead", "px-e1.1") },
	} {
		if code, errOut := call(); code != 1 || !strings.Contains(errOut, "held by feature run fr1") {
			t.Errorf("%s on a run bead: %d %s", name, code, errOut)
		}
	}
	if len(h.bd.Writes()) != writes {
		t.Errorf("writes = %v", h.bd.Writes()[writes:])
	}

	// Outside runs nothing changes, a sibling with the same prefix included.
	sibling := run.WorkflowDir + "-other"
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{h.api, sibling, filepath.Dir(run.WorkflowDir)} {
		if code, errOut := flowStart("--workdir", dir, "--prompt", "p"); code != 0 {
			t.Errorf("flow in %s: %d %s", dir, code, errOut)
		}
	}
	if code, errOut := queueAdd("--workdir", h.api, "--bead", "px-free2"); code != 0 {
		t.Errorf("queue with a free bead: %d %s", code, errOut)
	}

	// An abandoned run gives the worktree and the beads back.
	if code, _, errOut := h.feature("abandon", "--run", "fr1"); code != 0 {
		t.Fatal(errOut)
	}
	if code, errOut := flowStart("--workdir", inside, "--bead", "px-e1.1"); code != 0 {
		t.Errorf("flow after abandon: %d %s", code, errOut)
	}
}
