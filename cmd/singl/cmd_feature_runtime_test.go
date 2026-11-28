package main

// The runtime of feature runs (plan section 5.3): slots, the environment
// of the agents and of every project command, setup and teardown once each
// (also after a failure, a crash and a restart), and the exclusive steps.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

func runtimeTargets() []beads.Issue {
	return []beads.Issue{testIssue("px-a", "task", "First"), testIssue("px-b", "task", "Second"),
		testIssue("px-c", "task", "Third"), testIssue("px-d", "task", "Fourth")}
}

// runtimeConfig has slots slots; setup, teardown and the check write a line
// with their environment to log.
func runtimeConfig(log string, slots int) project.FeatureRunsConfig {
	return project.FeatureRunsConfig{
		Check: `echo "check $SINGL_RUN $API_PORT $DB" >> '` + log + `'`,
		Runtime: &project.RuntimeConfig{Slots: slots, PortBase: 18100, PortStep: 10,
			Env:      map[string]string{"API_PORT": "{port}", "DB": "px_{slot}"},
			Setup:    `echo "setup $SINGL_RUN $SINGL_SLOT $API_PORT $DB" >> '` + log + `'`,
			Teardown: `echo "teardown $SINGL_RUN $SINGL_SLOT" >> '` + log + `'`}}
}

func logLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func countLines(lines []string, prefix string) int {
	n := 0
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

func (h *featureHarness) startTarget(target string) featurerun.StartResult {
	h.t.Helper()
	var res featurerun.StartResult
	h.featureJSON(&res, "start", "--project", "x", "--target", target)
	return res
}

// landRun runs `feature land --json` for run id and decodes the answer.
func (h *featureHarness) landRun(id string, wantCode int, args ...string) featurerun.LandResult {
	h.t.Helper()
	globals.json = true
	defer func() { globals.json = false }()
	code, out, errOut := h.feature(append([]string{"land", "--run", id}, args...)...)
	if code != wantCode {
		h.t.Fatalf("feature land %s: exit %d, want %d: %s\n%s", id, code, wantCode, errOut, out)
	}
	var res featurerun.LandResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		h.t.Fatalf("feature land: %v\n%s", err, out)
	}
	return res
}

func slotOf(t *testing.T, info featurerun.Info) int {
	t.Helper()
	if info.Slot == nil {
		t.Fatalf("run %s has no slot", info.ID)
	}
	return *info.Slot
}

