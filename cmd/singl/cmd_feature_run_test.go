package main

// A run after its start: the live scope, `status`, `list` and a restart.

import (
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
)

func TestFeatureStatus(t *testing.T) {
	h := newFeatureHarness(t)
	h.start()
	// One commit on the default branch of api since the branch was cut.
	beadstest.Git(t, h.api, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q",
		"--allow-empty", "-m", "moved")

	var raw map[string]any
	h.featureJSON(&raw, "status", "--run", "fr1")
	if got, want := keys(raw), []string{"beads", "beads_dir", "counts", "edges", "flows", "layers", "next",
		"overlaps", "progress", "project", "resolved_from", "run", "scope_log", "target",
		"warnings"}; !reflect.DeepEqual(got, want) {
		t.Errorf("keys = %v", got)
	}
	run := raw["run"].(map[string]any)
	if run["id"] != "fr1" || run["state"] != "active" || run["target"] != "px-e1" || run["branch"] != exportBranch ||
		!reflect.DeepEqual(run["default_moved"], map[string]any{"api": 1.0, "web": 0.0}) {
		t.Errorf("run = %v", run)
	}
	if want := map[string]any{"ready": []any{"px-c9", "px-e1.1"}, "needs_decision": []any{"px-d1"},
		"blocked_by_run": []any{"px-a4", "px-e1.5"}, "failed": []any{}}; !reflect.DeepEqual(raw["next"], want) {
		t.Errorf("next = %v", raw["next"])
	}
	if !reflect.DeepEqual(raw["progress"], map[string]any{"done": 0.0, "total": 8.0}) ||
		!reflect.DeepEqual(raw["flows"], []any{}) || !reflect.DeepEqual(raw["scope_log"], []any{}) {
		t.Errorf("progress %v flows %v scope_log %v", raw["progress"], raw["flows"], raw["scope_log"])
	}
	res := h.status("fr1")
	got := states(res)
	for id, want := range map[string]string{
		"px-c9": "ready", "px-e1.1": "ready", "px-e1.2": "waiting", "px-e1": "waiting", "px-e1.8": "closed",
		"px-d1": "needs_decision", "px-a4": "blocked_by_run", "px-e1.5": "blocked_by_run", "px-m1": "waiting",
	} {
		if got[id] != want {
			t.Errorf("%s = %s, want %s", id, got[id], want)
		}
	}
	// The run's own claims are no overlap; the other run's is.
	if len(res.Overlaps) != 1 || res.Overlaps[0].Run != "fr90" {
		t.Errorf("overlaps = %v", res.Overlaps)
	}
	var codes []string
	for _, w := range res.Warnings {
		codes = append(codes, w.Code+" "+w.Bead)
	}
	if slices.ContainsFunc(codes, func(c string) bool { return strings.HasPrefix(c, "status_not_open") }) ||
		!slices.Contains(codes, "not_claimed px-m1") {
		t.Errorf("warnings = %v", codes)
	}

	code, out, errOut := h.feature("status", "--run", "fr1", "--project", "x")
	if code != 0 {
		t.Fatal(errOut)
	}
	mustContain(t, "markdown", out, "fr1 · proj-x · active · "+exportBranch+" · 0/8 done",
		"Default branch moved: api +1", "Ready: px-c9, px-e1.1", "Needs decision: px-d1",
		"· run: fr1", "· ready", "· waiting", "· blocked_by_run")
	mustNotContain(t, "markdown", out, "Added since start", "needs_decision  ·")
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "○ px-e1.2 ") && !strings.HasSuffix(line, "← px-e1.1  · waiting") {
			t.Errorf("row = %q", line)
		}
	}
}

