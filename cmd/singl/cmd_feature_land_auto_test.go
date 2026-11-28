package main

// land.auto ("merge when green": the sweep lands a run that is
// ready_to_land) and land.push (only when the config says so; tested
// against a local bare repository, never a real remote).

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
)

func TestFeatureLandAuto(t *testing.T) {
	t.Run("lands only when every bead is done", func(t *testing.T) {
		h := newLandHarness(t)
		h.setFeatureRuns(project.FeatureRunsConfig{Check: "test -f api/feature.txt", Land: &project.LandConfig{Auto: true}})
		h.start()
		h.commitIn("fr1", "api", "feature.txt", "the feature\n")
		h.markDone("fr1", "px-e1.1", "px-e1.2")
		mainBefore := tip(t, h.api, "main")
		h.sweep()
		if run := h.run("fr1"); run.State != featurerun.StateActive || run.Land != nil ||
			tip(t, h.api, "main") != mainBefore || len(h.closes()) != 0 {
			t.Fatalf("a run with a bead not done landed: %s %+v", run.State, run.Land)
		}
		h.markDone("fr1", "px-e1.3")
		h.sweep()
		run := h.run("fr1")
		if run.State != featurerun.StateLanded || run.Land == nil || !run.Land.Auto ||
			run.Land.Outcome != featurerun.LandLanded || tip(t, h.api, "main") == mainBefore {
			t.Fatalf("after the sweep: %s %+v", run.State, run.Land)
		}
		h.assertLanded("px-e1.1", "px-e1.2", "px-e1.3", "px-e1")
	})
	t.Run("a failed land is not tried again", func(t *testing.T) {
		h := newLandHarness(t)
		h.setFeatureRuns(project.FeatureRunsConfig{Check: "false", Land: &project.LandConfig{Auto: true}})
		h.readyToLand()
		mainBefore := tip(t, h.api, "main")
		h.sweep()
		h.sweep()
		run := h.run("fr1")
		if run.State != featurerun.StateLandFailed || run.Land.Outcome != featurerun.LandCheckFailed ||
			run.Land.Attempt != 1 || !run.Land.Auto || tip(t, h.api, "main") != mainBefore {
			t.Fatalf("after two sweeps: %s %+v", run.State, run.Land)
		}
		if _, md, _ := h.feature("status", "--run", "fr1"); !strings.Contains(md,
			"Last land: check_failed (step check, attempt 1, started by the daemon: land.auto)") {
			t.Errorf("status does not say the land was automatic:\n%s", md)
		}
	})
	t.Run("not without a check", func(t *testing.T) {
		h := newLandHarness(t)
		h.setFeatureRuns(project.FeatureRunsConfig{Land: &project.LandConfig{Auto: true}})
		h.readyToLand()
		h.sweep()
		if run := h.run("fr1"); run.State != featurerun.StateReadyToLand || run.Land != nil {
			t.Fatalf("landed without a check: %s %+v", run.State, run.Land)
		}
	})
	t.Run("--auto-land on start", func(t *testing.T) {
		h := newLandHarness(t)
		h.setFeatureRuns(project.FeatureRunsConfig{Check: "true"})
		h.readyToLand("--auto-land")
		if s := h.run("fr1").Settings; s == nil || !s.AutoLand {
			t.Fatalf("settings = %+v", s)
		}
		h.sweep()
		if run := h.run("fr1"); run.State != featurerun.StateLanded || !run.Land.Auto {
			t.Fatalf("after the sweep: %s %+v", run.State, run.Land)
		}
	})
	t.Run("the sweep does not wait for the land", func(t *testing.T) {
		h := newLandHarness(t)
		gate := filepath.Join(t.TempDir(), "gate")
		h.setFeatureRuns(project.FeatureRunsConfig{Check: "while [ ! -f '" + gate + "' ]; do sleep 0.05; done",
			Land: &project.LandConfig{Auto: true}})
		h.readyToLand()
		sweeper := h.svc.Feature.(interface {
			SweepFeatureRuns(context.Context)
			WaitAutoLands()
		})
		// Whatever happens below, the check ends before the temp dirs go.
		t.Cleanup(func() {
			_ = os.WriteFile(gate, nil, 0o644)
			sweeper.WaitAutoLands()
		})
		done := make(chan struct{})
		go func() {
			sweeper.SweepFeatureRuns(context.Background())
			// A second sweep while the land runs starts no second land.
			sweeper.SweepFeatureRuns(context.Background())
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("the sweep waited for the check of an auto land")
		}
		h.await("the auto land's check", func() bool {
			run := h.run("fr1")
			return run.State == featurerun.StateLanding && run.Land.Phase == featurerun.LandPhaseCheck
		})
		if err := os.WriteFile(gate, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		sweeper.WaitAutoLands()
		if run := h.run("fr1"); run.State != featurerun.StateLanded || run.Land.Attempt != 1 || !run.Land.Auto {
			t.Fatalf("after the land: %s %+v", run.State, run.Land)
		}
	})
	t.Run("no auto: the sweep lands nothing", func(t *testing.T) {
		h := newLandHarness(t)
		h.setFeatureRuns(project.FeatureRunsConfig{Check: "true"})
		h.readyToLand()
		h.sweep()
		if run := h.run("fr1"); run.State != featurerun.StateReadyToLand {
			t.Fatalf("after the sweep: %s", run.State)
		}
	})
}

// withOrigin gives api a bare repository in a temp dir as origin, with
// main pushed, and answers its path.
func withOrigin(t *testing.T, h *featureHarness) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "origin.git")
	beadsGit(t, filepath.Dir(bare), "init", "-q", "--bare", "-b", "main", bare)
	beadsGit(t, h.api, "remote", "add", "origin", bare)
	beadsGit(t, h.api, "push", "-q", "origin", "main")
	return bare
}

