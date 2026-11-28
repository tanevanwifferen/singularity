package main

// A whole feature run against a really installed bd: start, one flow, the
// marks, and the land, whose closes bd itself orders: it refuses to close a
// bead before its blocker, and an epic before its children.

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
)

func TestFeatureLandAgainstRealBd(t *testing.T) {
	if testing.Short() {
		t.Skip("takes about half a minute with a real bd")
	}
	base, run := realBd(t) // skips without bd
	for _, kv := range [][2]string{{"GIT_AUTHOR_NAME", "t"}, {"GIT_AUTHOR_EMAIL", "t@example.invalid"},
		{"GIT_COMMITTER_NAME", "t"}, {"GIT_COMMITTER_EMAIL", "t@example.invalid"}} {
		t.Setenv(kv[0], kv[1])
	}
	h := &featureHarness{beadsHarness: base, stateDir: filepath.Join(t.TempDir(), "runs")}
	for _, repo := range []string{h.api, h.web, h.other} {
		base.gitMain(t, repo)
	}
	run("init", "--non-interactive", "--prefix=it", "--skip-agents", "--skip-hooks")
	h.beadsDir = filepath.Join(h.api, ".beads")
	h.restart()
	newFlowHarness(t, h)
	h.setFeatureRuns(project.FeatureRunsConfig{Check: "test -f api/a.txt"})

	create := func(id, kind string) {
		run("create", "--id="+id, "--title=Title "+id, "--type="+kind)
	}
	create("it-e", "epic")
	for _, child := range []string{"it-e.1", "it-e.2"} {
		create(child, "task")
		run("dep", "add", child, "it-e", "--type=parent-child")
	}
	run("dep", "add", "it-e.2", "it-e.1")

	var started featurerun.StartResult
	h.featureJSON(&started, "start", "--project", "x", "--target", "it-e")
	f := h.flow("--beads", "it-e.1,it-e.2")
	h.round(f.ID, 1, h.writes("api/a.txt"), verdict("accept", "it-e.1=met", "it-e.2=met"))
	h.commitStep(f.ID, h.worktree("api"))
	h.sweepBeads()
	if got := h.wait(0); got.Outcome != "idle" || got.Run.State != featurerun.StateReadyToLand {
		t.Fatalf("wait = %+v", got.FeatureProgress)
	}

	res := h.land(0)
	if res.Outcome != featurerun.LandLanded || !res.Repos["api"].Merge.Merged || !res.WorkflowRemoved {
		t.Fatalf("land = %+v", res)
	}
	sameIDs(t, "closed", res.Closed, "it-e.1", "it-e.2", "it-e")
	merge := res.Repos["api"].Merge.Commit
	if tip(t, h.api, "main") != merge || len(parents(t, h.api, merge)) != 2 {
		t.Errorf("main = %s, merge %s", tip(t, h.api, "main"), merge)
	}
	for _, id := range []string{"it-e.1", "it-e.2", "it-e"} {
		var issues []beads.Issue
		if err := json.Unmarshal([]byte(run("show", id, "--json")), &issues); err != nil || len(issues) != 1 {
			t.Fatalf("show %s: %v", id, err)
		}
		got := issues[0]
		if got.Status != "closed" || got.Metadata.String("singl.state") != "landed" || len(got.Labels) != 0 {
			t.Errorf("%s = %s %v %v", id, got.Status, got.Labels, got.Metadata)
		}
		mustContain(t, id+" reason", got.CloseReason, "landed in api main at "+merge[:12], "feature run fr1")
	}
	if got := h.run("fr1"); got.State != featurerun.StateLanded {
		t.Errorf("run = %s", got.State)
	}
}
