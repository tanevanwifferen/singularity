package main

// `flow start --bead`, `queue add --bead` and the places that show the bead.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
)

// beadWorkHarness has an open bead t-47v in project x's api repo.
func beadWorkHarness(t *testing.T) (*beadsHarness, string) {
	t.Helper()
	h := newBeadsHarness(t)
	beadsDir := beadstest.Workspace(t, h.api, "t")
	h.fake.Set("show", beadstest.Fixture("show_comments.json"))
	return h, beadsDir
}

func (h *beadsHarness) run(cmd func(context.Context, string, []string) int, args ...string) (int, string, string) {
	h.t.Helper()
	return capture(h.t, func() int { return cmd(context.Background(), args[0], args[1:]) })
}

func TestFlowStartBead(t *testing.T) {
	h, beadsDir := beadWorkHarness(t)
	code, out, errOut := h.run(cmdFlow, "start", "--project", "x", "--workdir", h.api, "--bead", "t-47v", "--prompt", "stay small")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	mustContain(t, "start", out, "## Flow `f1` started", "Title: t-47v: First issue", "Bead: t-47v", beadsDir)

	code, out, _ = h.run(cmdFlow, "show", "--id", "f1")
	if code != 0 {
		t.Fatalf("show exit %d", code)
	}
	mustContain(t, "show", out, "[bead t-47v]", "Bead: t-47v", "Bead: t-47v\nTitle: First issue", "## Acceptance criteria", "## Additional instructions\n\nstay small")
	_, out, _ = h.run(cmdFlow, "list")
	mustContain(t, "list", out, "t-47v: First issue [bead t-47v]")

	globals.json = true
	defer func() { globals.json = false }()
	_, out, _ = h.run(cmdFlow, "list")
	mustContain(t, "list json", out, `"bead_id": "t-47v"`)
	_, out, _ = h.run(cmdFlow, "show", "--id", "f1")
	mustContain(t, "show json", out, `"bead_id": "t-47v"`, `"beads_dir": "`+beadsDir+`"`)
}

func TestQueueAddBead(t *testing.T) {
	h, _ := beadWorkHarness(t)
	code, out, errOut := h.run(cmdQueue, "add", "--project", "x", "--workdir", h.api, "--bead", "t-47v")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	mustContain(t, "add", out, "t-47v: First issue [bead t-47v]")
	_, out, _ = h.run(cmdQueue, "show", "--id", "t1")
	mustContain(t, "show", out, "Bead: t-47v", "report the commit hash")
	_, out, _ = h.run(cmdQueue, "list")
	mustContain(t, "list", out, "[bead t-47v]")
	globals.json = true
	defer func() { globals.json = false }()
	_, out, _ = h.run(cmdQueue, "show", "--id", "t1")
	mustContain(t, "show json", out, `"bead_id": "t-47v"`)
}

