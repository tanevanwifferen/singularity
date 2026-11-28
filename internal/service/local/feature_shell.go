package local

// The project commands of feature runs (setup, teardown, pre-land hooks and
// the check) run with sh, each in a process group of its own. The daemon
// knows every group that runs, and kills them all when it stops: a command
// of a daemon that is gone must not run on, because the next daemon would
// not know it. A setup that ran on as an orphan could make, after the next
// daemon's teardown, what that teardown removes.
//
// A command that a stop killed ends with stopped set, and its caller writes
// no result: to the record it is a command that a stop cut off, which the
// next daemon ends as such (a setup or teardown: "the daemon stopped while
// it ran") or recovers (a land: interrupted). Only a stop that runs its
// shutdown kills: after a SIGKILL of the daemon the groups run on (see the
// plan's implementation notes, M6).

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// errDaemonStopping means the daemon stops, and killed the command (or did
// not start it): its result is not written.
var errDaemonStopping = errors.New("the daemon stops; the command was killed or not started, and its " +
	"result is not written")

// shellResult is how a command for sh ended.
type shellResult struct {
	Exit         int
	TimedOut     bool
	DurationSecs float64
	// Output is the end of the output (tail), on a failure.
	Output string
	// Stopped says that the daemon stops: the command was killed, or did
	// not start. Its result must not be written.
	Stopped bool
}

func (r shellResult) failed() bool { return r.Exit != 0 || r.TimedOut }

// shellGroups has the commands that run now. Its zero value is ready.
type shellGroups struct {
	mu       sync.Mutex
	stopping bool
	live     map[*exec.Cmd]struct{}
}

// stopped reports whether the daemon stops.
func (g *shellGroups) stopped() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.stopping
}

// stopAll kills the process group of every command that runs, and starts
// no command from now on.
func (g *shellGroups) stopAll() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.stopping = true
	for cmd := range g.live {
		killGroup(cmd)
	}
}

// killGroup kills the process group of a command that has started.
func killGroup(cmd *exec.Cmd) {
	if cmd.Cancel != nil {
		_ = cmd.Cancel()
		return
	}
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// start starts cmd and records it, unless the daemon stops. Both happen
// under the lock, so that stopAll kills every command that started.
func (g *shellGroups) start(cmd *exec.Cmd) (started bool, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopping {
		return false, nil
	}
	if err := cmd.Start(); err != nil {
		return false, err
	}
	if g.live == nil {
		g.live = map[*exec.Cmd]struct{}{}
	}
	g.live[cmd] = struct{}{}
	return true, nil
}

// done forgets cmd, and reports whether the daemon stops.
func (g *shellGroups) done(cmd *exec.Cmd) (stopping bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.live, cmd)
	return g.stopping
}

// run runs command with sh in dir, with the daemon's environment and env on
// top, in a process group of its own that is killed at timeout, or when the
// daemon stops.
func (g *shellGroups) run(ctx context.Context, dir, command string, env []string, timeout time.Duration) shellResult {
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
	ok, err := g.start(cmd)
	switch {
	case err == nil && !ok:
		return shellResult{Exit: -1, Stopped: true, Output: errDaemonStopping.Error()}
	case err == nil:
		err = cmd.Wait()
		if g.done(cmd) {
			return shellResult{Exit: -1, Stopped: true, Output: errDaemonStopping.Error()}
		}
	}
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

// StopCommands kills every setup, teardown, hook and check that runs now,
// and starts none from now on. The daemon calls it when it stops.
func (s *localFeatureService) StopCommands() { s.shells.stopAll() }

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
