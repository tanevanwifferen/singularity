package main

// A feature flow against a really installed bd, through every layer: both
// readings of "ready", the goal, the marks on the branch, and an abandon.

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
)

func TestFeatureFlowAgainstRealBd(t *testing.T) {
	if testing.Short() {
		t.Skip("takes about a minute with a real bd")
	}
	base, run := realBd(t) // skips without bd
	h := &featureHarness{beadsHarness: base, stateDir: filepath.Join(t.TempDir(), "runs")}
	for _, repo := range []string{h.api, h.web, h.other} {
		base.gitMain(t, repo)
	}
	run("init", "--non-interactive", "--prefix=it", "--skip-agents", "--skip-hooks")
	h.beadsDir = filepath.Join(h.api, ".beads")
	h.restart()
	newFlowHarness(t, h)

	create := func(id, kind string, extra ...string) {
		run(append([]string{"create", "--id=" + id, "--title=Title " + id, "--type=" + kind}, extra...)...)
	}
	create("it-e", "epic")
	// it-w waits-for it-y, which has no children. it-1 needs a decision that
	// is closed, it-2 needs it-1.
	for _, child := range []string{"it-e.1", "it-e.2", "it-e.3", "it-e.4", "it-e.5"} {
		create(child, "task", "--acceptance=Accept "+child)
		run("dep", "add", child, "it-e", "--type=parent-child")
	}
	y, w := "it-e.4", "it-e.5"
	run("dep", "add", w, y, "--type=waits-for")
	create("it-dec", "decision")
	run("dep", "add", "it-e.1", "it-dec")
	run("close", "it-dec", "--reason=semicolon, UTF-8 with BOM")
	run("dep", "add", "it-e.2", "it-e.1")

	offered := func() []string {
		var issues []beads.Issue
		if err := json.Unmarshal([]byte(run("ready", "--limit=0", "--json")), &issues); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, i := range issues {
			ids = append(ids, i.ID)
		}
		return ids
	}
	// The disagreements as bd itself has them, before any claim. bd offers the
	// waiter although it-y is open.
	if got := offered(); !slices.Contains(got, w) || !slices.Contains(got, "it-e.3") {
		t.Fatalf("bd ready = %v", got)
	}
	// A finding blocks the epic: bd hides all of its children.
	create("it-n", "bug")
	run("dep", "add", "it-e", "it-n")
	if got := offered(); slices.Contains(got, "it-e.3") || slices.Contains(got, w) || !slices.Contains(got, "it-n") {
		t.Fatalf("bd ready with a blocked epic = %v", got)
	}

	var started map[string]any
	h.featureJSON(&started, "start", "--project", "x", "--target", "it-e")
	h.refused([]string{"the two readings of it-e.3 disagree", "its parent it-e is blocked by it-n"},
		"flow", "--run", "fr1", "--beads", "it-e.3")
	// With the blocker in the flow, only the waits-for question is left.
	h.refused([]string{"the two readings of " + w + " disagree: bd would offer it", "it needs " + y + " (waits-for)"},
		"flow", "--run", "fr1", "--beads", "it-n,"+w)
	if flows, _ := h.flows.List(nil); len(flows) != 0 {
		t.Fatalf("flows = %v", flows)
	}

	f := h.flow("--beads", "it-n,it-e.1,it-e.2")
	mustContain(t, "goal", f.Goal, "- it-dec (blocks, closed)\n  Decided: semicolon, UTF-8 with BOM",
		"Accept it-e.1", "# Bead it-e.2")
	h.round(f.ID, 1, h.writes("api/a.txt"), verdict("accept", "it-n=met", "it-e.1=met", "it-e.2=not_attempted"))
	h.commitStep(f.ID, h.worktree("api"))
	h.sweepBeads()

	show := func(id string) beads.Issue {
		var issues []beads.Issue
		if err := json.Unmarshal([]byte(run("show", id, "--include-comments", "--json")), &issues); err != nil ||
			len(issues) != 1 {
			t.Fatalf("show %s: %v", id, err)
		}
		return issues[0]
	}
	head := strings.TrimSpace(gitOut(t, h.worktree("api"), "rev-parse", "HEAD"))
	marked := func() {
		t.Helper()
		for _, id := range []string{"it-n", "it-e.1"} {
			got := show(id)
			if got.Status != "in_progress" || got.Assignee != "singularity" ||
				!slices.Equal(got.Labels, []string{"singl:on-branch"}) ||
				got.Metadata.String("singl.state") != "done_on_branch" ||
				got.Metadata.String("singl.commits") != "api@"+head {
				t.Errorf("%s = %s %q %v %v", id, got.Status, got.Assignee, got.Labels, got.Metadata)
			}
			if len(got.Comments) != 1 || !strings.Contains(got.Comments[0].Text, "closes when the feature lands") {
				t.Errorf("%s comments = %+v", id, got.Comments)
			}
		}
		if got := show("it-e.2"); got.Metadata.String("singl.state") != "queued" || len(got.Labels) != 0 ||
			len(got.Comments) != 1 {
			t.Errorf("it-e.2 = %v %v %+v", got.Metadata, got.Labels, got.Comments)
		}
	}
	marked()
	// Once, also when the mark on the flow was lost with the daemon.
	if err := h.flows.MarkBeadSynced(f.ID, ""); err != nil {
		t.Fatal(err)
	}
	h.restartDaemon()
	h.sweepBeads()
	marked()
	if got := h.wait(0); got.Outcome != "idle" || got.Run.State != "active" {
		t.Errorf("wait = %+v", got.FeatureProgress)
	}
	if got := offered(); slices.Contains(got, "it-e.1") || slices.Contains(got, "it-n") {
		t.Errorf("bd offers a bead that is done on the branch: %v", got)
	}

	// bd still holds it-e.2 behind it-e.1, and the run does not.
	second := h.flow("--beads", "it-e.2,it-e.3", "--max-rounds", "1")
	mustContain(t, "goal", second.Goal, "- it-e.1 Title it-e.1 — api@"+head[:12])
	h.round(second.ID, 1, nil, verdict("reject", "it-e.2=not_met", "it-e.3=not_met"))
	h.sweepBeads()
	if got := show("it-e.3"); got.Metadata.String("singl.state") != "failed" || len(got.Comments) != 1 {
		t.Errorf("it-e.3 = %v %+v", got.Metadata, got.Comments)
	}
	if code, _, errOut := capture(t, func() int {
		return cmdFlow(context.Background(), "continue", []string{"--id", second.ID})
	}); code != 0 {
		t.Fatal(errOut)
	}
	if got := show("it-e.3"); got.Metadata.String("singl.state") != "in_flow" {
		t.Errorf("continued = %v", got.Metadata)
	}

	if code, _, errOut := h.feature("abandon", "--run", "fr1"); code != 0 {
		t.Fatal(errOut)
	}
	for _, id := range []string{"it-n", "it-e.1", "it-e.3"} {
		got := show(id)
		if got.Status != "open" || len(got.Labels) != 0 || got.Metadata.String("singl.state") != "abandoned" ||
			got.Metadata.String("singl.run") != "fr1" {
			t.Errorf("abandoned %s = %s %v %v", id, got.Status, got.Labels, got.Metadata)
		}
	}
	if got := show(y); got.Status != "open" || len(got.Metadata) != 0 {
		t.Errorf("%s = %s %v", y, got.Status, got.Metadata)
	}

	// A second run claims those beads, and gives the first run's note back.
	var second2 struct {
		Run struct {
			ID string `json:"id"`
		} `json:"run"`
	}
	h.featureJSON(&second2, "start", "--project", "x", "--target", "it-e", "--branch", "feat/again")
	if got := show("it-e.1"); got.Metadata.String("singl.run") != second2.Run.ID ||
		got.Metadata.String("singl.commits") != "" {
		t.Errorf("claimed again = %v", got.Metadata)
	}
	if code, _, errOut := h.feature("abandon", "--run", second2.Run.ID); code != 0 {
		t.Fatal(errOut)
	}
	if got := show("it-e.1"); got.Metadata.String("singl.run") != "fr1" ||
		got.Metadata.String("singl.state") != "abandoned" || got.Metadata.String("singl.commits") != "api@"+head ||
		got.Metadata.String("singl.branch") == "feat/again" {
		t.Errorf("after the second abandon = %v", got.Metadata)
	}
}