func TestQueueAddBatchFileWithBead(t *testing.T) {
	h, _ := beadWorkHarness(t)
	doc, err := json.Marshal(map[string]any{"tasks": []map[string]any{
		{"bead_id": "t-47v", "project": "x", "workdir": h.api},
	}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "tasks.json")
	if err := os.WriteFile(path, doc, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := h.run(cmdQueue, "add", "--file", path); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	task, err := h.queue.Get("t1")
	if err != nil || task.BeadID != "t-47v" || !strings.Contains(task.Prompt, "Bead: t-47v") {
		t.Errorf("task = %+v, %v", task, err)
	}
}

func TestBeadUsageErrorsExit2(t *testing.T) {
	h, _ := beadWorkHarness(t)
	cases := []struct {
		name string
		cmd  func(context.Context, string, []string) int
		args []string
		want string
	}{
		{"flow bead and jira", cmdFlow, []string{"start", "--workdir", h.api, "--bead", "t-47v", "--jira", "P-1"}, "mutually exclusive"},
		{"flow project without bead", cmdFlow, []string{"start", "--workdir", h.api, "--prompt", "p", "--project", "x"}, "only apply"},
		{"flow bead without workdir", cmdFlow, []string{"start", "--bead", "t-47v"}, "--workdir"},
		{"flow wrong project", cmdFlow, []string{"start", "--workdir", h.api, "--bead", "t-47v", "--project", "y"}, "does not own --workdir"},
		{"flow wrong repo", cmdFlow, []string{"start", "--workdir", h.api, "--bead", "t-47v", "--repo", h.other}, "different projects"},
		{"queue bead and file", cmdQueue, []string{"add", "--bead", "t-47v", "--file", "x.json"}, "--file cannot be combined with --bead"},
		{"queue bead and jira", cmdQueue, []string{"add", "--workdir", h.api, "--bead", "t-47v", "--jira", "P-1"}, "jira"},
		{"queue bead and use-worktree", cmdQueue, []string{"add", "--workdir", h.api, "--bead", "t-47v", "--use-worktree"}, "--use-worktree"},
		{"queue wrong project", cmdQueue, []string{"add", "--workdir", h.api, "--bead", "t-47v", "--project", "proj-y"}, "does not own --workdir"},
	}
	for _, c := range cases {
		code, _, errOut := h.run(c.cmd, c.args...)
		if code != 2 {
			t.Errorf("%s: exit %d, want 2: %s", c.name, code, errOut)
		}
		mustContain(t, c.name, errOut, c.want)
	}
	// A wrong project names both.
	_, _, errOut := h.run(cmdFlow, "start", "--workdir", h.api, "--bead", "t-47v", "--project", "y")
	mustContain(t, "names both", errOut, "--project y", "proj-x")
	if n := len(h.fake.CallsTo("update")); n != 0 {
		t.Errorf("a refused command claimed the bead %d times", n)
	}
}

// The bead is found through --workdir, wherever the caller happens to be.
func TestBeadLookupIgnoresCwd(t *testing.T) {
	h, beadsDir := beadWorkHarness(t)
	globals.repo, globals.repoSource = h.other, fromCwd
	if code, _, errOut := h.run(cmdFlow, "start", "--workdir", h.api, "--bead", "t-47v"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, c := range h.fake.CallsTo("show") {
		if c.BeadsDir != beadsDir {
			t.Errorf("show ran against %s", c.BeadsDir)
		}
	}
}

func TestProjectStatusAndInfoShowBeads(t *testing.T) {
	h, _ := beadWorkHarness(t)
	for _, verb := range []string{"status", "info"} {
		code, out, errOut := h.run(cmdProject, verb, "--project", "proj-x")
		if code != 0 {
			t.Fatalf("%s: %d %s", verb, code, errOut)
		}
		mustContain(t, verb, out, "Beads: `ready` — prefix `t` — 1 open, 0 ready, 1 in progress")
		_, out, _ = h.run(cmdProject, verb, "--project", "proj-y")
		mustContain(t, verb+" y", out, "Beads: `not_initialized` — `singl beads init --project proj-y --run`")
		globals.json = true
		_, out, _ = h.run(cmdProject, verb, "--project", "proj-x")
		globals.json = false
		mustContain(t, verb+" json", out, `"beads": {`, `"state": "ready"`, `"in_progress": 1`)
	}
}

// A batch task whose `project` disagrees with its workdir is the same usage
// error as the flag, and nothing of the batch is queued.
func TestQueueAddBatchFileWrongProjectExits2(t *testing.T) {
	h, _ := beadWorkHarness(t)
	doc, err := json.Marshal(map[string]any{"tasks": []map[string]any{
		{"prompt": "unrelated", "workdir": h.api},
		{"bead_id": "t-47v", "project": "y", "workdir": h.api},
	}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "tasks.json")
	if err := os.WriteFile(path, doc, 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := h.run(cmdQueue, "add", "--file", path)
	if code != 2 {
		t.Fatalf("exit %d, want 2: %s", code, errOut)
	}
	mustContain(t, "stderr", errOut, "task 2: project y", "does not own workdir", "proj-x")
	if tasks, _ := h.queue.List("", nil); len(tasks) != 0 || len(h.fake.CallsTo("update")) != 0 {
		t.Errorf("a refused batch queued %d task(s)", len(tasks))
	}
}