func TestFeatureRunErrors(t *testing.T) {
	h := newFeatureHarness(t)
	h.start()
	for name, tc := range map[string]struct {
		args []string
		code int
		want string
	}{
		"unknown run":       {[]string{"status", "--run", "fr9"}, 1, "not found"},
		"no run":            {[]string{"status"}, 2, "--run is required"},
		"another project":   {[]string{"status", "--run", "fr1", "--project", "y"}, 1, "belongs to project proj-x"},
		"abandon elsewhere": {[]string{"abandon", "--run", "fr1", "--repo", h.other}, 1, "belongs to project proj-x"},
		"disagreement":      {[]string{"status", "--run", "fr1", "--project", "x", "--repo", h.other}, 2, "disagree"},
		"abandon unknown":   {[]string{"abandon", "--run", "fr9"}, 1, "not found"},
		"bad state":         {[]string{"list", "--state", "sleeping"}, 2, "unknown run state"},
		"unknown verb":      {[]string{"push", "--run", "fr1"}, 2, "unknown feature verb"},
	} {
		code, _, errOut := h.feature(tc.args...)
		if code != tc.code || !strings.Contains(errOut, tc.want) {
			t.Errorf("%s: exit %d, want %d with %q:\n%s", name, code, tc.code, tc.want, errOut)
		}
	}
	// No target comes from SINGL_REPO, .singl.json or the cwd.
	globals.repo, globals.repoSource = h.api, fromCwd
	if code, _, errOut := h.feature("start", "--target", "px-e1.1"); code != 2 {
		t.Errorf("start from the cwd: %d %s", code, errOut)
	}
}

func TestFeatureScopeFollowsBd(t *testing.T) {
	h := newFeatureHarness(t)
	h.start()

	// A review finding joins the graph, held by nobody.
	h.bd.Edit(func(issues []beads.Issue) []beads.Issue {
		for i := range issues {
			if issues[i].ID == "px-e1" {
				dependsOn("blocks", "px-new")(&issues[i])
			}
		}
		return append(issues, testIssue("px-new", "bug", "Found in review", holder("open", "carol")))
	})
	h.sweep()
	h.assertHeld("fr1", exportBranch, "px-new")
	res := h.status("fr1")
	if len(res.ScopeLog) != 1 || res.ScopeLog[0].Bead != "px-new" || res.ScopeLog[0].Change != "added" ||
		res.ScopeLog[0].At.IsZero() {
		t.Errorf("scope_log = %v", res.ScopeLog)
	}
	for _, b := range res.Beads {
		if b.ID == "px-new" && (b.State != "ready" || b.AddedBy != "sweep") {
			t.Errorf("px-new = %+v", b)
		}
	}
	if res.Progress.Total != 9 {
		t.Errorf("progress = %v", res.Progress)
	}
	_, out, _ := h.feature("status", "--run", "fr1")
	mustContain(t, "markdown", out, "Added since start: px-new")

	// It leaves again: it has its prior status and assignee back.
	h.bd.Change("px-e1", func(i *beads.Issue) { i.Dependencies = nil })
	res = h.status("fr1")
	if got := h.bd.Issue("px-new"); got.Status != "open" || got.Assignee != "carol" || got.Metadata != nil {
		t.Errorf("released px-new = %+v", got)
	}
	if last := res.ScopeLog[len(res.ScopeLog)-1]; len(res.ScopeLog) != 2 || last.Bead != "px-new" ||
		last.Change != "removed" {
		t.Errorf("scope_log = %v", res.ScopeLog)
	}
	if _, ok := states(res)["px-new"]; ok || res.Progress.Total != 8 {
		t.Errorf("px-new is still in the run: %v %v", states(res), res.Progress)
	}

	// px-c9 was needed by px-e1.3 only: without the edge it leaves too, and
	// alice has it back.
	h.bd.Change("px-e1.3", func(i *beads.Issue) { i.Dependencies = i.Dependencies[:1] })
	h.bd.Change("px-e1.3", func(i *beads.Issue) { dependsOn("blocks", "px-d1")(i) })
	h.sweep()
	if got := h.bd.Issue("px-c9"); got.Status != "open" || got.Assignee != "alice" || got.Metadata != nil {
		t.Errorf("released px-c9 = %+v", got)
	}

	// The owner closes the decision, and the other run lets go of its bead.
	h.bd.Change("px-d1", func(i *beads.Issue) { i.Status = "closed" })
	h.bd.Change("px-a4", func(i *beads.Issue) { i.Status, i.Assignee, i.Metadata = "open", "", nil })
	res = h.status("fr1")
	h.assertHeld("fr1", exportBranch, "px-a4")
	if got := states(res); got["px-a4"] != "ready" || got["px-e1.5"] != "waiting" || got["px-d1"] != "closed" {
		t.Errorf("states = %v", got)
	}
}

