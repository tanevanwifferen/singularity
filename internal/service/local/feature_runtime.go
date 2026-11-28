package local

// The runtime of feature runs (plan section 5.3, lesson e): slots, so that
// parallel runs do not share ports or databases; the run's environment,
// for its agents and every project command; setup and teardown, each once;
// and the steps that run one at a time in a project (exclusive).
//
// No project command ever runs in a main checkout: setup, teardown and the
// check run in the run's workflow dir, hooks in the run's worktrees. A
// directory that is gone is an error, never a reason to run elsewhere.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// shellResult is how a command for sh ended.
type shellResult struct {
	Exit         int
	TimedOut     bool
	DurationSecs float64
	// Output is the end of the output (tail), on a failure.
	Output string
}

func (r shellResult) failed() bool { return r.Exit != 0 || r.TimedOut }

// runShell runs command with sh in dir, with the daemon's environment and
// env on top, in a process group of its own that is killed at timeout.
func runShell(ctx context.Context, dir, command string, env []string, timeout time.Duration) shellResult {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	// A child that keeps the output open after a kill must not hold the land.
	cmd.WaitDelay = 5 * time.Second
	output := &tailWriter{}
	cmd.Stdout, cmd.Stderr = output, output
	inGroup(cmd)
	started := time.Now()
	err := cmd.Run()
	out := shellResult{DurationSecs: time.Since(started).Round(10 * time.Millisecond).Seconds(),
		TimedOut: ctx.Err() == context.DeadlineExceeded}
	var exit *exec.ExitError
	switch {
	case err == nil && !out.TimedOut:
		return out
	case errors.As(err, &exit):
		out.Exit = exit.ExitCode()
	default:
		out.Exit = -1
		if err != nil {
			_, _ = output.Write([]byte("\n" + err.Error()))
		}
	}
	out.Output = tail(output.String())
	return out
}

// The output that a project command keeps: while it runs, the last
// maxOutputBytes bytes (a command that loops on output must not fill the
// daemon's memory); in the run's record and in a goal, at most checkTail
// lines and maxTailBytes bytes.
const (
	maxOutputBytes = 64 << 10
	maxTailBytes   = 16 << 10
)

// tailWriter keeps the last maxOutputBytes bytes written to it. It holds at
// most twice that, so that a write costs no more than a copy of what it
// writes, on average.
type tailWriter struct {
	mu  sync.Mutex
	buf []byte
}

func (w *tailWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	if len(p) >= maxOutputBytes {
		w.buf = append(w.buf[:0], p[len(p)-maxOutputBytes:]...)
		return n, nil
	}
	if len(w.buf)+len(p) > 2*maxOutputBytes {
		w.buf = append(w.buf[:0], w.buf[len(w.buf)-maxOutputBytes:]...)
	}
	w.buf = append(w.buf, p...)
	return n, nil
}

// String is the last maxOutputBytes bytes written.
func (w *tailWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > maxOutputBytes {
		return string(w.buf[len(w.buf)-maxOutputBytes:])
	}
	return string(w.buf)
}

// tail is the end of s: its last checkTail lines, and of them at most the
// last maxTailBytes bytes, from the start of a character.
func tail(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > checkTail {
		lines = lines[len(lines)-checkTail:]
	}
	s = strings.Join(lines, "\n")
	if len(s) > maxTailBytes {
		s = s[len(s)-maxTailBytes:]
		for len(s) > 0 && !utf8.RuneStart(s[0]) {
			s = s[1:]
		}
		s = "[cut] ..." + s
	}
	return s
}