// Two runs take slots 0 and 1, with their own port and database; a third
// is refused and makes nothing. The env reaches the agents and the check.
// A land and an abandon each run the teardown once and free the slot, and
// after a restart the records decide: no slot is given twice.
func TestFeatureRuntimeSlotsAndEnv(t *testing.T) {
	h := newLandHarness(t, runtimeTargets()...)
	log := filepath.Join(t.TempDir(), "log")
	h.setFeatureRuns(runtimeConfig(log, 2))
	a, b := h.startTarget("px-a"), h.startTarget("px-b")
	if slotOf(t, a.Run) != 0 || slotOf(t, b.Run) != 1 || b.Run.Runtime == nil ||
		b.Run.Runtime.Env["API_PORT"] != "18110" || b.Run.Runtime.Env["DB"] != "px_1" ||
		b.Run.Runtime.SetupRun == nil || b.Run.Runtime.SetupRun.Exit != 0 || b.Run.Runtime.SetupRun.EndedAt == nil {
		t.Fatalf("starts: %+v %+v", a.Run, b.Run)
	}
	sameIDs(t, "log", logLines(t, log), "setup fr1 0 18100 px_0", "setup fr2 1 18110 px_1")

	h.refused([]string{"no free runtime slot", "fr1 (slot 0)", "fr2 (slot 1)"},
		"start", "--project", "x", "--target", "px-c")
	if strings.Contains(branches(t, h.api), "px-c") || h.bd.Issue("px-c").Status != "open" {
		t.Errorf("a refused start made something: %q %s", branches(t, h.api), h.bd.Issue("px-c").Status)
	}

	env := h.svc.Feature.(interface{ RunEnv(string) []string }).RunEnv("fr2")
	for _, want := range []string{"API_PORT=18110", "DB=px_1", "SINGL_RUN=fr2", "SINGL_SLOT=1",
		"SINGL_WORKFLOW_DIR=" + h.run("fr2").WorkflowDir} {
		if !slices.Contains(env, want) {
			t.Errorf("the agents' env %v lacks %s", env, want)
		}
	}

	h.commitIn("fr2", "api", "b.txt", "b\n")
	h.markDone("fr2", "px-b")
	if res := h.landRun("fr2", 0); res.Outcome != featurerun.LandLanded {
		t.Fatalf("land = %+v", res)
	}
	sameIDs(t, "log after the land", logLines(t, log)[2:], "check fr2 18110 px_1", "teardown fr2 1")
	if c := h.startTarget("px-c"); slotOf(t, c.Run) != 1 {
		t.Errorf("the slot a land freed: %v", c.Run.Slot)
	}

	var abandoned featurerun.AbandonResult
	h.featureJSON(&abandoned, "abandon", "--run", "fr1")
	h.refused([]string{"abandoned already"}, "abandon", "--run", "fr1")
	if n := countLines(logLines(t, log), "teardown fr1 0"); n != 1 || abandoned.Run.Runtime.TeardownRun == nil {
		t.Errorf("abandon ran the teardown %d times: %+v", n, abandoned.Run.Runtime)
	}

	h.restart()
	h.sweep()
	if d := h.startTarget("px-d"); slotOf(t, d.Run) != 0 {
		t.Errorf("after a restart the free slot is 0, got %v", d.Run.Slot)
	}
	h.refused([]string{"no free runtime slot", "fr3 (slot 1)", "fr4 (slot 0)"},
		"start", "--project", "x", "--target", "px-a")
	if n := countLines(logLines(t, log), "teardown"); n != 2 {
		t.Errorf("teardowns = %d: %v", n, logLines(t, log))
	}
}

// A daemon that stops between the end of a run and its teardown: the slot
// stays held until the sweep has run the teardown, once. A teardown that a
// stop cut off runs again, and holds the slot until it has ended (M6
// review, finding c); a setup that a stop cut off is ended with that
// reason and not run again.
func TestFeatureRuntimeAfterACrash(t *testing.T) {
	h := newLandHarness(t, runtimeTargets()...)
	log := filepath.Join(t.TempDir(), "log")
	h.setFeatureRuns(runtimeConfig(log, 1))
	h.startTarget("px-a")
	crash := func(id string, change func(*featurerun.Run)) {
		run := h.run(id)
		change(run)
		if err := h.runs.Put(run); err != nil {
			t.Fatal(err)
		}
		h.restart()
	}
	end := func(run *featurerun.Run) {
		ended := time.Now()
		run.State, run.EndedAt = featurerun.StateAbandoned, &ended
	}
	crash("fr1", end)
	h.refused([]string{"no free runtime slot", "fr1 (slot 0)"}, "start", "--project", "x", "--target", "px-b")
	h.sweep()
	h.sweep()
	if n := countLines(logLines(t, log), "teardown fr1 0"); n != 1 {
		t.Fatalf("teardown ran %d times: %v", n, logLines(t, log))
	}
	if b := h.startTarget("px-b"); slotOf(t, b.Run) != 0 {
		t.Fatalf("slot = %v", b.Run.Slot)
	}

	crash("fr2", func(run *featurerun.Run) {
		end(run)
		run.Runtime.TeardownRun = &featurerun.CommandRun{Command: run.Runtime.Teardown, StartedAt: time.Now()}
	})
	h.refused([]string{"no free runtime slot", "fr2 (slot 0)"}, "start", "--project", "x", "--target", "px-c")
	h.sweep()
	h.sweep()
	rt := h.run("fr2").Runtime
	if rt.TeardownRun.EndedAt == nil || rt.TeardownRun.Failed() ||
		countLines(logLines(t, log), "teardown fr2 0") != 1 {
		t.Fatalf("a cut-off teardown: %+v %v", rt.TeardownRun, logLines(t, log))
	}

	c := h.startTarget("px-c")
	if slotOf(t, c.Run) != 0 {
		t.Fatalf("slot = %v", c.Run.Slot)
	}
	crash("fr3", func(run *featurerun.Run) { run.Runtime.SetupRun.EndedAt = nil })
	h.sweep()
	if s := h.run("fr3").Runtime.SetupRun; s.EndedAt == nil || !strings.Contains(s.Error, "stopped") ||
		countLines(logLines(t, log), "setup fr3") != 1 {
		t.Errorf("a cut-off setup: %+v", s)
	}
	h.refused([]string{"no free runtime slot", "fr3 (slot 0)"}, "start", "--project", "x", "--target", "px-d")
}

