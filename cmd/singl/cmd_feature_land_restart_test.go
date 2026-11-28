package main

// The land lock (one land per project at a time) and a daemon that stops in
// the middle of a land.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// Two runs of one project land at once. The second waits for the first (or,
// with --no-wait, is refused), and then lands on top of it: its update
// merges the first land.
func TestFeatureLandLock(t *testing.T) {
	h := newLandHarness(t, testIssue("px-a", "task", "First"), testIssue("px-b", "task", "Second"))
	dir := t.TempDir()
	gate := filepath.Join(dir, "gate")
	h.setFeatureRuns(project.FeatureRunsConfig{Check: `touch "` + dir + `/started-$(basename "$PWD")"; ` +
		`while [ ! -f "` + gate + `" ]; do sleep 0.02; done`})
	for _, target := range []string{"px-a", "px-b"} {
		var res featurerun.StartResult
		h.featureJSON(&res, "start", "--project", "x", "--target", target)
	}
	h.commitIn("fr1", "api", "a.txt", "a\n")
	h.commitIn("fr2", "api", "b.txt", "b\n")
	h.markDone("fr1", "px-a")
	h.markDone("fr2", "px-b")
	for _, id := range []string{"fr1", "fr2"} {
		if got := h.status(id).Run.State; got != featurerun.StateReadyToLand {
			t.Fatalf("%s = %s", id, got)
		}
	}
	started := func(id string) bool {
		_, err := os.Stat(filepath.Join(dir, "started-"+filepath.Base(h.run(id).WorkflowDir)))
		return err == nil
	}

	type landed struct {
		res *service.FeatureLandResult
		err error
	}
	land := func(id string) <-chan landed {
		out := make(chan landed, 1)
		go func() {
			res, err := h.svc.Feature.Land(context.Background(), service.BeadsTarget{}, id, service.FeatureLandOptions{})
			out <- landed{res, err}
		}()
		return out
	}
	first := land("fr1")
	h.await("the first check", func() bool { return started("fr1") })
	if got := h.run("fr1").State; got != featurerun.StateLanding {
		t.Errorf("first run = %s", got)
	}
	h.refused([]string{"another land of project proj-x is running"}, "land", "--run", "fr2", "--no-wait")
	second := land("fr2")
	time.Sleep(300 * time.Millisecond)
	if started("fr2") || h.run("fr2").State != featurerun.StateReadyToLand {
		t.Fatal("the second land did not wait for the first")
	}
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for i, ch := range []<-chan landed{first, second} {
		got := <-ch
		if got.err != nil || got.res.Outcome != featurerun.LandLanded {
			t.Fatalf("land %d: %+v %v", i+1, got.res, got.err)
		}
		if i == 1 && got.res.Repos["api"].Update != featurerun.UpdateMerged {
			t.Errorf("the second land did not update over the first: %+v", got.res.Repos["api"])
		}
	}
	for _, file := range []string{"a.txt", "b.txt"} {
		if gitOut(t, h.api, "cat-file", "-t", "main:"+file) != "blob" {
			t.Errorf("main lacks %s", file)
		}
	}
	assertClean(t, h.api)
}

// crash leaves run fr1 as a daemon that stopped in the middle of a land
// leaves it: landing, with the record as the land saved it; then the daemon
// starts again and sweeps.
func (h *featureHarness) crash(land *featurerun.Land) {
	h.t.Helper()
	run := h.run("fr1")
	run.State, run.Land = featurerun.StateLanding, land
	if err := h.runs.Put(run); err != nil {
		h.t.Fatal(err)
	}
	h.restart()
	h.sweep()
}

func landRecord(phase string, repos map[string]*featurerun.LandRepo) *featurerun.Land {
	return &featurerun.Land{Attempt: 1, Outcome: featurerun.LandRunning, Phase: phase, MergeStyle: "merge",
		Repos: repos, CloseOrder: []string{}, Closed: []string{}, StartedAt: time.Now()}
}

