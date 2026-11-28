package main

// The edges of setup and teardown (M5 review, round 3): no teardown while a
// setup runs, a setup that a stop cut off keeps the run from work, and the
// sweep does not wait for a teardown.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// gated is a command that writes "<name>-start $SINGL_RUN" to log, waits
// until gate exists, and then writes "<name> $SINGL_RUN".
func gated(name, log, gate string) string {
	return `echo "` + name + `-start $SINGL_RUN" >> '` + log + `'; while [ ! -f '` + gate +
		`' ]; do sleep 0.02; done; echo "` + name + ` $SINGL_RUN" >> '` + log + `'`
}

func openGate(t *testing.T, gate string) {
	t.Helper()
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// While a start's setup runs, an abandon, a land and a flow are refused (their
// teardown could end before the setup and leave what it made), and the
// sweep does not take the setup for one that a stop cut off. Once the start
// has answered, the abandon runs the teardown after the setup.
func TestFeatureRuntimeNoTeardownDuringSetup(t *testing.T) {
	h := newLandHarness(t, runtimeTargets()...)
	dir := t.TempDir()
	log, gate := filepath.Join(dir, "log"), filepath.Join(dir, "gate")
	cfg := runtimeConfig(log, 1)
	cfg.Runtime.Setup = gated("setup", log, gate)
	h.setFeatureRuns(cfg)
	started := make(chan error, 1)
	go func() {
		_, err := h.svc.Feature.Start(context.Background(), service.BeadsTarget{Project: "x"},
			service.FeatureStartOptions{Target: "px-a"})
		started <- err
	}()
	waitFor(t, "the setup", func() bool { return countLines(logLines(t, log), "setup-start fr1") == 1 })

	h.refused([]string{"feature run fr1 is starting", "its setup runs now"}, "abandon", "--run", "fr1")
	// A flow is refused too (M5 review finding c): its agents would work
	// without what the setup makes. So is an update flow.
	h.refused([]string{"feature run fr1 is starting", "its setup runs now"}, "flow", "--run", "fr1", "--beads", "px-a")
	h.refused([]string{"feature run fr1 is starting", "its setup runs now"}, "flow", "--run", "fr1", "--update")
	if n := len(h.run("fr1").Flows); n != 0 {
		t.Errorf("a flow was recorded during the setup: %v", h.run("fr1").Flows)
	}
	res, err := h.svc.Feature.Land(context.Background(), service.BeadsTarget{}, "fr1", service.FeatureLandOptions{})
	if err != nil || res.Outcome != featurerun.LandRefused || !strings.Contains(res.Reason, "its setup runs now") {
		t.Errorf("a land during the setup: %+v %v", res, err)
	}
	h.sweep()
	if s := h.run("fr1").Runtime.SetupRun; s == nil || s.EndedAt != nil {
		t.Errorf("the sweep ended a setup that runs: %+v", s)
	}

	openGate(t, gate)
	if err := <-started; err != nil {
		t.Fatalf("start: %v", err)
	}
	var abandoned featurerun.AbandonResult
	h.featureJSON(&abandoned, "abandon", "--run", "fr1")
	// In this order: the teardown ran after the setup had ended.
	sameIDs(t, "log", logLines(t, log), "setup-start fr1", "setup fr1", "teardown fr1 0")
}

// A setup that a stop of the daemon cut off, or that never ran as the stop
// came during the claims, is ended by the sweep and not run again. The run
// then takes no flow and does not land, with the reason, until it is
// abandoned; the abandon runs its teardown.
func TestFeatureRuntimeCutSetupStopsWork(t *testing.T) {
	h := newLandHarness(t, runtimeTargets()...)
	log := filepath.Join(t.TempDir(), "log")
	h.setFeatureRuns(runtimeConfig(log, 2))
	h.startTarget("px-a")
	h.startTarget("px-b")
	for id, change := range map[string]func(*featurerun.Runtime){
		"fr1": func(rt *featurerun.Runtime) { rt.SetupRun.EndedAt = nil },
		"fr2": func(rt *featurerun.Runtime) { rt.SetupRun = nil },
	} {
		run := h.run(id)
		change(run.Runtime)
		if err := h.runs.Put(run); err != nil {
			t.Fatal(err)
		}
	}
	h.restart()
	h.sweep()
	for id, want := range map[string]string{"fr1": "stopped while it ran", "fr2": "stopped before it ran"} {
		if s := h.run(id).Runtime.SetupRun; !s.Failed() || !strings.Contains(s.Error, want) {
			t.Errorf("%s: setup = %+v, want an error with %q", id, s, want)
		}
	}
	if n := countLines(logLines(t, log), "setup"); n != 2 {
		t.Errorf("a cut-off setup ran again: %v", logLines(t, log))
	}

	h.refused([]string{"feature run fr1 has no runtime", "stopped while it ran", "abandon --run fr1"},
		"flow", "--run", "fr1", "--beads", "px-a")
	h.refused([]string{"feature run fr2 has no runtime"}, "flow", "--run", "fr2", "--update")
	h.commitIn("fr1", "api", "a.txt", "a\n")
	h.markDone("fr1", "px-a")
	if res := h.landRun("fr1", 1); res.Outcome != featurerun.LandRefused ||
		!strings.Contains(res.Reason, "has no runtime") {
		t.Errorf("land of a run without its setup: %+v", res)
	}

	var abandoned featurerun.AbandonResult
	h.featureJSON(&abandoned, "abandon", "--run", "fr1")
	if n := countLines(logLines(t, log), "teardown fr1 0"); n != 1 {
		t.Errorf("teardowns of fr1: %v", logLines(t, log))
	}
}

// The sweep starts the teardown that a stop left undone and goes on: the
// claim sync and the auto lands of every project do not wait for it, and a
// second sweep does not start it again.
func TestFeatureRuntimeSweepDoesNotWaitForTeardown(t *testing.T) {
	h := newLandHarness(t, runtimeTargets()...)
	dir := t.TempDir()
	log, gate := filepath.Join(dir, "log"), filepath.Join(dir, "gate")
	cfg := runtimeConfig(log, 1)
	cfg.Runtime.Teardown = gated("teardown", log, gate)
	h.setFeatureRuns(cfg)
	h.startTarget("px-a")
	run := h.run("fr1")
	ended := time.Now()
	run.State, run.EndedAt = featurerun.StateAbandoned, &ended
	if err := h.runs.Put(run); err != nil {
		t.Fatal(err)
	}
	h.restart()

	sweeper := h.svc.Feature.(interface {
		SweepFeatureRuns(context.Context)
		WaitAutoLands()
	})
	for range 2 {
		swept := make(chan struct{})
		go func() {
			sweeper.SweepFeatureRuns(context.Background())
			close(swept)
		}()
		select {
		case <-swept:
		case <-time.After(10 * time.Second):
			openGate(t, gate)
			t.Fatal("the sweep waited for the teardown")
		}
		waitFor(t, "the teardown", func() bool { return countLines(logLines(t, log), "teardown-start") >= 1 })
	}
	openGate(t, gate)
	sweeper.WaitAutoLands()
	lines := logLines(t, log)
	if countLines(lines, "teardown-start fr1") != 1 || countLines(lines, "teardown fr1") != 1 {
		t.Errorf("the teardown ran more than once: %v", lines)
	}
	if rt := h.run("fr1").Runtime; rt.TeardownPending() || rt.TeardownRun.Exit != 0 {
		t.Errorf("teardown = %+v", rt.TeardownRun)
	}
}