// A setup that fails fails the start, which leaves nothing: the teardown
// runs (once) to remove what the setup made, the claims go back, the
// workflow goes, and the slot is free.
func TestFeatureRuntimeSetupFailure(t *testing.T) {
	h := newLandHarness(t, runtimeTargets()...)
	log := filepath.Join(t.TempDir(), "log")
	cfg := runtimeConfig(log, 1)
	good := cfg.Runtime.Setup
	cfg.Runtime.Setup = good + "; echo the database did not come up; exit 3"
	h.setFeatureRuns(cfg)
	before := runtimeTargets()
	h.refused([]string{"the setup", "exited 3", "the database did not come up"},
		"start", "--project", "x", "--target", "px-a")
	sameIDs(t, "log", logLines(t, log), "setup fr1 0 18100 px_0", "teardown fr1 0")
	if _, ok := h.runs.Get("fr1"); ok {
		t.Error("the run of a failed start is kept")
	}
	h.assertAsBefore(before[:1])
	if strings.Contains(branches(t, h.api), "px-a") {
		t.Errorf("branches: %q", branches(t, h.api))
	}
	cfg.Runtime.Setup = good
	h.setFeatureRuns(cfg)
	if res := h.startTarget("px-a"); slotOf(t, res.Run) != 0 || res.Run.ID != "fr2" {
		t.Errorf("start after the fix: %+v", res.Run)
	}
}

// With exclusive ["check", "setup"], the setup of a second run waits while
// the first run's check runs: of all runs of a project, one such step runs
// at a time.
func TestFeatureRuntimeExclusive(t *testing.T) {
	h := newLandHarness(t, runtimeTargets()...)
	dir := t.TempDir()
	gate, started, ended := filepath.Join(dir, "gate"), filepath.Join(dir, "started"), filepath.Join(dir, "ended")
	h.setFeatureRuns(project.FeatureRunsConfig{
		Check: `touch '` + started + `'; while [ ! -f '` + gate + `' ]; do sleep 0.02; done; touch '` + ended + `'`,
		Runtime: &project.RuntimeConfig{Exclusive: []string{project.StepCheck, project.StepSetup},
			// The first setup runs before any check; a later one must not
			// run while a check runs.
			Setup: `[ ! -f '` + started + `' ] || [ -f '` + ended + `' ] || exit 9`}})
	h.startTarget("px-a")
	h.commitIn("fr1", "api", "a.txt", "a\n")
	h.markDone("fr1", "px-a")
	landed := make(chan error, 1)
	go func() {
		res, err := h.svc.Feature.Land(context.Background(), service.BeadsTarget{}, "fr1", service.FeatureLandOptions{})
		if err == nil && res.Outcome != featurerun.LandLanded {
			err = errorString(string(res.Outcome) + ": " + res.Reason)
		}
		landed <- err
	}()
	waitFor(t, "the check", func() bool { _, err := os.Stat(started); return err == nil })
	startedRun := make(chan error, 1)
	go func() {
		_, err := h.svc.Feature.Start(context.Background(), service.BeadsTarget{Project: "x"},
			service.FeatureStartOptions{Target: "px-b"})
		startedRun <- err
	}()
	select {
	case err := <-startedRun:
		t.Fatalf("the second setup did not wait for the check: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := <-landed; err != nil {
		t.Fatalf("land: %v", err)
	}
	if err := <-startedRun; err != nil {
		t.Fatalf("second start: %v", err)
	}
	if s := h.run("fr2").Runtime.SetupRun; s == nil || s.Exit != 0 {
		t.Errorf("second setup = %+v", s)
	}
}

type errorString string

func (e errorString) Error() string { return string(e) }

// waitFor polls ok for up to 20 seconds.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}