func TestFeatureLandPush(t *testing.T) {
	t.Run("off by default: nothing is pushed", func(t *testing.T) {
		h := newLandHarness(t)
		bare := withOrigin(t, h)
		h.setFeatureRuns(project.FeatureRunsConfig{Check: "true"})
		h.readyToLand()
		before := tip(t, bare, "main")
		res := h.land(0)
		if res.Outcome != featurerun.LandLanded || res.Repos["api"].Pushed || tip(t, bare, "main") != before {
			t.Fatalf("land = %+v, origin main %s", res, tip(t, bare, "main"))
		}
	})
	t.Run("on: the merge goes to origin", func(t *testing.T) {
		h := newLandHarness(t)
		bare := withOrigin(t, h)
		h.setFeatureRuns(project.FeatureRunsConfig{Check: "true", Land: &project.LandConfig{Push: true}})
		h.readyToLand()
		res := h.land(0)
		merge := res.Repos["api"].Merge
		if res.Outcome != featurerun.LandLanded || !res.Repos["api"].Pushed || merge == nil ||
			tip(t, bare, "main") != merge.Commit || res.Repos["web"].Pushed {
			t.Fatalf("land = %+v, origin main %s", res, tip(t, bare, "main"))
		}
	})
	t.Run("refused by origin: push_failed, then resumed", func(t *testing.T) {
		h := newLandHarness(t)
		bare := withOrigin(t, h)
		h.setFeatureRuns(project.FeatureRunsConfig{Check: "true", Land: &project.LandConfig{Push: true}})
		h.readyToLand()
		// Somebody pushed to origin, so the merge is not a fast-forward
		// there.
		before := tip(t, bare, "main")
		clone := filepath.Join(t.TempDir(), "clone")
		beadsGit(t, filepath.Dir(clone), "clone", "-q", bare, clone)
		commitFile(t, clone, "theirs.txt", "theirs\n")
		beadsGit(t, clone, "push", "-q", "origin", "main")
		theirs := tip(t, bare, "main")

		res := h.land(1)
		if res.Outcome != featurerun.LandPushFailed || res.State != featurerun.StateLandFailed ||
			!res.Repos["api"].Merge.Merged || res.Repos["api"].Pushed || res.Repos["api"].PushError == "" ||
			len(h.closes()) != 0 || tip(t, bare, "main") != theirs {
			t.Fatalf("land = %+v", res)
		}
		mustContain(t, "reason", res.Reason, "everything is merged", "Nothing is forced")

		// The owner takes the other push back; a new land pushes and closes.
		beadsGit(t, bare, "update-ref", "refs/heads/main", before)
		res = h.land(0)
		if res.Outcome != featurerun.LandLanded || !res.Repos["api"].Pushed ||
			tip(t, bare, "main") != res.Repos["api"].Merge.Commit {
			t.Fatalf("land again = %+v", res)
		}
		h.assertLanded("px-e1.1", "px-e1.2", "px-e1.3", "px-e1")
	})
	t.Run("no origin", func(t *testing.T) {
		h := newLandHarness(t)
		h.setFeatureRuns(project.FeatureRunsConfig{Check: "true", Land: &project.LandConfig{Push: true}})
		h.readyToLand()
		res := h.land(1)
		if res.Outcome != featurerun.LandPushFailed {
			t.Fatalf("land = %+v", res)
		}
		mustContain(t, "push error", res.Repos["api"].PushError, "no remote origin")
		// Push turned off: the land goes on without it.
		h.setFeatureRuns(project.FeatureRunsConfig{Check: "true"})
		if res := h.land(0); res.Outcome != featurerun.LandLanded || res.Repos["api"].Pushed {
			t.Fatalf("land again = %+v", res)
		}
	})
}
