package engine

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// herdrBackend drives an interactive claude in a herdr core (`hc`) terminal,
// because `claude --print` is refused on Claude Max auth. claude reports its
// state to hc, so the end of a turn is not guessed from rendered text.
//
// Args invokes `singularity herdr-driver` (herdr_driver.go), which owns the
// terminal, takes output from claude's transcript (herdr_transcript.go) and
// prints the base64 marker lines that ParseEvent reads.
type herdrBackend struct {
	// name is the hc terminal name, derived from the agent ID.
	name string

	// agentID labels the terminal; empty for a backend that never went
	// through StartAgent.
	agentID string

	// labels are further labels for the terminal (see SetLabels).
	labels map[string]string

	// terminalEnv is handed to the terminal (see SetTerminalEnv).
	terminalEnv []string

	// sessionID is claude's --session-id, chosen here so the driver knows
	// which transcript to tail.
	sessionID string

	// launchModel is what Args passed to claude, reported at session init:
	// hc does not confirm it.
	launchModel string

	// warnings queued by Args, flushed by ParseEvent (mirrors piBackend).
	warnMu   sync.Mutex
	warnings []string

	// initOnce guards the one-time BackendSessionInit.
	initOnce sync.Once

	// turnTimeout overrides herdrDefaultTurnTimeout when the agent has its
	// own --timeout (see SetTurnTimeout). Zero means "use the default".
	turnTimeout time.Duration
}

// NewHerdrBackend returns the herdr Backend. It carries per-agent state, so
// StartAgent takes a NewForAgent copy; the random name is for other callers.
func NewHerdrBackend() Backend {
	return &herdrBackend{name: "singl-" + randomHex(6), sessionID: newSessionUUID()}
}

// NewForAgent implements PerAgentBackend.
func (b *herdrBackend) NewForAgent(agentID string) Backend {
	return &herdrBackend{name: herdrAgentName(agentID), agentID: agentID, sessionID: newSessionUUID()}
}

// SetLabels implements LabelledBackend.
func (b *herdrBackend) SetLabels(labels map[string]string) {
	if b.labels == nil {
		b.labels = map[string]string{}
	}
	for k, v := range labels {
		b.labels[k] = v
	}
}

// herdrAgentName derives a valid hc terminal name (1-32 of a-z, 0-9, - and
// _) from an agent ID: anything else is folded to '-' and the result is
// truncated. Agent IDs are unique per daemon (engine.generateID), which is
// what makes the derived name unique among live terminals.
func herdrAgentName(agentID string) string {
	var sb strings.Builder
	sb.WriteString("singl-")
	for _, r := range strings.ToLower(agentID) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			sb.WriteRune(r)
		default:
			sb.WriteByte('-')
		}
	}
	name := sb.String()
	if len(name) > 32 {
		// Keep the tail: it holds the ID's unique sequence number, where the
		// head is a constant prefix plus a timestamp shared by every agent
		// started in the same second.
		name = "s" + name[len(name)-31:]
	}
	return name
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand failing is effectively unrecoverable, but a
		// timestamp-derived fallback still keeps session names unique
		// enough not to collide within one daemon process.
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(buf)
}

func (b *herdrBackend) Name() string { return "herdr" }

// Binary is the singularity binary, re-invoked as the herdr driver: self,
// else a sibling, else PATH.
func (b *herdrBackend) Binary() string { return SingularityBinary() }

// MCPArgs implements MCPBackend. The args land after the driver's `--`, so
// they go to claude.
func (b *herdrBackend) MCPArgs(configPath string) []string {
	return claudeMCPArgs(configPath)
}

// BlockedInput implements BlockAwareBackend: the driver must not let its turn
// limit run out on an agent that is waiting for the operator.
func (b *herdrBackend) BlockedInput(blocked bool) []byte {
	if blocked {
		return []byte(herdrBlockedPrefix + "1\n")
	}
	return []byte(herdrBlockedPrefix + "0\n")
}

// herdrTerminationGrace is how long Agent.kill waits after SIGTERM for the
// driver to remove its terminal.
const herdrTerminationGrace = 10 * time.Second

// TerminationGrace implements GracefulBackend. The hc server owns the
// terminal, so a driver killed without cleanup leaves claude running.
func (b *herdrBackend) TerminationGrace() time.Duration { return herdrTerminationGrace }

