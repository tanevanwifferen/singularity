package engine

// The driver's startup: create the hc terminal that runs claude, and wait
// until claude takes input.

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"
)

// start creates the terminal running claude and waits until claude is ready.
func (d *herdrDriver) start() error {
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("resolve cwd: %w", err)
	}
	host, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("resolve hostname: %w", err)
	}

	ctx, cancel := context.WithTimeout(d.ctx, hcCallTimeout)
	defer cancel()
	if err := d.hc.hello(ctx); err != nil {
		return err
	}
	// Best-effort: clears what SIGKILLed drivers left, without waiting for a
	// daemon restart.
	_, _ = d.hc.reapOrphans(ctx, host, herdrDriverAlive)

	// Answer claude's trust-this-folder dialog ahead of time (herdr_trust.go).
	// Best-effort: waitReady answers the dialog if it still appears.
	if d.trustFile != "" {
		if terr := herdrTrustWorkDir(d.trustFile, cwd); terr != nil {
			d.emit(herdrMarkerErr, fmt.Sprintf("could not mark %s trusted in %s: %v", cwd, d.trustFile, terr))
		}
	}

	if d.claude == "" {
		if d.claude, err = resolveClaude(); err != nil {
			return err
		}
	}
	params := hcRunParams{
		Argv:   append([]string{d.claude}, d.agentArgs...),
		Cwd:    cwd,
		Name:   d.name,
		Labels: herdrTerminalLabels(d.labels, d.name, cwd, host, os.Getpid()),
		Env:    herdrTerminalEnv(d.env),
		// Without these, a daemon that runs inside an hc terminal makes its
		// agents children that die with it and send it notes.
		NoParent: true,
		NoNotify: true,
	}
	if err := d.createTerminal(params); err != nil {
		return err
	}
	return d.waitReady()
}

// herdrTerminalEnv is what the terminal's environment overrides. A terminal
// gets the hc core's environment, never the driver's: PATH and
// CLAUDE_CONFIG_DIR are handed over so claude sees what the claude backend
// would, and the transcript is where the driver looks for it. The child
// session variables are blanked in case the core itself carries them.
// extra holds the agent's own NAME=value pairs (AgentOptions.ExtraEnv, the
// BEADS_DIR pin); they win.
func herdrTerminalEnv(extra []string) map[string]string {
	// MCP_TOOL_TIMEOUT keeps claude from giving up on an ask_questions call.
	env := map[string]string{"CLAUDE_NO_ANALYTICS": "true", "MCP_TOOL_TIMEOUT": mcpToolTimeoutMS}
	for _, k := range herdrChildEnvVars {
		env[k] = ""
	}
	for _, k := range []string{"PATH", "CLAUDE_CONFIG_DIR"} {
		if v := os.Getenv(k); v != "" {
			env[k] = v
		}
	}
	for _, kv := range extra {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			env[k] = v
		}
	}
	return env
}

func (d *herdrDriver) createTerminal(params hcRunParams) error {
	d.termMu.Lock()
	defer d.termMu.Unlock()
	if d.shuttingDown.Load() {
		return fmt.Errorf("shutting down")
	}
	// Not d.ctx: cancelling mid-request could create a terminal whose
	// address is never learned. A shutdown gives the reply a short while.
	ctx, cancel := context.WithTimeout(context.Background(), hcCallTimeout)
	defer cancel()
	stop := context.AfterFunc(d.ctx, func() { time.AfterFunc(herdrCreateGrace, cancel) })
	defer stop()
	var created hcTerminal
	err := d.hc.call(ctx, "terminal.run", params, &created)
	if hcKind(err) == hcKindNameTaken {
		params.Name = "" // the address and labels identify it just as well
		err = d.hc.call(ctx, "terminal.run", params, &created)
	}
	if err != nil {
		// An error from hc means no terminal. No reply proves nothing.
		d.unconfirmed = hcKind(err) == ""
		if hcKind(err) == hcKindUnavailable {
			return fmt.Errorf("herdr core server is not reachable (%w): start it with `%s server start`", err, d.hc.bin)
		}
		return fmt.Errorf("start claude in an hc terminal: %w", err)
	}
	if created.Address == "" {
		d.unconfirmed = true
		return fmt.Errorf("hc terminal.run returned no address")
	}
	d.terminal = created.Address
	return nil
}

