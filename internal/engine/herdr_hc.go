package engine

// The herdr backend talks to herdr core ("hc") through its structured API
// only: `hc connect` speaks JSON-RPC 2.0, one object per line on
// stdin/stdout (`hc schema` describes it). The CLI's own --json output is a
// different, compacted shape and is never parsed here.
//
// One `hc connect` process serves exactly one request. A connection answers
// its requests in order, so a pending terminal.wait on a shared connection
// would hold back a mid-turn terminal.send.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/config"
)

// hcProtocolGeneration is the protocol generation this client speaks.
const hcProtocolGeneration = 1

// hcCallTimeout bounds a call that does not wait for a program.
const hcCallTimeout = 30 * time.Second

// The error kinds (error.data.kind) this package acts on.
const (
	hcKindNotFound       = "not_found"
	hcKindNameTaken      = "name_taken"
	hcKindLive           = "live"
	hcKindFinished       = "finished"
	hcKindBlocked        = "blocked"
	hcKindStatusMismatch = "status_mismatch"
	hcKindUnavailable    = "unavailable"
	hcKindGeneration     = "unsupported_generation"
)

// hcError is an error hc itself reported.
type hcError struct {
	Kind    string
	Message string
	Hint    string
}

func (e *hcError) Error() string {
	msg := fmt.Sprintf("hc %s: %s", e.Kind, e.Message)
	if e.Hint != "" {
		msg += " (" + e.Hint + ")"
	}
	return msg
}

// hcKind returns the hc error kind of err, or "" when hc reported none.
func hcKind(err error) string {
	var he *hcError
	if errors.As(err, &he) {
		return he.Kind
	}
	return ""
}

type hcStatus struct {
	State string  `json:"state"` // idle, working, done, blocked or error
	Kind  *string `json:"kind"`  // blocked only: permission, question or auth
	Msg   string  `json:"msg"`
}

// describe renders a status as "permission: trust this folder".
func (s *hcStatus) describe() string {
	if s == nil {
		return "no detail"
	}
	var parts []string
	if s.Kind != nil && *s.Kind != "" {
		parts = append(parts, *s.Kind)
	}
	if s.Msg != "" {
		parts = append(parts, s.Msg)
	}
	if len(parts) == 0 {
		return "no detail"
	}
	return strings.Join(parts, ": ")
}

// hcTerminal holds the fields of hc's Terminal (and RunResult) used here.
type hcTerminal struct {
	Address  string            `json:"address"`
	State    string            `json:"state"` // live, finished, ...
	Status   *hcStatus         `json:"status"`
	Turn     uint64            `json:"turn"`
	ExitCode *int              `json:"exit_code"`
	Signal   *int              `json:"signal"`
	Reason   *string           `json:"reason"`
	Labels   map[string]string `json:"labels"`
}

const hcStateFinished = "finished"

// word is the program's status word, "" when it has reported none.
func (t *hcTerminal) word() string {
	if t.Status == nil {
		return ""
	}
	return t.Status.State
}

type hcWaitResult struct {
	Ended bool `json:"ended"` // false: a check-in, still running
	// Reason is status, exit, output, timeout, not_started or message.
	Reason   string  `json:"reason"`
	Status   *string `json:"status"`
	Turn     uint64  `json:"turn"`
	ExitCode *int    `json:"exit_code"`
}

type hcSendResult struct {
	Started *bool         `json:"started"`
	Turn    uint64        `json:"turn"` // the turn when the text went in
	Wait    *hcWaitResult `json:"wait"`
}

type hcRunParams struct {
	Argv     []string          `json:"argv"`
	Cwd      string            `json:"cwd"`
	Name     string            `json:"name,omitempty"`
	Labels   map[string]string `json:"labels"`
	Env      map[string]string `json:"env"`
	NoParent bool              `json:"no_parent"`
	NoNotify bool              `json:"no_notify"`
	// On runs the terminal on another machine. Unused so far: it is where a
	// later --machine option plugs in.
	On string `json:"on,omitempty"`
}

type hcSendParams struct {
	Terminal string  `json:"terminal"`
	Text     string  `json:"text"`
	Wait     bool    `json:"wait,omitempty"`
	Timeout  float64 `json:"timeout,omitempty"`
	// If types the text only when the status is exactly this.
	If string `json:"if,omitempty"`
}

