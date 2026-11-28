package main

// `feature start`: the claims, the workflow, the refusals and the undo.

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
)

func gitOut(t *testing.T, repo string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

const exportBranch = "feat/px-e1-export-reports"

func TestFeatureStartClaimsTheScope(t *testing.T) {
	h := newFeatureHarness(t)
	var raw map[string]any
	h.featureJSON(&raw, "start", "--project", "x", "--target", "px-e1")
	if got, want := keys(raw), []string{"beads_dir", "claimed", "not_claimed", "project", "resolved_from",
		"run", "warnings"}; !reflect.DeepEqual(got, want) {
		t.Errorf("keys = %v, want %v", got, want)
	}
	run := raw["run"].(map[string]any)
	if got, want := keys(run), []string{"base", "branch", "id", "project", "settings", "slot", "state", "target",
		"workflow_dir"}; !reflect.DeepEqual(got, want) {
		t.Errorf("run keys = %v, want %v", got, want)
	}
	if raw["project"] != "proj-x" || raw["beads_dir"] != h.beadsDir || raw["resolved_from"] != "flag" ||
		run["id"] != "fr1" || run["state"] != "active" || run["branch"] != exportBranch || run["slot"] != nil {
		t.Errorf("answer = %v", raw)
	}
	var claimed []string
	for _, id := range raw["claimed"].([]any) {
		claimed = append(claimed, id.(string))
	}
	sameIDs(t, "claimed", claimed, claimedAtStart...)
	why := map[string]any{}
	for _, n := range raw["not_claimed"].([]any) {
		entry := n.(map[string]any)
		why[entry["bead"].(string)] = entry["why"]
	}
	if want := map[string]any{"px-d1": "decision", "px-a4": "held by run fr90",
		"px-m1": "type message"}; !reflect.DeepEqual(why, want) {
		t.Errorf("not_claimed = %v, want %v", why, want)
	}

	h.assertHeld("fr1", exportBranch, claimedAtStart...)
	h.assertAsBefore([]beads.Issue{exportEpic()[7], exportEpic()[9], exportEpic()[10], exportEpic()[11],
		exportEpic()[12]})

	// One worktree per repo on the new branch, cut from the local main.
	dir := run["workflow_dir"].(string)
	for _, repo := range []string{h.api, h.web} {
		name := filepath.Base(repo)
		if got := gitOut(t, filepath.Join(dir, name), "branch", "--show-current"); got != exportBranch {
			t.Errorf("%s is on %q", name, got)
		}
		base := run["base"].(map[string]any)[name].(map[string]any)
		if base["ref"] != "main" || base["commit"] != gitOut(t, repo, "rev-parse", "main") {
			t.Errorf("base of %s = %v", name, base)
		}
	}
	record, err := os.ReadFile(filepath.Join(h.stateDir, "fr1.json"))
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, "record", string(record), `"prior": {`, `"assignee": "alice"`, `"added_by": "start"`,
		`"target": "px-e1"`)

	// The graph of the target names the run that has it.
	graph := h.jsonOf("graph", "--project", "x", "--id", "px-e1")
	if graph["run"] != "fr1" {
		t.Errorf("graph run = %v", graph["run"])
	}
}

