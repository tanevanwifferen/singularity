package main

// M5 against a really installed bd: a run with a runtime slot, setup and
// teardown, a pre-land hook, land.auto and land.push (to a local bare
// repository in a temp dir), from the start to the land that the sweep
// makes by itself.

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
)

func TestFeatureRuntimeAgainstRealBd(t *testing.T) {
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
	commitFile(t, h.api, "db/m/0001_a.sql", "a\n")
	run("init", "--non-interactive", "--prefix=it", "--skip-agents", "--skip-hooks")
	h.beadsDir = filepath.Join(h.api, ".beads")
	h.restart()
	newFlowHarness(t, h)
	bare := withOrigin(t, h)
	log := filepath.Join(t.TempDir(), "log")
	cfg := runtimeConfig(log, 1)
	cfg.Check = `test -f api/db/m/0002_b.sql && echo "check $SINGL_RUN $DB" >> '` + log + `'`
	cfg.Land = &project.LandConfig{Auto: true, Push: true, Hooks: []project.LandHook{
		{Name: "order", Builtin: project.HookOrderedPrefix, Dirs: []string{"db/m"}, Repos: []string{"api"}}}}
	h.setFeatureRuns(cfg)

	run("create", "--id=it-e", "--title=Epic", "--type=epic")
	run("create", "--id=it-e.1", "--title=Migration", "--type=task")
	run("dep", "add", "it-e.1", "it-e", "--type=parent-child")
	run("create", "--id=it-x", "--title=Other", "--type=task")

	if res := h.startTarget("it-e"); slotOf(t, res.Run) != 0 {
		t.Fatalf("slot = %v", res.Run.Slot)
	}
	h.refused([]string{"no free runtime slot", "fr1 (slot 0)"}, "start", "--project", "x", "--target", "it-x")
	f := h.flow("--beads", "it-e.1")
	h.round(f.ID, 1, h.writes("api/db/m/0002_b.sql"), verdict("accept", "it-e.1=met"))
	h.commitStep(f.ID, h.worktree("api"))
	h.sweepBeads()
	if got := h.wait(0); got.Outcome != "idle" || got.Run.State != featurerun.StateReadyToLand {
		t.Fatalf("wait = %+v", got.FeatureProgress)
	}

	// The sweep lands it by itself: hook, check, merge, push, close,
	// teardown, cleanup.
	h.sweep()
	got := h.run("fr1")
	l := got.Land
	if got.State != featurerun.StateLanded || l == nil || !l.Auto || l.Outcome != featurerun.LandLanded ||
		!l.Repos["api"].Pushed || len(l.Repos["api"].Hooks) != 1 || l.Repos["api"].Hooks[0].Failed() {
		t.Fatalf("after the sweep: %s %+v", got.State, l)
	}
	merge := l.Repos["api"].Merge.Commit
	if tip(t, h.api, "main") != merge || tip(t, bare, "main") != merge {
		t.Errorf("main %s, origin %s, merge %s", tip(t, h.api, "main"), tip(t, bare, "main"), merge)
	}
	sameIDs(t, "log", logLines(t, log), "setup fr1 0 18100 px_0", "check fr1 px_0", "teardown fr1 0")
	for _, id := range []string{"it-e.1", "it-e"} {
		var issues []beads.Issue
		if err := json.Unmarshal([]byte(run("show", id, "--json")), &issues); err != nil || len(issues) != 1 {
			t.Fatalf("show %s: %v", id, err)
		}
		if issues[0].Status != "closed" || issues[0].Metadata.String("singl.state") != "landed" {
			t.Errorf("%s = %s %v", id, issues[0].Status, issues[0].Metadata)
		}
	}
	// The slot is free again.
	var second featurerun.StartResult
	h.featureJSON(&second, "start", "--project", "x", "--target", "it-x")
	if slotOf(t, second.Run) != 0 {
		t.Errorf("second slot = %v", second.Run.Slot)
	}
}