// A release that fails keeps the bead in the run, and the next sweep tries
// again. So does a claim.
func TestFeatureSweepRetries(t *testing.T) {
	h := newFeatureHarness(t)
	h.start()
	h.bd.Change("px-e1.3", func(i *beads.Issue) { i.Dependencies = i.Dependencies[:1] })
	h.bd.Change("px-d1", func(i *beads.Issue) { i.Status = "closed" })
	h.bd.FailWhen(false, "update", "px-c9")
	h.bd.Change("px-e1.1", func(i *beads.Issue) { i.Status, i.Assignee, i.Metadata = "open", "", nil })
	h.bd.FailWhen(false, "update", "px-e1.1")
	res := h.status("fr1")
	// px-d1 left too, and had no claim. px-c9 stays until it is released.
	if len(res.ScopeLog) != 1 || res.ScopeLog[0].Bead != "px-d1" {
		t.Errorf("scope_log = %v", res.ScopeLog)
	}
	if got := states(res); got["px-e1.1"] != "waiting" {
		t.Errorf("a bead the run does not hold is %s", got["px-e1.1"])
	}
	found := false
	for _, w := range res.Warnings {
		found = found || w.Code == "not_claimed" && w.Bead == "px-e1.1" && strings.Contains(w.Detail, "the claim failed")
	}
	if !found {
		t.Errorf("warnings = %v", res.Warnings)
	}
	h.bd.Heal()
	h.sweep()
	h.assertHeld("fr1", exportBranch, "px-e1.1")
	if got := h.bd.Issue("px-c9"); got.Status != "open" || got.Assignee != "alice" {
		t.Errorf("px-c9 = %+v", got)
	}
	if res = h.status("fr1"); len(res.ScopeLog) != 2 || res.ScopeLog[1].Bead != "px-c9" {
		t.Errorf("scope_log after the release = %v", res.ScopeLog)
	}
}

// A bead finished on the branch counts as done for the run, and stays in it
// when it leaves the scope. Flows set this state; here the record does.
func TestFeatureDoneAndCarriedBeads(t *testing.T) {
	h := newFeatureHarness(t)
	h.start()
	markDone := func(id string) {
		run, _ := h.runs.Get("fr1")
		run.Beads[id].State = "done_on_branch"
		run.Beads[id].Commits = map[string]string{"api": "1a2b3c4"}
		if err := h.runs.Put(run); err != nil {
			t.Fatal(err)
		}
	}
	markDone("px-e1.1")
	res := h.status("fr1")
	if got := states(res); got["px-e1.1"] != "done_on_branch" || got["px-e1.2"] != "ready" {
		t.Errorf("states = %v", got)
	}
	if res.Counts.DoneOnBranch != 1 || res.Progress != (featurerun.Progress{Done: 1, Total: 8}) {
		t.Errorf("counts %+v progress %+v", res.Counts, res.Progress)
	}
	for _, w := range res.Warnings {
		if w.Bead == "px-e1.2" {
			t.Errorf("bd's hold on a done blocker is no warning in the run: %v", w)
		}
	}

	h.bd.Change("px-e1.2", func(i *beads.Issue) { i.Dependencies = i.Dependencies[:1] })
	h.bd.Change("px-e1.1", func(i *beads.Issue) { i.Dependencies = nil })
	writes := len(h.bd.Writes())
	res = h.status("fr1")
	if len(h.bd.Writes()) != writes {
		t.Errorf("a carried bead was written: %v", h.bd.Writes()[writes:])
	}
	var carried *featurerun.StatusBead
	for i := range res.Beads {
		if res.Beads[i].ID == "px-e1.1" {
			carried = &res.Beads[i]
		}
	}
	if carried == nil || carried.Note != "carried" || carried.State != "done_on_branch" ||
		carried.Commits["api"] != "1a2b3c4" {
		t.Fatalf("carried = %+v", carried)
	}
	if slices.ContainsFunc(res.Layers, func(l []string) bool { return slices.Contains(l, "px-e1.1") }) {
		t.Errorf("layers = %v", res.Layers)
	}
	_, out, _ := h.feature("status", "--run", "fr1")
	mustContain(t, "markdown", out, "Carried (left the scope, lands with the branch): px-e1.1")
}