type hcTargetParams struct {
	Terminal string   `json:"terminal"`
	Timeout  float64  `json:"timeout,omitempty"`
	Keys     []string `json:"keys,omitempty"`
	Lines    int      `json:"lines,omitempty"`
}

type hcListParams struct {
	Labels map[string]string `json:"labels"`
	All    bool              `json:"all"`
}

type hcListResult struct {
	Terminals []hcTerminal `json:"terminals"`
}

type hcInterruptResult struct {
	Outcome string `json:"outcome"` // stopped, exited, still_working or unknown
}

type hcReadResult struct {
	Text string `json:"text"`
}

// hcClient calls the hc API through one binary.
type hcClient struct{ bin string }

// call sends one request and decodes its result into result (nil: ignored).
// An error hc reported is an *hcError; any other error means no usable reply
// arrived, so the request may or may not have taken effect.
func (c hcClient) call(ctx context.Context, method string, params, result any) error {
	req, err := json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Method  string `json:"method"`
		Params  any    `json:"params"`
	}{"2.0", 1, method, params})
	if err != nil {
		return fmt.Errorf("hc %s: encode request: %w", method, err)
	}

	cmd := exec.CommandContext(ctx, c.bin, "connect")
	cmd.Env = hcEnv(os.Environ())
	cmd.WaitDelay = time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("hc %s: %w", method, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("hc %s: %w", method, err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("hc %s: start %s: %w", method, c.bin, err)
	}

	// A write error (hc gave up before reading) is not the interesting one:
	// what hc says on stderr is, so carry on to the reply.
	_, werr := stdin.Write(append(req, '\n'))
	// ReadBytes, not a Scanner: a reply has no size limit.
	line, _ := bufio.NewReader(stdout).ReadBytes('\n')
	_ = stdin.Close()
	waitErr := cmd.Wait()

	var reply struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
			Data    struct {
				Kind string `json:"kind"`
				Hint string `json:"hint"`
			} `json:"data"`
		} `json:"error"`
	}
	if jerr := json.Unmarshal(line, &reply); jerr != nil || (reply.Result == nil && reply.Error == nil) {
		if ctx.Err() != nil {
			return fmt.Errorf("hc %s: %w", method, ctx.Err())
		}
		return hcNoReply(method, line, stderr.Bytes(), errors.Join(werr, waitErr))
	}
	if reply.Error != nil {
		return &hcError{Kind: reply.Error.Data.Kind, Message: reply.Error.Message, Hint: reply.Error.Data.Hint}
	}
	if result == nil {
		return nil
	}
	if err := json.Unmarshal(reply.Result, result); err != nil {
		return fmt.Errorf("hc %s: unexpected result %s: %w", method, reply.Result, err)
	}
	return nil
}

// hcNoReply explains a connection that ended without a reply. When hc cannot
// start or reach its core it says why on stderr, as {"error":{kind,...}} and
// exit status 5. A core that dies mid-call leaves both streams empty.
func hcNoReply(method string, stdout, stderr []byte, cause error) error {
	var cli struct {
		Error *struct {
			Kind    string `json:"kind"`
			Message string `json:"message"`
			Hint    string `json:"hint"`
		} `json:"error"`
	}
	if json.Unmarshal(bytes.TrimSpace(stderr), &cli) == nil && cli.Error != nil {
		return &hcError{Kind: cli.Error.Kind, Message: cli.Error.Message, Hint: cli.Error.Hint}
	}
	detail := strings.TrimSpace(string(stderr) + " " + string(stdout))
	if detail == "" {
		detail = "the connection closed without a reply"
	}
	if cause != nil {
		return fmt.Errorf("hc %s: %s (%w)", method, detail, cause)
	}
	return fmt.Errorf("hc %s: %s", method, detail)
}

