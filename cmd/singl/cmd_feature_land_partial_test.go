package main

// `feature land` with two repos: a default branch that moves in the check
// merges nothing anywhere, and a land that merged one repo (partial) can be
// finished after a conflict in the other.

import (
	"os"
	"path/filepath"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
)

// Two repos land; web's default branch moves in the check. Every repo is
// verified before the first ref moves, so api is not merged either: the
// outcome is default_moved, not partial. A new land lands both.
func TestFeatureLandDefaultMovedMergesNoRepo(t *testing.T) {
	h := newLandHarness(t)
	mark := filepath.Join(t.TempDir(), "moved")
	h.setFeatureRuns(project.FeatureRunsConfig{Check: "if [ ! -f " + mark + " ]; then touch " + mark +
		"; git -C " + h.web + " commit -q --allow-empty -m moved; fi"})
	h.start()
	h.commitIn("fr1", "api", "a.txt", "a\n")
	h.commitIn("fr1", "web", "w.txt", "w\n")
	h.markDone("fr1", "px-e1.1", "px-e1.2", "px-e1.3")
	apiBefore := tip(t, h.api, "main")

	res := h.land(1)
	if res.Outcome != featurerun.LandDefaultMoved || res.Repos["api"].Merge != nil || res.Repos["web"].Merge != nil {
		t.Fatalf("land = %+v", res)
	}
	mustContain(t, "reason", res.Reason, "web:", "moved during the land")
	if tip(t, h.api, "main") != apiBefore || len(h.closes()) != 0 {
		t.Fatalf("api was merged, or beads closed: main %s, closes %v", tip(t, h.api, "main"), h.closes())
	}

	res = h.land(0)
	if res.Outcome != featurerun.LandLanded || !res.Repos["api"].Merge.Merged || !res.Repos["web"].Merge.Merged {
		t.Fatalf("land again = %+v", res)
	}
}

// api is merged and web's merge fails (git will not write over an ignored
// file in web's main checkout): partial. Then web's default branch gets a
// commit that conflicts with the feature. The land stops with a conflict,
// an update flow (the only flow the run takes now) resolves it in web, a
// commit made in api after its merge is refused until it is taken off, and
// the land lands: api is not merged twice.
func TestFeatureLandPartialThenConflict(t *testing.T) {
	h := newFlowHarness(t, newLandHarness(t))
	h.setFeatureRuns(project.FeatureRunsConfig{Check: "true"})
	commitFile(t, h.web, ".gitignore", "secret.env\n")
	h.start()
	run := h.run("fr1")
	apiWT, webWT := run.Repos["api"].Worktree, run.Repos["web"].Worktree
	h.commitIn("fr1", "api", "a.txt", "a\n")
	commitFile(t, webWT, "w.txt", "the feature\n")
	if err := os.WriteFile(filepath.Join(webWT, "secret.env"), []byte("FROM BRANCH\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitMain(t, webWT, "add", "-f", "secret.env")
	gitMain(t, webWT, "commit", "-q", "-m", "add secret.env")
	h.markDone("fr1", "px-e1.1", "px-e1.2", "px-e1.3")
	local := filepath.Join(h.web, "secret.env")
	if err := os.WriteFile(local, []byte("LOCAL\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	res := h.land(1)
	if res.Outcome != featurerun.LandPartial || !res.Repos["api"].Merge.Merged || res.Repos["web"].Merge.Merged {
		t.Fatalf("land = %+v", res)
	}
	mustContain(t, "reason", res.Reason, "web:", "Other repos are merged already", "an update flow")
	apiMerged := tip(t, h.api, "main")
	h.refused([]string{"merged into a default branch in part"}, "abandon", "--run", "fr1")
	h.refused([]string{"merged into the default branch of api already", "no bead flow", "--update"},
		"flow", "--run", "fr1", "--beads", "px-e1.1")

	// The owner moves the file away; meanwhile web's main gets a commit
	// that conflicts with the feature.
	if err := os.Remove(local); err != nil {
		t.Fatal(err)
	}
	webMain := commitFile(t, h.web, "w.txt", "main's line\n")
	res = h.land(1)
	if res.Outcome != featurerun.LandConflict || res.Repos["web"].Update != featurerun.UpdateConflict ||
		res.Repos["api"].Merge.Commit != apiMerged {
		t.Fatalf("land after the move = %+v", res)
	}
	mustContain(t, "reason", res.Reason, "web: w.txt", "an earlier land merged api", "--update")

	var f flow.Flow
	h.featureJSON(&f, "flow", "--run", "fr1", "--update")
	mustContain(t, "goal", f.Goal, "that is not merged already",
		"- api: `"+apiWT+"`, default branch `main`; merged by an earlier land of this run. Change nothing",
		"- web: `"+webWT+"`, default branch `main`; this branch lacks 1 commit(s) of it", "Conflicts in web: w.txt")
	h.refused([]string{"no bead flow"}, "flow", "--run", "fr1", "--beads", "px-e1.1")
	h.round(f.ID, 1, func(queue.Task) {
		_, _ = runGitIgnoring(webWT, "merge", "--no-ff", "--no-commit", "main")
		if err := os.WriteFile(filepath.Join(webWT, "w.txt"), []byte("main's line\nthe feature\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitMain(t, webWT, "add", "w.txt")
	}, `{"verdict":"accept","summary":"resolved"}`)
	h.commitStep(f.ID, webWT)
	h.sweepBeads()
	if got := h.wait(0); got.Outcome != "idle" || got.Run.State != featurerun.StateReadyToLand {
		t.Fatalf("wait = %+v", got.FeatureProgress)
	}
	if p := parents(t, webWT, "HEAD"); len(p) != 2 || p[1] != webMain {
		t.Fatalf("the commit step did not commit the merge: %v", p)
	}

	// A commit in api after its merge would never land: refused.
	merged := h.run("fr1").Land.Repos["api"].Merge.Feature
	h.commitIn("fr1", "api", "late.txt", "late\n")
	h.refused([]string{"an earlier land merged api", "would be lost", "git reset --keep"}, "land", "--run", "fr1")
	gitMain(t, apiWT, "reset", "-q", "--keep", merged)

	res = h.land(0)
	if res.Outcome != featurerun.LandLanded || res.Repos["web"].Update != featurerun.UpdateUpToDate ||
		!res.Repos["web"].Merge.Merged || res.Repos["api"].Merge.Commit != apiMerged {
		t.Fatalf("land after the update flow = %+v", res)
	}
	if tip(t, h.api, "main") != apiMerged {
		t.Error("api was merged twice")
	}
	if got := gitOut(t, h.web, "show", "main:w.txt"); got != "main's line\nthe feature" {
		t.Errorf("web main:w.txt = %q", got)
	}
	assertClean(t, h.web)
	h.assertLanded("px-e1.1", "px-e1.2", "px-e1.3", "px-e1")
}