// The run state follows the beads: waiting, stopped, and ready_to_land once
// an epic target has nothing left.
func TestFeatureRunStates(t *testing.T) {
	h := newFeatureHarness(t,
		testIssue("px-e1", "epic", "E"),
		testIssue("px-e1.1", "task", "A", dependsOn("parent-child", "px-e1"), dependsOn("blocks", "px-d1")),
		testIssue("px-d1", "decision", "D"))
	h.start()
	if got := h.status("fr1").Run.State; got != "waiting" {
		t.Errorf("with an open decision: %s", got)
	}
	h.bd.Change("px-d1", func(i *beads.Issue) { i.Status = "closed" })
	if got := h.status("fr1").Run.State; got != "active" {
		t.Errorf("with a ready bead: %s", got)
	}
	run, _ := h.runs.Get("fr1")
	run.Beads["px-e1.1"].State = "failed"
	if err := h.runs.Put(run); err != nil {
		t.Fatal(err)
	}
	if res := h.status("fr1"); res.Run.State != "stopped" || len(res.Next.Failed) != 1 {
		t.Errorf("with a failed bead: %s %v", res.Run.State, res.Next)
	}
	run, _ = h.runs.Get("fr1")
	run.Beads["px-e1.1"].State = "done_on_branch"
	if err := h.runs.Put(run); err != nil {
		t.Fatal(err)
	}
	res := h.status("fr1")
	if got := states(res); res.Run.State != "ready_to_land" || got["px-e1"] != "done_on_branch" ||
		res.Progress != (featurerun.Progress{Done: 2, Total: 2}) {
		t.Errorf("all done: %s %v %+v", res.Run.State, got, res.Progress)
	}
	// A bead that joins takes the epic back.
	h.bd.Edit(func(issues []beads.Issue) []beads.Issue {
		return append(issues, testIssue("px-e1.2", "task", "B", dependsOn("parent-child", "px-e1")))
	})
	res = h.status("fr1")
	if got := states(res); res.Run.State != "active" || got["px-e1"] != "waiting" || got["px-e1.2"] != "ready" {
		t.Errorf("after a join: %s %v", res.Run.State, got)
	}
}

// A cycle stops the scope from being followed, and says so.
func TestFeatureScopeError(t *testing.T) {
	h := newFeatureHarness(t)
	h.start()
	h.bd.Change("px-e1.1", func(i *beads.Issue) { dependsOn("blocks", "px-e1.2")(i) })
	writes := len(h.bd.Writes())
	h.sweep()
	res := h.status("fr1")
	if !strings.Contains(res.Run.ScopeError, "dependency cycle") || len(res.Beads) != 0 ||
		res.Run.State != "active" || res.Progress.Total != 8 || len(h.bd.Writes()) != writes {
		t.Errorf("status = %+v", res)
	}
	_, out, _ := h.feature("status", "--run", "fr1")
	mustContain(t, "markdown", out, "Scope error: dependency cycle")

	// The claims can still be given back.
	if code, _, errOut := h.feature("abandon", "--run", "fr1"); code != 0 {
		t.Fatal(errOut)
	}
	for _, id := range claimedAtStart {
		if got := h.bd.Issue(id); got.Status != "open" {
			t.Errorf("%s = %s", id, got.Status)
		}
	}
}