// hello checks that the core answers and speaks our protocol generation.
func (c hcClient) hello(ctx context.Context) error {
	err := c.call(ctx, "hello", map[string]int{"generation": hcProtocolGeneration}, nil)
	switch {
	case err == nil:
		return nil
	case hcKind(err) == hcKindGeneration:
		return fmt.Errorf("herdr core at %s does not speak protocol generation %d, which singularity needs "+
			"(%v): run `%s update`", c.bin, hcProtocolGeneration, err, c.bin)
	default:
		return fmt.Errorf("herdr core server is not reachable via %s (%v): start it with `%s server start`",
			c.bin, err, c.bin)
	}
}

func (c hcClient) get(ctx context.Context, terminal string) (*hcTerminal, error) {
	ctx, cancel := context.WithTimeout(ctx, hcCallTimeout)
	defer cancel()
	var t hcTerminal
	if err := c.call(ctx, "terminal.get", hcTargetParams{Terminal: terminal}, &t); err != nil {
		return nil, err
	}
	return &t, nil
}

// herdrChildEnvVars are the variables claude sets for its own children. A
// claude that inherits them takes itself for a nested session and turns
// transcript saving off, and the transcript is where this backend's output
// comes from.
var herdrChildEnvVars = []string{
	"CLAUDECODE",
	"CLAUDE_CODE_CHILD_SESSION",
	"CLAUDE_CODE_ENTRYPOINT",
	"CLAUDE_CODE_SESSION_ID",
	"CLAUDE_PID",
}

// hcEnv is the environment of every `hc connect`. hc starts its core on first
// use, and that core keeps the caller's whole environment for every later
// terminal, the owner's included: so claude's child-session variables are
// dropped. HC_TERMINAL_ID and HC_SCOPE go too, so that a daemon started
// inside an hc terminal is not taken for the caller or parent.
func hcEnv(environ []string) []string {
	drop := map[string]bool{"HC_TERMINAL_ID": true, "HC_SCOPE": true}
	for _, k := range herdrChildEnvVars {
		drop[k] = true
	}
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		if key, _, _ := strings.Cut(kv, "="); !drop[key] {
			out = append(out, kv)
		}
	}
	return out
}

// configuredHCBinary is the ai.herdr_binary override, "" when unset.
func configuredHCBinary() string {
	if cfg, err := config.LoadDefaultConfig(); err == nil && cfg != nil {
		return cfg.AI.HerdrBinary
	}
	return ""
}

// resolveHCBinary finds herdr core: the override (a path or a name on PATH),
// else `hc`, else `herdr-core`. An override that does not resolve is an
// error, never silently replaced.
func resolveHCBinary(override string) (string, error) {
	if override != "" {
		if rest, ok := strings.CutPrefix(override, "~/"); ok {
			if home, err := os.UserHomeDir(); err == nil {
				override = filepath.Join(home, rest)
			}
		}
		p, err := exec.LookPath(override)
		if err != nil {
			return "", fmt.Errorf("herdr core binary %q does not resolve (%v): fix \"ai\": {\"herdr_binary\": …} in %s, "+
				"or remove it to look for hc and herdr-core on PATH", override, err, config.GetConfigPath())
		}
		return filepath.Abs(p)
	}
	for _, name := range []string{"hc", "herdr-core"} {
		if p, err := exec.LookPath(name); err == nil {
			return filepath.Abs(p)
		}
	}
	return "", fmt.Errorf("herdr core is not installed: neither hc nor herdr-core is on PATH (install herdr-core, "+
		"which provides hc, or set \"ai\": {\"herdr_binary\": \"/path/to/hc\"} in %s)", config.GetConfigPath())
}

// resolveClaude returns claude's absolute path. An hc terminal starts with the
// core's PATH, which need not contain the directory claude is installed in.
func resolveClaude() (string, error) {
	p, err := exec.LookPath("claude")
	if err != nil {
		return "", fmt.Errorf("claude is not on the PATH of the singularity daemon (%v): install it, or restart "+
			"the daemon from a shell where `command -v claude` finds it", err)
	}
	return filepath.Abs(p)
}

// herdrPreflight reports whether the herdr backend can start an agent. hc
// starts its core by itself when none runs, so a failure here means it could
// not.
func herdrPreflight() error {
	bin, err := resolveHCBinary(configuredHCBinary())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := (hcClient{bin: bin}).hello(ctx); err != nil {
		return err
	}
	_, err = resolveClaude()
	return err
}