// waitReady blocks until claude reports that it takes input. It answers
// claude's trust dialog if that appears; any other blocked state is a failed
// start.
func (d *herdrDriver) waitReady() error {
	deadline := time.Now().Add(d.timing.start)
	for {
		// wait returns once claude reports a status that is not "working".
		// Right after the dialog it can return with no status at all, so
		// get is what decides.
		ctx, cancel := context.WithTimeout(d.ctx, hcCallTimeout)
		werr := d.hc.call(ctx, "terminal.wait", hcParams{
			"terminal": d.terminal, "timeout": positiveSeconds(min(time.Until(deadline), 10*time.Second))}, nil)
		cancel()
		t, err := d.hc.get(d.ctx, d.terminal)
		if err != nil {
			return fmt.Errorf("waiting for claude to start: %w", err)
		}
		if t.State == hcStateFinished {
			return fmt.Errorf("claude exited during startup (%s)%s", exitDetail(t), d.screenTail())
		}
		switch t.word() {
		case "idle", "done":
			return nil
		case "error":
			return fmt.Errorf("claude reports an error at startup (%s)%s", t.Status.describe(), d.screenTail())
		case "blocked":
			if t.Status.Kind == nil || *t.Status.Kind != "permission" || !strings.Contains(t.Status.Msg, "trust") {
				return fmt.Errorf("claude is blocked at startup (%s)%s", t.Status.describe(), d.screenTail())
			}
			if err := d.answerTrust(); err != nil {
				return fmt.Errorf("answer claude's trust dialog: %w", err)
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("claude was not ready within %s (status %q: %s, last wait error: %v)%s",
				d.timing.start, t.word(), t.Status.describe(), werr, d.screenTail())
		}
		if !d.sleep(d.timing.pause) {
			return fmt.Errorf("shutting down")
		}
	}
}

// answerTrust presses one key in the trust dialog: enter when the screen
// shows "Yes" selected, else down to get there. The default answer is "No,
// exit", and claude drops keys that arrive as the dialog appears (seen with
// both keys of a "down enter" sent at once), so enter is never pressed blind.
func (d *herdrDriver) answerTrust() error {
	if !d.sleep(2 * d.timing.pause) {
		return fmt.Errorf("shutting down")
	}
	ctx, cancel := context.WithTimeout(d.ctx, hcCallTimeout)
	defer cancel()
	var screen hcReadResult
	if err := d.hc.call(ctx, "terminal.read", hcParams{"terminal": d.terminal}, &screen); err != nil {
		return err
	}
	key := "down"
	for _, line := range strings.Split(screen.Text, "\n") {
		if strings.Contains(line, "❯") && strings.Contains(line, "Yes") {
			key = "enter"
		}
	}
	return d.hc.call(ctx, "terminal.keys", hcParams{"terminal": d.terminal, "keys": []string{key}}, nil)
}

// screenTail is the end of the terminal's screen, for an error message. Only
// meaningful once claude is no longer working.
func (d *herdrDriver) screenTail() string {
	ctx, cancel := context.WithTimeout(d.ctx, 10*time.Second)
	defer cancel()
	var read hcReadResult
	if err := d.hc.call(ctx, "terminal.read", hcParams{"terminal": d.terminal, "lines": 40}, &read); err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(read.Text), "\n")
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	if text := strings.TrimSpace(strings.Join(lines, "\n")); text != "" {
		return "; last screen:\n" + text
	}
	return ""
}

func exitDetail(t *hcTerminal) string {
	var parts []string
	if t.Reason != nil {
		parts = append(parts, "reason "+*t.Reason)
	}
	if t.ExitCode != nil {
		parts = append(parts, fmt.Sprintf("exit code %d", *t.ExitCode))
	}
	if t.Signal != nil {
		parts = append(parts, fmt.Sprintf("signal %d", *t.Signal))
	}
	if len(parts) == 0 {
		return t.State
	}
	return strings.Join(parts, ", ")
}
