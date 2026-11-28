package featurerun

// The runtime of a run (plan section 5.3, lesson e): its slot, its
// environment, and the setup and teardown commands. All are fixed at the
// start, so that the teardown removes what the setup made, with the same
// environment.

import (
	"maps"
	"slices"
	"strconv"
	"time"
)

// CommandRun is one run of a project command (setup or teardown).
type CommandRun struct {
	Command      string  `json:"command"`
	Exit         int     `json:"exit"`
	TimedOut     bool    `json:"timed_out,omitempty"`
	DurationSecs float64 `json:"duration_secs"`
	// Output is the end of the output, on a failure.
	Output string `json:"output,omitempty"`
	// Error says why the command did not run, or did not end.
	Error     string     `json:"error,omitempty"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
}

// Failed reports whether the command ended and failed.
func (c *CommandRun) Failed() bool {
	return c != nil && c.EndedAt != nil && (c.Exit != 0 || c.TimedOut || c.Error != "")
}

// Runtime is what a run has of the project's runtime block.
type Runtime struct {
	// Env is the run's environment, with its placeholders filled in.
	Env       map[string]string `json:"env,omitempty"`
	Setup     string            `json:"setup,omitempty"`
	Teardown  string            `json:"teardown,omitempty"`
	Exclusive []string          `json:"exclusive,omitempty"`
	// SetupRun and TeardownRun are set when the command starts, and ended
	// when it ends. Each runs once.
	SetupRun    *CommandRun `json:"setup_run,omitempty"`
	TeardownRun *CommandRun `json:"teardown_run,omitempty"`
}

// TeardownPending reports whether the run has a teardown that has not
// ended yet.
func (r *Runtime) TeardownPending() bool {
	return r != nil && r.Teardown != "" && (r.TeardownRun == nil || r.TeardownRun.EndedAt == nil)
}

// HoldsSlot reports whether the run's slot is in use: while the run lives,
// and after it ended until its teardown has ended.
func (r *Run) HoldsSlot() bool {
	if r.Slot == nil {
		return false
	}
	return !r.State.Terminal() || r.Runtime.TeardownPending()
}

// Env is the run's runtime environment as NAME=value pairs, for agents and
// commands: the project's env with the placeholders filled in, and
// SINGL_RUN, SINGL_BRANCH, SINGL_WORKFLOW_DIR and SINGL_SLOT. A run
// without a runtime has none.
func (r *Run) Env() []string {
	if r.Runtime == nil {
		return nil
	}
	var out []string
	for _, name := range slices.Sorted(maps.Keys(r.Runtime.Env)) {
		out = append(out, name+"="+r.Runtime.Env[name])
	}
	out = append(out, "SINGL_RUN="+r.ID, "SINGL_BRANCH="+r.Branch, "SINGL_WORKFLOW_DIR="+r.WorkflowDir)
	if r.Slot != nil {
		out = append(out, "SINGL_SLOT="+strconv.Itoa(*r.Slot))
	}
	return out
}
