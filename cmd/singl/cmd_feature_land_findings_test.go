package main

// Three review findings of M4: a step that fails after everything is
// merged does not say merge_failed; a land that a stop left, with a
// feature_runs block that is not valid now, ends land_failed instead of
// staying landing; and "files moved" is said only of a merge that
// happened.

import (
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
)

// mergedLand makes the merge of fr1 by hand, as a land that stopped after
// it leaves it, and answers the record of that land in its close step.
func mergedLand(h *featureHarness) *featurerun.Land {
	h.t.Helper()
	t := h.t
	wt := h.run("fr1").Repos["api"].Worktree
	mainBefore, feature := tip(t, h.api, "main"), tip(t, wt, "HEAD")
	commit := gitOut(t, h.api, "commit-tree", feature+"^{tree}", "-p", mainBefore, "-p", feature, "-m", "m")
	gitMain(t, h.api, "merge", "-q", "--ff-only", commit)
	return landRecord(featurerun.LandPhaseClose, map[string]*featurerun.LandRepo{
		"api": {BaseRef: "main", Update: featurerun.UpdateUpToDate, DefaultAtUpdate: mainBefore,
			Merge: &featurerun.LandMerge{Style: "merge", Commit: commit, DefaultBefore: mainBefore, Feature: feature,
				Merged: true}},
		"web": {BaseRef: "main", Update: featurerun.UpdateNone, DefaultAtUpdate: tip(t, h.web, "main")}})
}

// bd fails in the close step, after everything is merged: the outcome is
// close_failed, the run stays merged and fail-closed (land_failed), and a
// new land finishes it.
func TestFeatureLandCloseStepErrorIsNotMergeFailed(t *testing.T) {
	h := newLandHarness(t)
	h.readyToLand()
	land := mergedLand(h)
	h.bd.FailWhen(false, "list")
	h.crash(land)
	run := h.run("fr1")
	if run.State != featurerun.StateLandFailed || run.Land.Outcome != featurerun.LandCloseFailed ||
		!run.Land.Repos["api"].Merge.Merged || len(h.closes()) != 0 {
		t.Fatalf("after the failed close: %s %+v", run.State, run.Land)
	}
	mustContain(t, "error", run.Land.Error, "the close step failed", "Everything is merged")
	h.bd.Heal()
	if res := h.land(0); res.Outcome != featurerun.LandLanded {
		t.Fatalf("land again = %+v", res)
	}
	h.assertLanded("px-e1.1", "px-e1.2", "px-e1.3", "px-e1")
}

// A daemon that stopped after the merge, and projects.json whose
// feature_runs block is not valid at the restart: the run is land_failed
// with the reason, not landing for ever. After the fix a land finishes.
func TestFeatureLandOrphanWithBadConfig(t *testing.T) {
	h := newLandHarness(t)
	h.readyToLand()
	land := mergedLand(h)
	h.setFeatureRuns(project.FeatureRunsConfig{Land: &project.LandConfig{MergeStyle: "rebase"}})
	h.crash(land)
	run := h.run("fr1")
	if run.State != featurerun.StateLandFailed || len(h.closes()) != 0 {
		t.Fatalf("after the restart: %s %+v", run.State, run.Land)
	}
	mustContain(t, "error", run.Land.Error, `land.merge_style "rebase"`, "Fix that, then land again")
	h.sweep()
	if got := h.run("fr1").State; got != featurerun.StateLandFailed {
		t.Fatalf("after another sweep: %s", got)
	}
	h.setFeatureRuns(project.FeatureRunsConfig{})
	if res := h.land(0); res.Outcome != featurerun.LandLanded {
		t.Fatalf("land after the fix = %+v", res)
	}
}

func TestFmtLandRepoFilesMovedOnlyWhenMerged(t *testing.T) {
	r := &featurerun.LandRepo{BaseRef: "main", Update: featurerun.UpdateMerged,
		Merge: &featurerun.LandMerge{Style: "merge", Commit: "c0ffee", DefaultBefore: "9f1c2e", CheckedOut: "/x/api"}}
	if got := fmtLandRepo("api", r); strings.Contains(got, "files moved") || !strings.Contains(got, "not merged") {
		t.Errorf("not merged: %s", got)
	}
	r.Merge.Merged = true
	if got := fmtLandRepo("api", r); !strings.Contains(got, "files moved in /x/api") {
		t.Errorf("merged: %s", got)
	}
}