// Preflight fails when hc, its server or claude is missing, naming the fix.
// The daemon reports this at startup (internal/daemon/cmd.go).
func (b *herdrBackend) Preflight() error { return herdrPreflight() }

// Args builds the driver invocation. claude's flags follow `--` and reach hc
// as argv entries: no shell, so no quoting.
func (b *herdrBackend) Args(model, effort string, maxTurns int, allowedTools []string) []string {
	b.clearWarnings()

	b.launchModel = Models().ResolveModel("claude", model)

	labels := map[string]string{}
	for k, v := range b.labels {
		labels[k] = v
	}
	if b.agentID != "" {
		labels[herdrLabelAgent] = b.agentID
	}

	claudeArgs := []string{"--permission-mode", "bypassPermissions", "--session-id", b.sessionID}
	if b.launchModel != "" {
		claudeArgs = append(claudeArgs, "--model", b.launchModel)
	}
	if effort != "" {
		claudeArgs = append(claudeArgs, "--effort", effort)
	}
	for _, tool := range allowedTools {
		claudeArgs = append(claudeArgs, "--allowedTools", tool)
	}

	// claude's interactive mode has no turn cap of its own (--max-turns is a
	// print-mode-only flag), same limitation piBackend reports.
	if maxTurns > 0 {
		b.warn(fmt.Sprintf("max_turns=%d is not supported by the herdr backend (claude has no turn "+
			"limit in interactive mode); use a timeout to bound it", maxTurns))
	}

	return herdrDriverArgs(b.name, b.sessionID, b.turnTimeout, labels, b.terminalEnv, claudeArgs)
}

// herdrDriverArgs is the argv of `singularity herdr-driver`.
func herdrDriverArgs(name, sessionID string, turn time.Duration, labels map[string]string,
	terminalEnv, claudeArgs []string) []string {
	if turn <= 0 {
		turn = herdrDefaultTurnTimeout
	}
	args := []string{
		"herdr-driver",
		"--name", name,
		"--turn-timeout-ms", strconv.FormatInt(turn.Milliseconds(), 10),
		"--session-id", sessionID,
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "--label", k+"="+labels[k])
	}
	for _, kv := range terminalEnv {
		args = append(args, "--env", kv)
	}
	return append(append(args, "--"), claudeArgs...)
}

// Env returns the driver subprocess's own environment. claude does not
// inherit it: an hc terminal gets the hc core's environment plus the
// overrides the driver passes (herdrTerminalEnv).
func (b *herdrBackend) Env() []string {
	return os.Environ()
}

// SetTerminalEnv implements TerminalEnvBackend. The variables travel to the
// driver as --env flags and from there into terminal.run's env.
func (b *herdrBackend) SetTerminalEnv(env []string) {
	b.terminalEnv = append([]string(nil), env...)
}

// SetTurnTimeout implements TimeoutAwareBackend: the driver's per-turn limit
// follows the agent's own --timeout instead of the 30-minute default. When it
// passes, the driver interrupts claude and fails the turn.
func (b *herdrBackend) SetTurnTimeout(d time.Duration) {
	if d > 0 {
		b.turnTimeout = d
	}
}

// PostStartCommands is a no-op: effort and tools are launch flags (see Args).
func (b *herdrBackend) PostStartCommands(_ string) [][]byte { return nil }

// InitialInput and FollowUpInput write to the driver's stdin. The driver
// knows itself whether a turn runs, so isStreaming is ignored.
func (b *herdrBackend) InitialInput(task, _ string) ([]byte, error) { return herdrTaskLine(task), nil }

func (b *herdrBackend) FollowUpInput(message, _ string, _ bool) ([]byte, error) {
	return herdrTaskLine(message), nil
}

// herdrTaskLine base64-encodes text so it survives the driver's line-oriented
// stdin untouched — task/message text can contain newlines or anything else
// that would otherwise have to be escaped.
func herdrTaskLine(text string) []byte {
	encoded := base64.StdEncoding.EncodeToString([]byte(text))
	return []byte(herdrTaskPrefix + encoded + "\n")
}

// warn queues an option warning for the next ParseEvent call (mirrors piBackend.warn).
func (b *herdrBackend) warn(msg string) {
	b.warnMu.Lock()
	b.warnings = append(b.warnings, msg)
	b.warnMu.Unlock()
}

