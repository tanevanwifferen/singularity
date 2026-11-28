package main

// A stop of the daemon kills the project commands of feature runs that run
// then (M5 review, finding b): no setup, teardown, hook or check runs on as
// an orphan that the next daemon does not know. What a killed command would
// have written is not written; the next daemon handles it as a command that
// a stop cut off.

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

func (h *featureHarness) stopCommands() {
	h.t.Helper()
	h.svc.Feature.(interface{ StopCommands() }).StopCommands()
}

// A stop during a start's setup kills the setup. The start answers with no
// teardown and no undo; the record keeps the setup as started, so the next
// daemon ends it as cut off and the run takes no work until an abandon,
// which runs the teardown after the setup is gone.
func TestFeatureRuntimeStopKillsSetup(t *testing.T) {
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

	h.stopCommands()
	select {
	case err := <-started:
		if err == nil || !strings.Contains(err.Error(), "the daemon stopped during the setup of feature run fr1") {
			t.Fatalf("start = %v", err)
		}
	case <-time.After(20 * time.Second):
		openGate(t, gate)
		t.Fatal("the start still waits for a setup that the stop killed")
	}
	// A setup that lived on would write its last line now.
	openGate(t, gate)
	time.Sleep(300 * time.Millisecond)
	if lines := logLines(t, log); countLines(lines, "setup fr1") != 0 || countLines(lines, "teardown") != 0 {
		t.Errorf("after the stop: %v", lines)
	}
	if s := h.run("fr1").Runtime.SetupRun; s == nil || s.EndedAt != nil {
		t.Errorf("the setup's record = %+v, want started and not ended", s)
	}

	h.restart()
	h.sweep()
	if s := h.run("fr1").Runtime.SetupRun; !s.Failed() || !strings.Contains(s.Error, "stopped while it ran") {
		t.Errorf("setup after the restart = %+v", s)
	}
	h.refused([]string{"feature run fr1 has no runtime"}, "flow", "--run", "fr1", "--beads", "px-a")
	var abandoned featurerun.AbandonResult
	h.featureJSON(&abandoned, "abandon", "--run", "fr1")
	sameIDs(t, "log", logLines(t, log), "setup-start fr1", "teardown fr1 0")
}

// A stop during a land's check kills the check, and writes no outcome: the
// run stays landing, and the next daemon recovers it as interrupted, with
// nothing merged, not as a failed check.
func TestFeatureRuntimeStopKillsCheck(t *testing.T) {
	h := newLandHarness(t)
	dir := t.TempDir()
	log, gate := filepath.Join(dir, "log"), filepath.Join(dir, "gate")
	h.setFeatureRuns(project.FeatureRunsConfig{Check: gated("check", log, gate)})
	h.readyToLand()
	mainBefore := tip(t, h.api, "main")
	landed := make(chan error, 1)
	go func() {
		_, err := h.svc.Feature.Land(context.Background(), service.BeadsTarget{}, "fr1", service.FeatureLandOptions{})
		landed <- err
	}()
	waitFor(t, "the check", func() bool { return countLines(logLines(t, log), "check-start") == 1 })

	h.stopCommands()
	select {
	case err := <-landed:
		if err == nil {
			t.Fatal("a land whose check the stop killed answered no error")
		}
	case <-time.After(20 * time.Second):
		openGate(t, gate)
		t.Fatal("the land still waits for a check that the stop killed")
	}
	openGate(t, gate)
	time.Sleep(300 * time.Millisecond)
	if n := countLines(logLines(t, log), "check "); n != 0 {
		t.Errorf("the check ran on after the stop: %v", logLines(t, log))
	}
	if run := h.run("fr1"); run.State != featurerun.StateLanding || run.Land.Check != nil {
		t.Errorf("after the stop: %s, check %+v", run.State, run.Land.Check)
	}

	h.restart()
	h.sweep()
	run := h.run("fr1")
	if run.State != featurerun.StateLandFailed || run.Land.Outcome != featurerun.LandInterrupted {
		t.Fatalf("after the restart: %s %s: %s", run.State, run.Land.Outcome, run.Land.Error)
	}
	mustContain(t, "reason", run.Land.Error, "the daemon stopped during the check step")
	if tip(t, h.api, "main") != mainBefore {
		t.Error("something was merged")
	}
}