// The branch starts from the local default branch, which may hold commits
// that origin does not have.
func TestFeatureStartCutsFromTheLocalDefaultBranch(t *testing.T) {
	h := newFeatureHarness(t)
	origin := filepath.Join(t.TempDir(), "api.git")
	beadstest.Git(t, h.api, "clone", "-q", "--bare", h.api, origin)
	beadstest.Git(t, h.api, "remote", "add", "origin", origin)
	beadstest.Git(t, h.api, "fetch", "-q", "origin")
	beadstest.Git(t, h.api, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q",
		"--allow-empty", "-m", "local only")
	local := gitOut(t, h.api, "rev-parse", "main")

	res := h.start("--branch", "feat/mine")
	if got := res.Run.Base["api"]; got.Ref != "main" || got.Commit != local {
		t.Errorf("base = %+v, want main %s", got, local)
	}
	if res.Run.Branch != "feat/mine" {
		t.Errorf("branch = %s", res.Run.Branch)
	}

	// `workflows create` still cuts from origin unless asked.
	create := func(branch string, extra ...string) string {
		args := append([]string{"--project", "proj-x", "--branch", branch,
			"--base-dir", t.TempDir()}, extra...)
		code, out, errOut := capture(t, func() int { return cmdWorkflows(t.Context(), "create", args) })
		if code != 0 {
			t.Fatalf("workflows create: %d %s%s", code, out, errOut)
		}
		return gitOut(t, h.api, "rev-parse", branch)
	}
	if got := create("feat/from-origin"); got == local {
		t.Error("the default base is no longer origin")
	}
	if got := create("feat/from-local", "--base", "local"); got != local {
		t.Errorf("--base local cut from %s, want %s", got, local)
	}
}

// nothingLeft wants no trace of a start: beads, branches, worktrees, the
// workflow list and the run records.
func (h *featureHarness) nothingLeft() {
	h.t.Helper()
	h.assertAsBefore(exportEpic())
	for _, repo := range []string{h.api, h.web} {
		if got := branches(h.t, repo); got != "main" {
			h.t.Errorf("branches of %s = %q", repo, got)
		}
		if got := gitOut(h.t, repo, "worktree", "list"); strings.Count(got, "\n") != 0 {
			h.t.Errorf("worktrees of %s:\n%s", repo, got)
		}
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("HOME"), ".worktrees", "ex", "feat-px-e1-export-reports")); !os.IsNotExist(err) {
		h.t.Errorf("the workflow dir is still there: %v", err)
	}
	code, out, errOut := capture(h.t, func() int {
		return cmdWorkflows(h.t.Context(), "list", []string{"--project", "proj-x"})
	})
	if code != 0 || !strings.Contains(out, "No workflows") {
		h.t.Errorf("workflows: %d %s%s", code, out, errOut)
	}
	records, _ := filepath.Glob(filepath.Join(h.stateDir, "*.json"))
	if len(records) != 0 || len(h.runs.List()) != 0 {
		h.t.Errorf("run records are left: %v", records)
	}
}

func TestFeatureStartUndoesAFailedClaim(t *testing.T) {
	for name, applied := range map[string]bool{"bd refused": false, "bd wrote, then failed": true} {
		t.Run(name, func(t *testing.T) {
			h := newFeatureHarness(t)
			h.bd.FailWhen(applied, "update", "px-e1.3", "--status=in_progress")
			code, _, errOut := h.feature("start", "--project", "x", "--target", "px-e1")
			if code != 1 {
				t.Fatalf("exit %d: %s", code, errOut)
			}
			mustContain(t, "error", errOut, "claiming px-e1.3", "injected failure")
			mustNotContain(t, "error", errOut, "incomplete")
			// Four claims were made before the one that failed, and each is
			// released; a fifth when bd wrote that one too.
			want := 8
			if applied {
				want = 10
			}
			if len(h.bd.Writes()) != want {
				t.Errorf("%d writes, want %d: %v", len(h.bd.Writes()), want, h.bd.Writes())
			}
			h.nothingLeft()
		})
	}
}

// Somebody takes a bead between the listing and the claim: the guarded claim
// writes nothing, and the start is undone without touching their claim.
func TestFeatureStartUndoesALostClaim(t *testing.T) {
	h := newFeatureHarness(t)
	h.bd.TakeBefore("px-e1.2", "bob", "update", "px-e1.2", "--status=in_progress")
	code, _, errOut := h.feature("start", "--project", "x", "--target", "px-e1")
	if code != 1 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	mustContain(t, "error", errOut, "claiming px-e1.2", "changed meanwhile")
	if got := h.bd.Issue("px-e1.2"); got.Assignee != "bob" || got.Metadata != nil {
		t.Errorf("bob's claim = %+v", got)
	}
	h.bd.Change("px-e1.2", func(i *beads.Issue) { i.Status, i.Assignee = "open", "" })
	h.nothingLeft()
}