// A restart in each phase: a clean stop when nothing is merged (an update
// merge that was cut off is aborted), and the land finished when all is
// merged. Never a merge without a record.
func TestFeatureLandRestart(t *testing.T) {
	setup := func(t *testing.T) (*featureHarness, string, string) {
		h := newLandHarness(t)
		h.readyToLand()
		run := h.run("fr1")
		return h, run.Repos["api"].Worktree, tip(t, h.api, "main")
	}
	web := func(h *featureHarness) *featurerun.LandRepo {
		return &featurerun.LandRepo{BaseRef: "main", Update: featurerun.UpdateNone, DefaultAtUpdate: tip(h.t, h.web, "main")}
	}
	stopped := func(t *testing.T, h *featureHarness, mainBefore string, landAgain bool) {
		t.Helper()
		run := h.run("fr1")
		if run.State != featurerun.StateLandFailed || run.Land.Outcome != featurerun.LandInterrupted ||
			!strings.Contains(run.Land.Error, "before anything was merged") {
			t.Fatalf("after the restart: %s %+v", run.State, run.Land)
		}
		if tip(t, h.api, "main") != mainBefore || len(h.closes()) != 0 {
			t.Fatal("a stopped land merged or closed")
		}
		if !landAgain {
			return
		}
		if res := h.land(0); res.Outcome != featurerun.LandLanded {
			t.Fatalf("land after the restart = %+v", res)
		}
		h.assertLanded("px-e1.1", "px-e1.2", "px-e1.3", "px-e1")
	}

	t.Run("in the check, after the update", func(t *testing.T) {
		h, wt, _ := setup(t)
		commitFile(t, h.api, "other.txt", "other\n")
		mainBefore := tip(t, h.api, "main")
		gitMain(t, wt, "merge", "-q", "--no-ff", "--no-edit", "main")
		h.crash(landRecord(featurerun.LandPhaseCheck, map[string]*featurerun.LandRepo{
			"api": {BaseRef: "main", Update: featurerun.UpdateMerged, DefaultAtUpdate: mainBefore,
				UpdateCommit: tip(t, wt, "HEAD")}, "web": web(h)}))
		stopped(t, h, mainBefore, true)
	})
	t.Run("in an update merge", func(t *testing.T) {
		h, wt, _ := setup(t)
		commitFile(t, h.api, "feature.txt", "main's line\n")
		mainBefore := tip(t, h.api, "main")
		if _, err := runGitIgnoring(wt, "merge", "--no-edit", "main"); err == nil {
			t.Fatal("the merge did not conflict")
		}
		h.crash(landRecord(featurerun.LandPhaseUpdate, map[string]*featurerun.LandRepo{
			"api": {BaseRef: "main", Update: featurerun.UpdateMerging, DefaultAtUpdate: mainBefore}, "web": web(h)}))
		assertClean(t, wt)
		run := h.run("fr1")
		if run.State != featurerun.StateLandFailed || run.Land.Outcome != featurerun.LandInterrupted ||
			tip(t, h.api, "main") != mainBefore {
			t.Fatalf("after the restart: %s %+v", run.State, run.Land)
		}
	})
	// The record names the merge commit, and main is not there yet.
	t.Run("in the merge, before the ref moved", func(t *testing.T) {
		h, wt, mainBefore := setup(t)
		feature := tip(t, wt, "HEAD")
		commit := gitOut(t, h.api, "commit-tree", feature+"^{tree}", "-p", mainBefore, "-p", feature, "-m", "m")
		h.crash(landRecord(featurerun.LandPhaseMerge, map[string]*featurerun.LandRepo{
			"api": {BaseRef: "main", Update: featurerun.UpdateUpToDate, DefaultAtUpdate: mainBefore,
				Merge: &featurerun.LandMerge{Style: "merge", Commit: commit, DefaultBefore: mainBefore, Feature: feature,
					CheckedOut: h.api}}, "web": web(h)}))
		stopped(t, h, mainBefore, false)
	})
	// main moved to the recorded commit, and the daemon stopped before it
	// saved that: the restart reads it from git and finishes the land.
	t.Run("in the merge, after the ref moved", func(t *testing.T) {
		h, wt, mainBefore := setup(t)
		feature := tip(t, wt, "HEAD")
		commit := gitOut(t, h.api, "commit-tree", feature+"^{tree}", "-p", mainBefore, "-p", feature, "-m", "m")
		gitMain(t, h.api, "merge", "-q", "--ff-only", commit)
		h.crash(landRecord(featurerun.LandPhaseMerge, map[string]*featurerun.LandRepo{
			"api": {BaseRef: "main", Update: featurerun.UpdateUpToDate, DefaultAtUpdate: mainBefore,
				Merge: &featurerun.LandMerge{Style: "merge", Commit: commit, DefaultBefore: mainBefore, Feature: feature,
					CheckedOut: h.api}}, "web": web(h)}))
		run := h.run("fr1")
		if run.State != featurerun.StateLanded || run.Land.Outcome != featurerun.LandLanded ||
			tip(t, h.api, "main") != commit || !run.Land.WorkflowRemoved {
			t.Fatalf("after the restart: %s %+v, main %s", run.State, run.Land, tip(t, h.api, "main"))
		}
		sameIDs(t, "bd closes", h.closes(), "px-e1.1", "px-e1.2", "px-e1.3", "px-e1")
		h.assertLanded("px-e1.1", "px-e1.2", "px-e1.3", "px-e1")
		assertClean(t, h.api)
	})
	// As above, and main went on after the merge before the restart: the
	// recorded commit is in main, so it is merged all the same.
	t.Run("in the merge, after the ref moved and main went on", func(t *testing.T) {
		h, wt, mainBefore := setup(t)
		feature := tip(t, wt, "HEAD")
		commit := gitOut(t, h.api, "commit-tree", feature+"^{tree}", "-p", mainBefore, "-p", feature, "-m", "m")
		gitMain(t, h.api, "merge", "-q", "--ff-only", commit)
		later := commitFile(t, h.api, "later.txt", "later\n")
		h.crash(landRecord(featurerun.LandPhaseMerge, map[string]*featurerun.LandRepo{
			"api": {BaseRef: "main", Update: featurerun.UpdateUpToDate, DefaultAtUpdate: mainBefore,
				Merge: &featurerun.LandMerge{Style: "merge", Commit: commit, DefaultBefore: mainBefore, Feature: feature,
					CheckedOut: h.api}}, "web": web(h)}))
		run := h.run("fr1")
		if run.State != featurerun.StateLanded || run.Land.Outcome != featurerun.LandLanded ||
			!run.Land.Repos["api"].Merge.Merged || tip(t, h.api, "main") != later {
			t.Fatalf("after the restart: %s %+v, main %s", run.State, run.Land, tip(t, h.api, "main"))
		}
		mustContain(t, "reason", h.bd.Issue("px-e1.1").CloseReason, "main at "+commit[:12])
		h.assertLanded("px-e1.1", "px-e1.2", "px-e1.3", "px-e1")
	})
	t.Run("in the close", func(t *testing.T) {
		h, wt, mainBefore := setup(t)
		feature := tip(t, wt, "HEAD")
		commit := gitOut(t, h.api, "commit-tree", feature+"^{tree}", "-p", mainBefore, "-p", feature, "-m", "m")
		gitMain(t, h.api, "merge", "-q", "--ff-only", commit)
		h.bd.Change("px-e1.1", func(i *beadsIssue) { i.Status = "closed" })
		land := landRecord(featurerun.LandPhaseClose, map[string]*featurerun.LandRepo{
			"api": {BaseRef: "main", Update: featurerun.UpdateUpToDate, DefaultAtUpdate: mainBefore,
				Merge: &featurerun.LandMerge{Style: "merge", Commit: commit, DefaultBefore: mainBefore, Feature: feature,
					Merged: true}}, "web": web(h)})
		land.Closed = []string{"px-e1.1"}
		h.crash(land)
		if run := h.run("fr1"); run.State != featurerun.StateLanded || tip(t, h.api, "main") != commit {
			t.Fatalf("after the restart: %s %+v", run.State, run.Land)
		}
		sameIDs(t, "bd closes", h.closes(), "px-e1.2", "px-e1.3", "px-e1")
	})
}
