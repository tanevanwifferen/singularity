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

// herdrBackend drives an interactive `claude` session in a terminal of herdr
// core (`hc`, "terminals that stay alive"), instead of shelling out to
// `claude --print`.
//
// Why this exists: `claude --print` (the mode ClaudeBackend and PiBackend's
// unattended/one-shot paths rely on) is rejected outright on a Claude Max
// subscription — only API/enterprise auth is allowed to use headless print
// mode. The interactive CLI has no such restriction.
//
// Why hc rather than a bare multiplexer: raw terminal output is only bytes, so
// "the turn is done" would be guessed from rendered text. claude reports its
// own state to hc (idle/working/done/blocked/error, and a turn counter), so
// hc's send-and-wait is a real completion signal.
//
// Mechanics: Args returns a `singularity herdr-driver …` invocation
// (Binary/Args are one exec, per the Backend contract). That driver
// (herdr_driver.go, herdr_turn.go) owns one hc terminal and the claude
// session in it, talks to hc through its API (herdr_hc.go), takes text and
// tool events from claude's transcript (herdr_transcript.go), and speaks a
// small base64 marker protocol on stdout that ParseEvent below reads back.
type herdrBackend struct {
	// name is this agent's hc terminal name, unique among live terminals and
	// so derived from the agent ID (see NewForAgent).
	name string

	// agentID labels the terminal; empty for a backend that never went
	// through StartAgent.
	agentID string

	// labels are further labels for the terminal (see SetLabels).
	labels map[string]string

	// sessionID is the claude session id this agent is launched with
	// (`--session-id`), chosen here so the driver knows which transcript
	// file to tail (see herdr_transcript.go) and so the agent record's
	// session id is one a human can `claude --resume`.
	sessionID string

	// launchModel is what Args() resolved and passed to `claude --model`,
	// echoed back as the BackendSessionInit model since nothing hc reports
	// confirms it independently.
	launchModel string

	// warnings queued by Args, flushed by ParseEvent (mirrors piBackend).
	warnMu   sync.Mutex
	warnings []string

	// initOnce guards the one-time BackendSessionInit emission (see
	// sessionInitEvents); it is the only guard needed since the driver
	// prints the __SINGL_INIT__ marker itself exactly once.
	initOnce sync.Once

	// turnTimeout overrides herdrDefaultTurnTimeout when the agent has its
	// own --timeout (see SetTurnTimeout). Zero means "use the default".
	turnTimeout time.Duration
}

// NewHerdrBackend returns a Backend that drives an interactive claude CLI
// session in an hc terminal.
//
// The instance it returns carries per-agent state, so it must not be shared
// between agents — Engine.StartAgent calls NewForAgent on it for exactly that
// reason (see PerAgentBackend in backend.go). The random name here is the
// fallback for a backend that never goes through StartAgent.
func NewHerdrBackend() Backend {
	return &herdrBackend{name: "singl-" + randomHex(6), sessionID: newSessionUUID()}
}

// NewForAgent gives this agent its own herdr backend instance, named after
// the agent ID. Without it, concurrent agents would share one terminal name,
// one claude session id, and one initOnce, so the second agent would never
// report a session init.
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

// herdrTerminationGrace is how long Agent.kill waits, after SIGTERM, for the
// driver to kill and remove its hc terminal before resorting to SIGKILL (see
// TerminationGrace and agent_lifecycle.go). It exceeds the driver's own
// cleanup bound (herdrCleanupTimeout); hc ends claude in about a second.
const herdrTerminationGrace = 10 * time.Second

// TerminationGrace makes Agent.kill signal this backend's process politely
// first. It matters here more than for any other backend: the terminal and
// the claude inside it are owned by the hc *server*, so a driver that dies
// without cleaning up leaves a live unsupervised claude behind — and, for a
// --use-worktree agent, one whose cwd is the worktree kill() is about to
// delete.
func (b *herdrBackend) TerminationGrace() time.Duration { return herdrTerminationGrace }

// Preflight fails when hc, its server or claude is missing, naming the fix.
// The daemon reports this at startup (internal/daemon/cmd.go).
func (b *herdrBackend) Preflight() error { return herdrPreflight() }

// Args builds the driver invocation. claude's own flags go after `--`; the
// driver hands them to hc as argv entries, so no shell is involved anywhere
// on this path and nothing needs quoting, even though model/effort can
// originate from the HTTP API.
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

	return herdrDriverArgs(b.name, b.sessionID, b.turnTimeout, labels, claudeArgs)
}

// herdrDriverArgs is the argv of `singularity herdr-driver`.
func herdrDriverArgs(name, sessionID string, turn time.Duration, labels map[string]string, claudeArgs []string) []string {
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
	return append(append(args, "--"), claudeArgs...)
}

// Env returns the driver subprocess's own environment. claude does not
// inherit it: an hc terminal gets the hc core's environment plus the
// overrides the driver passes (herdrTerminalEnv).
func (b *herdrBackend) Env() []string {
	return os.Environ()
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

// InitialInput and FollowUpInput both just hand text to the driver's stdin.
// isStreaming is ignored: the driver itself knows whether a turn is running,
// and types a follow-up into it if so (herdr_turn.go).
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

// OneShotCommand runs a cheap one-shot prompt in a throwaway hc terminal
// (herdr_oneshot.go), not through `claude --print` and not through pi: print
// mode is refused on the Max-plan auth this backend exists for. `hc exec`
// does not change that, since it runs a program without a terminal, which for
// claude means print mode.
func (b *herdrBackend) OneShotCommand(prompt string) (string, []string) {
	return b.Binary(), []string{"herdr-oneshot", prompt}
}

// ParseEvent parses one line from the driver's stdout: the one-time
// __SINGL_INIT__ marker carrying the terminal address, a __SINGL_STATE__
// marker carrying the base64 JSON that ended a turn, a __SINGL_JSONL__ marker
// carrying one base64 record of claude's session transcript, a __SINGL_ERR__
// marker carrying a driver-level error, or (harmlessly) anything else.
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

// sessionInitEvents emits the one-time BackendSessionInit for this agent.
// terminal is the driver's __SINGL_INIT__ payload: the hc terminal running
// this agent's claude, so a human can find it (`hc attach <terminal>`).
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
