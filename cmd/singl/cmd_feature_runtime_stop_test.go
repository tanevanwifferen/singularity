package main

// A stop of the daemon kills the project commands of feature runs that run
// then (M5 review, finding b): no setup, teardown, hook or check runs on as
// an orphan that the next daemon does not know. What a killed command would
// have written is not written; the next daemon handles it as a command that
// a stop cut off.

import (
	"context"
	"fmt"
	"os"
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

// A stop during an abandon's teardown kills the teardown. The slot stays
// held, and the next daemon runs the teardown again before the slot is
// free (M6 review, finding c): a new run must not get the slot while the
// cut teardown left its stack up. With --remove-workflow the workflow is
// kept, as the teardown runs there (round 2 of the review).
func TestFeatureRuntimeStopKillsTeardown(t *testing.T) {
	for _, remove := range []bool{false, true} {
		t.Run(fmt.Sprintf("remove-workflow=%v", remove), func(t *testing.T) {
			stopDuringAbandonTeardown(t, remove)
		})
	}
}

func stopDuringAbandonTeardown(t *testing.T, removeWorkflow bool) {
	h := newLandHarness(t, runtimeTargets()...)
	dir := t.TempDir()
	log, gate := filepath.Join(dir, "log"), filepath.Join(dir, "gate")
	cfg := runtimeConfig(log, 1)
	cfg.Runtime.Teardown = gated("teardown", log, gate)
	h.setFeatureRuns(cfg)
	h.startTarget("px-a")
	type answer struct {
		res *service.FeatureAbandonResult
		err error
	}
	abandoned := make(chan answer, 1)
	go func() {
		res, err := h.svc.Feature.Abandon(context.Background(), service.BeadsTarget{}, "fr1", removeWorkflow)
		abandoned <- answer{res, err}
	}()
	waitFor(t, "the teardown", func() bool { return countLines(logLines(t, log), "teardown-start fr1") == 1 })

	h.stopCommands()
	select {
	case got := <-abandoned:
		if got.err != nil {
			t.Fatalf("abandon = %v", got.err)
		}
		if got.res.WorkflowRemoved || got.res.RemoveCommand == "" {
			t.Errorf("abandon removed the workflow: %+v", got.res)
		}
		mustContain(t, "warnings", strings.Join(got.res.Warnings, "\n"),
			"the next daemon runs the teardown again", "The workflow is kept")
	case <-time.After(20 * time.Second):
		openGate(t, gate)
		t.Fatal("the abandon still waits for a teardown that the stop killed")
	}
	run := h.run("fr1")
	if rt := run.Runtime; rt.TeardownRun == nil || rt.TeardownRun.EndedAt != nil {
		t.Fatalf("the teardown's record = %+v, want started and not ended", rt.TeardownRun)
	}
	if _, err := os.Stat(run.WorkflowDir); err != nil {
		t.Fatalf("the workflow is gone: %v", err)
	}

	h.restart()
	h.refused([]string{"no free runtime slot", "fr1 (slot 0)"}, "start", "--project", "x", "--target", "px-b")
	openGate(t, gate)
	h.sweep()
	waitFor(t, "the teardown again", func() bool {
		rt := h.run("fr1").Runtime
		return rt.TeardownRun.EndedAt != nil
	})
	if rt := h.run("fr1").Runtime; rt.TeardownRun.Failed() || countLines(logLines(t, log), "teardown fr1") != 1 {
		t.Fatalf("teardown after the restart = %+v, log %v", rt.TeardownRun, logLines(t, log))
	}
	if b := h.startTarget("px-b"); slotOf(t, b.Run) != 0 {
		t.Fatalf("slot = %v", b.Run.Slot)
	}
}

// A stop during a land's teardown leaves the land at its cleanup step,
// with the workflow and the slot (round 2 of the M6 review): the next
// daemon goes on with the land, runs the teardown again, and only then
// removes the workflow and lands the run.
func TestFeatureRuntimeStopKillsLandTeardown(t *testing.T) {
	h := newLandHarness(t)
	dir := t.TempDir()
	log, gate := filepath.Join(dir, "log"), filepath.Join(dir, "gate")
	cfg := runtimeConfig(log, 1)
	cfg.Runtime.Teardown = gated("teardown", log, gate)
	h.setFeatureRuns(cfg)
	h.readyToLand()
	landed := make(chan error, 1)
	go func() {
		_, err := h.svc.Feature.Land(context.Background(), service.BeadsTarget{}, "fr1", service.FeatureLandOptions{})
		landed <- err
	}()
	waitFor(t, "the teardown", func() bool { return countLines(logLines(t, log), "teardown-start fr1") == 1 })

	h.stopCommands()
	select {
	case err := <-landed:
		if err == nil {
			t.Fatal("a land whose teardown the stop killed answered no error")
		}
	case <-time.After(20 * time.Second):
		openGate(t, gate)
		t.Fatal("the land still waits for a teardown that the stop killed")
	}
	run := h.run("fr1")
	if run.State != featurerun.StateLanding || run.Land.Phase != featurerun.LandPhaseCleanup || !run.HoldsSlot() {
		t.Fatalf("after the stop: %s at %s, holds the slot %v", run.State, run.Land.Phase, run.HoldsSlot())
	}
	if _, err := os.Stat(run.WorkflowDir); err != nil {
		t.Fatalf("the workflow is gone: %v", err)
	}

	h.restart()
	openGate(t, gate)
	h.sweep()
	run = h.run("fr1")
	if run.State != featurerun.StateLanded || !run.Land.WorkflowRemoved {
		t.Fatalf("after the restart: %s %s: %s, workflow removed %v", run.State, run.Land.Outcome, run.Land.Error,
			run.Land.WorkflowRemoved)
	}
	if rt := run.Runtime; rt.TeardownRun.Failed() || countLines(logLines(t, log), "teardown fr1") != 1 {
		t.Fatalf("teardown after the restart = %+v, log %v", rt.TeardownRun, logLines(t, log))
	}
	if run.HoldsSlot() {
		t.Error("the slot is still held")
	}
}

// A stop during the teardown after a failed setup: the start does not undo
// (that would remove the workflow and the record, and the teardown would
// never run again). The run is kept with its slot, and its abandon runs the
// teardown again before the workflow goes.
func TestFeatureRuntimeStopKillsUndoTeardown(t *testing.T) {
	h := newLandHarness(t, runtimeTargets()...)
	dir := t.TempDir()
	log, gate := filepath.Join(dir, "log"), filepath.Join(dir, "gate")
	cfg := runtimeConfig(log, 1)
	cfg.Runtime.Setup = `echo "setup $SINGL_RUN" >> '` + log + `'; exit 3`
	cfg.Runtime.Teardown = gated("teardown", log, gate)
	h.setFeatureRuns(cfg)
	started := make(chan error, 1)
	go func() {
		_, err := h.svc.Feature.Start(context.Background(), service.BeadsTarget{Project: "x"},
			service.FeatureStartOptions{Target: "px-a"})
		started <- err
	}()
	waitFor(t, "the teardown", func() bool { return countLines(logLines(t, log), "teardown-start fr1") == 1 })

	h.stopCommands()
	select {
	case err := <-started:
		if err == nil {
			t.Fatal("start = nil")
		}
		mustContain(t, "start", err.Error(), "the daemon stopped during the teardown after that",
			"singl feature abandon --run fr1 --remove-workflow")
	case <-time.After(20 * time.Second):
		openGate(t, gate)
		t.Fatal("the start still waits for a teardown that the stop killed")
	}
	run := h.run("fr1")
	if _, err := os.Stat(run.WorkflowDir); err != nil || !run.HoldsSlot() {
		t.Fatalf("after the stop: workflow %v, holds the slot %v", err, run.HoldsSlot())
	}

	h.restart()
	h.sweep()
	h.refused([]string{"no free runtime slot", "fr1 (slot 0)"}, "start", "--project", "x", "--target", "px-b")
	openGate(t, gate)
	var abandoned featurerun.AbandonResult
	h.featureJSON(&abandoned, "abandon", "--run", "fr1", "--remove-workflow")
	if !abandoned.WorkflowRemoved {
		t.Errorf("abandon = %+v", abandoned)
	}
	sameIDs(t, "log", logLines(t, log), "setup fr1", "teardown-start fr1", "teardown-start fr1", "teardown fr1")
	h.setFeatureRuns(runtimeConfig(log, 1))
	if b := h.startTarget("px-b"); slotOf(t, b.Run) != 0 {
		t.Fatalf("slot = %v", b.Run.Slot)
	}
}