func TestFeatureList(t *testing.T) {
	h := newFeatureHarness(t)
	var list map[string]any
	h.featureJSON(&list, "list")
	if !reflect.DeepEqual(list, map[string]any{"project": "", "beads_dir": "", "resolved_from": "",
		"runs": []any{}}) {
		t.Errorf("empty list = %v", list)
	}
	h.start()
	// Implementation note 40: with no filter there is no project, and
	// beads_dir is the one that every listed run has.
	h.featureJSON(&list, "list")
	if list["project"] != "" || list["resolved_from"] != "" || list["beads_dir"] != h.beadsDir {
		t.Errorf("unfiltered list = %v", list)
	}
	h.featureJSON(&list, "list", "--project", "x", "--state", "active,ready_to_land")
	want := map[string]any{"id": "fr1", "project": "proj-x", "target": "px-e1", "state": "active",
		"branch": exportBranch, "progress": map[string]any{"done": 0.0, "total": 8.0}, "live_flow": "",
		// The states of the scope as of the last sync (M6, for the TUI).
		"counts": map[string]any{"total": 12.0, "ready": 2.0, "waiting": 6.0, "needs_decision": 1.0,
			"blocked_by_run": 2.0, "closed": 1.0}}
	if list["project"] != "proj-x" || list["beads_dir"] != h.beadsDir || list["resolved_from"] != "flag" ||
		!reflect.DeepEqual(list["runs"], []any{want}) {
		t.Errorf("list = %v", list)
	}
	for _, args := range [][]string{{"--state", "abandoned"}, {"--project", "y"}, {"--repo", h.other}} {
		h.featureJSON(&list, append([]string{"list"}, args...)...)
		if len(list["runs"].([]any)) != 0 {
			t.Errorf("%v = %v", args, list)
		}
	}
	h.featureJSON(&list, "list", "--repo", filepath.Join(h.web))
	if len(list["runs"].([]any)) != 1 {
		t.Errorf("by repo = %v", list)
	}
	_, out, _ := h.feature("list")
	mustContain(t, "markdown", out, "- `fr1` `active` proj-x · target `px-e1` · `"+exportBranch+"` · 0/8 done")
}

func TestFeatureRunSurvivesARestart(t *testing.T) {
	h := newFeatureHarness(t, append(exportEpic(), testIssue("px-f1", "task", "Second"))...)
	h.start("--rules-file", rulesFile(t, "Run make test.\n"))
	before := h.status("fr1")
	h.restart()

	after := h.status("fr1")
	if !reflect.DeepEqual(before, after) {
		t.Errorf("status changed over a restart:\n%+v\n%+v", before, after)
	}
	run, ok := h.runs.Get("fr1")
	if !ok || run.Rules != "Run make test.\n" || run.Beads["px-c9"].Prior.Assignee != "alice" ||
		run.Beads["px-e1"].AddedBy != "start" || run.Beads["px-e1"].AddedAt.IsZero() {
		t.Fatalf("restored run = %+v", run)
	}
	// It still owns its worktree, and the next run does not take its ID.
	code, _, errOut := capture(t, func() int {
		return cmdFlow(t.Context(), "start", []string{"--workdir", run.WorkflowDir, "--prompt", "p"})
	})
	if code != 1 || !strings.Contains(errOut, "feature run fr1") {
		t.Errorf("flow start after a restart: %d %s", code, errOut)
	}
	var res featurerun.StartResult
	h.featureJSON(&res, "start", "--project", "x", "--target", "px-f1")
	if res.Run.ID != "fr2" {
		t.Errorf("next run = %s", res.Run.ID)
	}
	// And the prior assignee, which only the record knows, comes back.
	if code, _, errOut := h.feature("abandon", "--run", "fr1"); code != 0 {
		t.Fatal(errOut)
	}
	if got := h.bd.Issue("px-c9"); got.Assignee != "alice" {
		t.Errorf("px-c9 = %+v", got)
	}
}