// exclusive takes the project's lock of the steps that run one at a time,
// when on; else it takes nothing. Its holder takes no other lock.
func (s *localFeatureService) exclusive(projectHandle string, on bool) (release func()) {
	if !on {
		return func() {}
	}
	v, _ := s.exclusiveLocks.LoadOrStore(projectHandle, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// slotLock is held from the choice of a slot until the run that has it is
// stored, so that two starts never take the same slot.
func (s *localFeatureService) slotLock(projectHandle string) (unlock func()) {
	v, _ := s.slotLocks.LoadOrStore(projectHandle, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// freeSlot is the lowest slot of the project that no run holds. The
// records decide, so a restart forgets no slot and frees none twice. With
// none free it is CONFLICT, naming the runs that hold them. The caller holds
// slotLock.
func (s *localFeatureService) freeSlot(projectHandle string, slots int) (int, error) {
	held := map[int]string{}
	for _, run := range s.runs.List() {
		if run.Project == projectHandle && run.HoldsSlot() {
			held[*run.Slot] = run.ID
		}
	}
	for slot := range slots {
		if _, ok := held[slot]; !ok {
			return slot, nil
		}
	}
	var holders []string
	for slot := range slots {
		holders = append(holders, fmt.Sprintf("%s (slot %d)", held[slot], slot))
	}
	return 0, conflictf("project %s has no free runtime slot: its %d slot(s) are held by %s; land or abandon a "+
		"run first (a slot is free once its run has ended and its teardown has run)", projectHandle, slots,
		strings.Join(holders, ", "))
}

// newRuntime is a run's runtime from the project's runtime block, with the
// placeholders filled in for the run's slot; nil without a block.
func newRuntime(cfg *project.RuntimeConfig, run *featurerun.Run) *featurerun.Runtime {
	if cfg == nil {
		return nil
	}
	return &featurerun.Runtime{Env: cfg.ExpandEnv(run.Slot, run.ID, run.Branch), Setup: cfg.Setup,
		Teardown: cfg.Teardown, Exclusive: slices.Clone(cfg.Exclusive)}
}

// RunEnv is the runtime environment of a run, for the agents of its flows.
func (s *localFeatureService) RunEnv(runID string) []string {
	if s.runs == nil {
		return nil
	}
	run, ok := s.runs.Get(runID)
	if !ok {
		return nil
	}
	return run.Env()
}

// The commands of a run's runtime.
const (
	cmdSetup    = "setup"
	cmdTeardown = "teardown"
)

// slotOf picks the setup or the teardown record of a runtime.
func slotOf(rt *featurerun.Runtime, which string) (**featurerun.CommandRun, string) {
	if which == cmdSetup {
		return &rt.SetupRun, rt.Setup
	}
	return &rt.TeardownRun, rt.Teardown
}

// commandKey is the key in s.commands of a setup or teardown of run id.
func commandKey(id, which string) string { return id + "/" + which }

// setupRunning reports whether the start of run id runs now in this daemon:
// from before its first save until its setup, or the undo of a failed one,
// has ended. A teardown must not run then: the setup could make what it
// removes after it ran.
func (s *localFeatureService) setupRunning(id string) bool {
	_, busy := s.commands.Load(commandKey(id, cmdSetup))
	return busy
}

// setupRefusal is why run takes no flow and does not land, or "": its setup
// failed, which happens to a live run only when a stop of the daemon cut it
// off (a setup that fails in `feature start` ends the run). Its agents and
// its check would run without the environment the setup makes.
func setupRefusal(run *featurerun.Run) string {
	if run.Runtime == nil || !run.Runtime.SetupRun.Failed() {
		return ""
	}
	return fmt.Sprintf("feature run %s has no runtime: %s. Abandon it (singl feature abandon --run %s, which "+
		"runs the teardown) and start it again", run.ID, commandFailure(cmdSetup, run.Runtime.SetupRun), run.ID)
}

// runRuntimeCommand runs the setup or the teardown of run id, once. The
// start of the command is stored before it runs; one that started and did
// not end, and that this daemon does not run now, was cut off by a stop and
// is ended as such, not run again. It answers the record, or nil when there
// is nothing to run, or when this daemon runs it now.
func (s *localFeatureService) runRuntimeCommand(ctx context.Context, id, which string) (*featurerun.CommandRun, error) {
	key := commandKey(id, which)
	if _, busy := s.commands.LoadOrStore(key, true); busy {
		return nil, nil
	}
	defer s.commands.Delete(key)
	return s.runCommandHeld(ctx, id, which)
}

// runCommandHeld is runRuntimeCommand for a caller that holds the key of
// the command in s.commands.
func (s *localFeatureService) runCommandHeld(ctx context.Context, id, which string) (*featurerun.CommandRun, error) {
	var run *featurerun.Run
	var claimed *featurerun.CommandRun
	err := s.withRun(service.BeadsTarget{}, id, func(locked *featurerun.Run) error {
		rt := locked.Runtime
		if rt == nil {
			return nil
		}
		record, command := slotOf(rt, which)
		switch {
		case command == "":
			return nil
		case *record != nil && (*record).EndedAt != nil:
			return nil
		case *record != nil:
			ended := s.now()
			(*record).EndedAt, (*record).Exit = &ended, -1
			(*record).Error = "the daemon stopped while it ran; it is not run again"
			return s.runs.Put(locked)
		}
		*record = &featurerun.CommandRun{Command: command, StartedAt: s.now()}
		claimed, run = *record, locked
		return s.runs.Put(locked)
	})
	if err != nil || claimed == nil {
		return nil, err
	}
	timeout := time.Duration(project.DefaultCheckTimeoutSecs) * time.Second
	if cfg, err := s.proj.featureRuns(service.ProjectHandle(run.Project)); err == nil {
		timeout = time.Duration(cfg.CheckTimeout()) * time.Second
	}
	if _, err := os.Stat(run.WorkflowDir); err != nil {
		claimed.Exit, claimed.Error = -1, fmt.Sprintf("the workflow dir %s is not there, so nothing ran", run.WorkflowDir)
	} else {
		release := s.exclusive(run.Project, slices.Contains(run.Runtime.Exclusive, which))
		res := runShell(ctx, run.WorkflowDir, claimed.Command, run.Env(), timeout)
		release()
		claimed.Exit, claimed.TimedOut, claimed.DurationSecs, claimed.Output = res.Exit, res.TimedOut,
			res.DurationSecs, res.Output
	}
	ended := s.now()
	claimed.EndedAt = &ended
	err = s.withRun(service.BeadsTarget{}, id, func(locked *featurerun.Run) error {
		if locked.Runtime == nil {
			return nil
		}
		record, _ := slotOf(locked.Runtime, which)
		*record = claimed
		return s.runs.Put(locked)
	})
	return claimed, err
}

// commandFailure says how a setup or teardown failed, or "".
func commandFailure(which string, c *featurerun.CommandRun) string {
	switch {
	case c == nil || !c.Failed():
		return ""
	case c.Error != "":
		return fmt.Sprintf("the %s `%s`: %s", which, c.Command, c.Error)
	case c.TimedOut:
		return fmt.Sprintf("the %s `%s` did not end in time; its output ends with:\n%s", which, c.Command, c.Output)
	}
	return fmt.Sprintf("the %s `%s` exited %d; its output ends with:\n%s", which, c.Command, c.Exit, c.Output)
}

// teardown runs the teardown of run id, once, and says how it failed, or
// "". Its slot is free once it has ended, whatever its exit.
func (s *localFeatureService) teardown(ctx context.Context, id string) string {
	c, err := s.runRuntimeCommand(ctx, id, cmdTeardown)
	if err != nil {
		return "the teardown: " + err.Error()
	}
	return commandFailure(cmdTeardown, c)
}

// recoverRuntimes ends a setup or teardown that a stopped daemon was
// running, and starts, for runs that ended, the teardown that a stopped
// daemon did not run. A teardown may take minutes, so each runs in a
// goroutine of its own (in s.background): the sweep does not wait for it.
// s.commands keeps a teardown from running twice. A run that is ending now
// is left to whoever ends it.
func (s *localFeatureService) recoverRuntimes(ctx context.Context) {
	for _, listed := range s.runs.List() {
		rt := listed.Runtime
		if rt == nil {
			continue
		}
		if _, now := s.ending.Load(listed.ID); now {
			continue
		}
		cut := rt.SetupRun != nil && rt.SetupRun.EndedAt == nil
		if cut || rt.Setup != "" && rt.SetupRun == nil && !listed.State.Terminal() {
			if err := s.endCutSetup(listed.ID); err != nil {
				log.Printf("feature runs: %s: ending a setup that a stop cut off: %v", listed.ID, err)
			}
		}
		if !listed.State.Terminal() || !rt.TeardownPending() {
			continue
		}
		if _, busy := s.commands.Load(commandKey(listed.ID, cmdTeardown)); busy {
			continue
		}
		s.background.Add(1)
		go func(id string) {
			defer s.background.Done()
			if why := s.teardown(ctx, id); why != "" {
				log.Printf("feature runs: %s: %s", id, why)
			}
		}(listed.ID)
	}
}

// endCutSetup ends the setup of a live run that a stop of the daemon cut
// off: one that started and did not end, or that never started although
// the run was saved (the stop came during the claims). It is not run again:
// the run then refuses flows and lands (setupRefusal) until it is
// abandoned. A start that runs now in this daemon is left alone.
func (s *localFeatureService) endCutSetup(id string) error {
	key := commandKey(id, cmdSetup)
	if _, busy := s.commands.LoadOrStore(key, true); busy {
		return nil
	}
	defer s.commands.Delete(key)
	return s.withRun(service.BeadsTarget{}, id, func(run *featurerun.Run) error {
		rt := run.Runtime
		if rt == nil {
			return nil
		}
		ended := s.now()
		switch {
		case rt.SetupRun == nil && rt.Setup != "" && !run.State.Terminal():
			rt.SetupRun = &featurerun.CommandRun{Command: rt.Setup, Exit: -1, StartedAt: ended, EndedAt: &ended,
				Error: "the daemon stopped before it ran; it is not run"}
		case rt.SetupRun.EndedAt == nil:
			rt.SetupRun.EndedAt, rt.SetupRun.Exit = &ended, -1
			rt.SetupRun.Error = "the daemon stopped while it ran; it is not run again"
		default:
			return nil
		}
		if !run.State.Terminal() {
			log.Printf("feature runs: %s", setupRefusal(run))
		}
		return s.runs.Put(run)
	})
}