func (b *herdrBackend) clearWarnings() {
	b.warnMu.Lock()
	b.warnings = nil
	b.warnMu.Unlock()
}

func (b *herdrBackend) takeWarnings() []string {
	b.warnMu.Lock()
	warnings := b.warnings
	b.warnings = nil
	b.warnMu.Unlock()
	return warnings
}

// OneShotCommand uses a throwaway hc terminal (herdr_oneshot.go). `hc exec`
// has no terminal, which for claude means print mode.
func (b *herdrBackend) OneShotCommand(prompt string) (string, []string) {
	return b.Binary(), []string{"herdr-oneshot", prompt}
}

// ParseEvent parses one marker line from the driver; other lines are ignored.
func (b *herdrBackend) ParseEvent(line []byte) ([]*BackendEvent, error) {
	events := b.parseLine(string(line))
	warnings := b.takeWarnings()
	if len(warnings) == 0 {
		return events, nil
	}
	out := make([]*BackendEvent, 0, len(warnings)+len(events))
	for _, msg := range warnings {
		out = append(out, &BackendEvent{Kind: BackendError, Content: msg})
	}
	return append(out, events...), nil
}

func (b *herdrBackend) parseLine(line string) []*BackendEvent {
	switch {
	case strings.HasPrefix(line, herdrMarkerInit):
		terminal, err := decodeHerdrPayload(line, herdrMarkerInit)
		if err != nil {
			return []*BackendEvent{{Kind: BackendError, Content: fmt.Sprintf("herdr driver: bad init encoding: %v", err)}}
		}
		return b.sessionInitEvents(terminal)

	case strings.HasPrefix(line, herdrMarkerState):
		decoded, err := decodeHerdrPayload(line, herdrMarkerState)
		if err != nil {
			return []*BackendEvent{{Kind: BackendError, Content: fmt.Sprintf("herdr driver: bad state encoding: %v", err)}}
		}
		return []*BackendEvent{resultEventFromState(decoded)}

	case strings.HasPrefix(line, herdrMarkerJSONL):
		decoded, err := decodeHerdrPayload(line, herdrMarkerJSONL)
		if err != nil {
			return []*BackendEvent{{Kind: BackendError, Content: fmt.Sprintf("herdr driver: bad transcript encoding: %v", err)}}
		}
		return herdrTranscriptEvents(decoded)

	case strings.HasPrefix(line, herdrMarkerErr):
		decoded, err := decodeHerdrPayload(line, herdrMarkerErr)
		if err != nil {
			return []*BackendEvent{{Kind: BackendError, Content: fmt.Sprintf("herdr driver: bad error encoding: %v", err)}}
		}
		return []*BackendEvent{{Kind: BackendError, Content: decoded}}

	default:
		return []*BackendEvent{{Kind: BackendIgnore}}
	}
}

func decodeHerdrPayload(line, marker string) (string, error) {
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(line, marker))
	if err != nil {
		return "", err
	}
	return string(decoded), nil
}

// resultEventFromState turns the driver's end-of-turn state into a
// BackendResult. Anything but an explicit success is an error.
func resultEventFromState(raw string) *BackendEvent {
	var state herdrTurnState
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		return &BackendEvent{Kind: BackendResult, IsResultError: true,
			Content: fmt.Sprintf("herdr driver: unparseable turn state: %s", raw)}
	}
	if state.OK {
		return &BackendEvent{Kind: BackendResult, Subtype: "success"}
	}
	msg := state.Error
	if msg == "" {
		msg = fmt.Sprintf("herdr driver: the turn failed (claude status %q)", state.Status)
	}
	return &BackendEvent{Kind: BackendResult, IsResultError: true, Content: msg}
}

// sessionInitEvents emits BackendSessionInit once. terminal is the hc
// address, for `hc attach`.
func (b *herdrBackend) sessionInitEvents(terminal string) []*BackendEvent {
	var events []*BackendEvent
	b.initOnce.Do(func() {
		events = append(events, &BackendEvent{
			Kind:      BackendSessionInit,
			Model:     b.launchModel,
			SessionID: b.sessionID,
			Terminal:  terminal,
		})
	})
	return events
}