func TestFeatureStartKeepsTheRunWhenTheUndoFails(t *testing.T) {
	h := newFeatureHarness(t)
	h.bd.FailWhen(false, "update", "px-e1.3", "--status=in_progress")
	h.bd.FailWhen(false, "update", "px-e1.1", "--status=open")
	code, _, errOut := h.feature("start", "--project", "x", "--target", "px-e1")
	if code != 1 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	mustContain(t, "error", errOut, "claiming px-e1.3", "releasing px-e1.1",
		"singl feature abandon --run fr1 --remove-workflow")
	h.assertHeld("fr1", exportBranch, "px-e1.1")

	// The sweep claims nothing for a run that is being undone.
	h.restart()
	h.bd.Heal()
	before := len(h.bd.Writes())
	h.sweep()
	if len(h.bd.Writes()) != before {
		t.Errorf("the sweep wrote: %v", h.bd.Writes()[before:])
	}

	code, _, errOut = h.feature("abandon", "--run", "fr1", "--remove-workflow")
	if code != 0 {
		t.Fatalf("abandon: %d %s", code, errOut)
	}
	h.assertAsBefore(exportEpic())
	if got := branches(t, h.api); got != "main" {
		t.Errorf("branches = %q", got)
	}
}

func TestFeatureStartRefusals(t *testing.T) {
	cycle := []beads.Issue{
		testIssue("px-e1", "epic", "E", dependsOn("blocks", "px-b")),
		testIssue("px-b", "task", "B", dependsOn("blocks", "px-e1")),
	}
	target := func(change ...func(*beads.Issue)) []beads.Issue {
		return []beads.Issue{testIssue("px-e1", "epic", "E", change...)}
	}
	for name, tc := range map[string]struct {
		issues []beads.Issue
		args   []string
		code   int
		want   string
	}{
		"no target":       {args: []string{"--project", "x"}, code: 2, want: "--target is required"},
		"no project":      {args: []string{"--target", "px-e1"}, code: 2, want: "never takes its project from the cwd"},
		"unknown bead":    {args: []string{"--project", "x", "--target", "px-nope"}, code: 1, want: "px-nope"},
		"closed":          {issues: target(holder("closed", "")), code: 1, want: "closed"},
		"held by run":     {issues: target(holder("in_progress", "singularity", "singl.run", "fr7")), code: 1, want: "held by run fr7"},
		"held by actor":   {issues: target(holder("in_progress", "bob")), code: 1, want: "held by bob"},
		"deferred":        {issues: target(holder("deferred", "")), code: 1, want: "status deferred"},
		"cycle":           {issues: cycle, code: 1, want: "dependency cycle"},
		"no overlap":      {args: []string{"--project", "x", "--target", "px-e1", "--no-overlap"}, code: 1, want: "px-a4 (run fr90)"},
		"branch exists":   {args: []string{"--project", "x", "--target", "px-e1", "--branch", "main"}, code: 1, want: "already exists"},
		"bad branch":      {args: []string{"--project", "x", "--target", "px-e1", "--branch", "a..b"}, code: 1, want: "not a valid branch name"},
		"unknown project": {args: []string{"--project", "nope", "--target", "px-e1"}, code: 1, want: "nope"},
		"not initialised": {args: []string{"--project", "y", "--target", "px-e1"}, code: 1, want: "singl beads init"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFeatureHarness(t, tc.issues...)
			args := tc.args
			if args == nil {
				args = []string{"--project", "x", "--target", "px-e1"}
			}
			code, _, errOut := h.feature(append([]string{"start"}, args...)...)
			if code != tc.code || !strings.Contains(errOut, tc.want) {
				t.Errorf("exit %d, want %d with %q:\n%s", code, tc.code, tc.want, errOut)
			}
			if len(h.bd.Writes()) != 0 || len(h.runs.List()) != 0 || branches(t, h.api) != "main" {
				t.Errorf("a refused start left something: %v %q", h.bd.Writes(), branches(t, h.api))
			}
		})
	}
}

