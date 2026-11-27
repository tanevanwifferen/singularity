package main

// A feature run against a really installed bd, through every layer: the
// guarded claims and releases are bd's own.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
)

func TestFeatureRunAgainstRealBd(t *testing.T) {
	base, run := realBd(t) // skips without bd
	h := &featureHarness{beadsHarness: base, stateDir: filepath.Join(t.TempDir(), "runs")}
	for _, repo := range []string{h.api, h.web, h.other} {
		beadstest.Git(t, repo, "branch", "-M", "main")
	}
	run("init", "--non-interactive", "--prefix=it", "--skip-agents", "--skip-hooks")
	h.beadsDir = filepath.Join(h.api, ".beads")
	h.restart()

	create := func(id, kind string, extra ...string) {
		run(append([]string{"create", "--id=" + id, "--title=Title " + id, "--type=" + kind}, extra...)...)
	}
	create("it-e", "epic")
	for _, child := range []string{"it-e.1", "it-e.2"} {
		create(child, "task")
		run("dep", "add", child, "it-e", "--type=parent-child")
	}
	create("it-dec", "decision")
	create("it-msg", "message")
	create("it-out", "chore", "--assignee=alice")
	run("dep", "add", "it-e.2", "it-e.1")
	run("dep", "add", "it-e.2", "it-dec")
	run("dep", "add", "it-e.1", "it-out")
	run("dep", "add", "it-e.2", "it-msg")

	show := func(id string) beads.Issue {
		var issues []beads.Issue
		if err := json.Unmarshal([]byte(run("show", id, "--json")), &issues); err != nil || len(issues) != 1 {
			t.Fatalf("show %s: %v", id, err)
		}
		return issues[0]
	}
	held := func(id string) bool {
		issue := show(id)
		return issue.Status == "in_progress" && issue.Assignee == "singularity" &&
			issue.Metadata.String("singl.run") == "fr1"
	}

	var started featurerun.StartResult
	h.featureJSON(&started, "start", "--project", "x", "--target", "it-e")
	// it-e.2 and it-e are blocked in bd, and are claimed all the same.
	sameIDs(t, "claimed", started.Claimed, "it-e", "it-e.1", "it-e.2", "it-out")
	why := map[string]string{}
	for _, n := range started.NotClaimed {
		why[n.Bead] = n.Why
	}
	if why["it-dec"] != "decision" || why["it-msg"] != "type message" || len(why) != 2 {
		t.Errorf("not claimed = %v", why)
	}
	for _, id := range started.Claimed {
		if !held(id) {
			t.Errorf("%s = %+v", id, show(id))
		}
	}
	// bd protects the claim, and offers none of it as ready work.
	ready := run("ready", "--limit=0", "--json")
	for _, id := range []string{`"it-e.1"`, `"it-out"`} {
		if strings.Contains(ready, id) {
			t.Errorf("bd ready offers %s", id)
		}
	}
	if got := states(h.status("fr1")); got["it-out"] != "ready" || got["it-e.1"] != "waiting" ||
		got["it-dec"] != "needs_decision" || got["it-msg"] != "waiting" {
		t.Errorf("states = %v", got)
	}

	// A bead joins, then leaves.
	create("it-new", "bug", "--assignee=carol")
	run("dep", "add", "it-e", "it-new")
	h.sweep()
	res := h.status("fr1")
	if !held("it-new") || len(res.ScopeLog) != 1 || res.ScopeLog[0].Change != "added" {
		t.Errorf("join: %+v %v", show("it-new"), res.ScopeLog)
	}
	run("dep", "remove", "it-e", "it-new")
	res = h.status("fr1")
	if got := show("it-new"); got.Status != "open" || got.Assignee != "carol" || len(got.Metadata) != 0 {
		t.Errorf("leave: %+v", got)
	}
	if len(res.ScopeLog) != 2 || res.ScopeLog[1].Change != "removed" {
		t.Errorf("scope_log = %v", res.ScopeLog)
	}

	// The guard is bd's: an update of a bead that changed writes nothing.
	runner := beads.Runner{}
	err := runner.UpdateGuarded(t.Context(), beads.Workspace{Dir: h.api, BeadsDir: h.beadsDir}, "it-e.1",
		beads.GuardedUpdate{IfStatus: "open", Status: "in_progress", Assignee: beads.Actor}, beads.Actor)
	if !errors.Is(err, beads.ErrGuard) {
		t.Errorf("a stale guard: %v", err)
	}

	h.restart()
	code, _, errOut := capture(t, func() int {
		return cmdFlow(t.Context(), "start", []string{"--workdir", started.Run.WorkflowDir, "--prompt", "p"})
	})
	if code != 1 || !strings.Contains(errOut, "singl feature flow --run fr1") {
		t.Errorf("flow start in the run: %d %s", code, errOut)
	}

	var abandoned featurerun.AbandonResult
	h.featureJSON(&abandoned, "abandon", "--run", "fr1", "--remove-workflow")
	sameIDs(t, "released", abandoned.Released, "it-e", "it-e.1", "it-e.2", "it-out")
	for id, assignee := range map[string]string{"it-e": "", "it-e.1": "", "it-e.2": "", "it-out": "alice"} {
		if got := show(id); got.Status != "open" || got.Assignee != assignee || len(got.Metadata) != 0 {
			t.Errorf("%s = %s %q %v", id, got.Status, got.Assignee, got.Metadata)
		}
	}
	if !abandoned.WorkflowRemoved || branches(t, h.api) != "main" {
		t.Errorf("workflow: %+v %q", abandoned, branches(t, h.api))
	}
	if _, err := os.Stat(started.Run.WorkflowDir); !os.IsNotExist(err) {
		t.Errorf("workflow dir: %v", err)
	}
}