// A repo with no local default branch has nothing to cut from, and the start
// makes no worktree anywhere.
func TestFeatureStartNeedsALocalDefaultBranch(t *testing.T) {
	h := newFeatureHarness(t)
	beadstest.Git(t, h.web, "branch", "-M", "trunk")
	code, _, errOut := h.feature("start", "--project", "x", "--target", "px-e1")
	if code != 1 || !strings.Contains(errOut, "no local default branch to cut from in: web (main)") {
		t.Errorf("exit %d: %s", code, errOut)
	}
	if got := branches(t, h.api); got != "main" || len(h.bd.Writes()) != 0 {
		t.Errorf("left %q %v", got, h.bd.Writes())
	}
}

// A workflow is all or nothing for a run: one repo that fails takes the
// others with it.
func TestFeatureStartKeepsNoPartialWorkflow(t *testing.T) {
	h := newFeatureHarness(t)
	base := t.TempDir()
	occupied := filepath.Join(base, "feat-px-e1-export-reports", "web", "file")
	if err := os.MkdirAll(filepath.Dir(occupied), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(occupied, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := h.feature("start", "--project", "x", "--target", "px-e1", "--base-dir", base)
	if code != 1 || !strings.Contains(errOut, "web: create worktree") {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if _, err := os.Stat(occupied); err != nil {
		t.Errorf("a file that was there is gone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "feat-px-e1-export-reports", "api")); !os.IsNotExist(err) {
		t.Errorf("the api worktree is left: %v", err)
	}
	h.nothingLeft()
}

func TestFeatureSecondRunSeesTheFirst(t *testing.T) {
	issues := append(exportEpic(),
		testIssue("px-f1", "epic", "Second", dependsOn("blocks", "px-e1.1")))
	h := newFeatureHarness(t, issues...)
	h.start()

	code, _, errOut := h.feature("start", "--project", "x", "--target", "px-e1")
	if code != 1 || !strings.Contains(errOut, "target of feature run fr1 already") {
		t.Errorf("same target: %d %s", code, errOut)
	}
	code, _, errOut = h.feature("start", "--project", "x", "--target", "px-e1.1")
	if code != 1 || !strings.Contains(errOut, "held by run fr1") {
		t.Errorf("held target: %d %s", code, errOut)
	}
	var res struct {
		Claimed    []string
		NotClaimed []struct{ Bead, Why string } `json:"not_claimed"`
	}
	h.featureJSON(&res, "start", "--project", "x", "--target", "px-f1")
	sameIDs(t, "claimed", res.Claimed, "px-f1")
	if len(res.NotClaimed) != 1 || res.NotClaimed[0].Why != "held by run fr1" {
		t.Errorf("not claimed = %v", res.NotClaimed)
	}
	second := h.status("fr2")
	if got := states(second); got["px-f1"] != "blocked_by_run" || got["px-e1.1"] != "blocked_by_run" {
		t.Errorf("states = %v", got)
	}

	// The first run ends, so the second takes the shared bead over at the
	// next sweep.
	if code, _, errOut := h.feature("abandon", "--run", "fr1"); code != 0 {
		t.Fatal(errOut)
	}
	h.sweep()
	h.assertHeld("fr2", "feat/px-f1-second", "px-f1", "px-e1.1")
	if got := states(h.status("fr2")); got["px-e1.1"] != "ready" || got["px-f1"] != "waiting" {
		t.Errorf("states = %v", got)
	}
}
