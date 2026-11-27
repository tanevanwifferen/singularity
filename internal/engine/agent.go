package engine

import (
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gitlab.com/tanevanwifferen1/singularity/internal/config"
)

// AgentState represents the lifecycle state of an agent
type AgentState int

const (
	AgentIdle AgentState = iota
	AgentRouting
	AgentStarting
	AgentRunning
	AgentComplete
	AgentError
	AgentKilled
	// AgentBlocked is a running agent that asked the operator one or more
	// questions (ask_questions MCP tool, see questions.go) and is waiting
	// for all of them to be answered. It is derived, not stored: Agent.State
	// stays AgentRunning underneath and Snapshot reports blocked while the
	// agent has open questions, so the lifecycle code keeps one notion of
	// "the process is working". Appended last so the ordinals of the
	// existing states do not move.
	AgentBlocked
)

func (s AgentState) String() string {
	switch s {
	case AgentIdle:
		return "idle"
	case AgentRouting:
		return "routing"
	case AgentStarting:
		return "starting"
	case AgentRunning:
		return "running"
	case AgentComplete:
		return "complete"
	case AgentError:
		return "error"
	case AgentKilled:
		return "killed"
	case AgentBlocked:
		return "blocked"
	default:
		return "unknown"
	}
}

// Terminal reports whether the state is a final one: the agent has stopped
// and will not transition again (complete, error, or killed).
func (s AgentState) Terminal() bool {
	return s == AgentComplete || s == AgentError || s == AgentKilled
}

// Active reports whether the state occupies a slot in the engine's agent pool.
// Routing counts: smart routing is on by default and an agent sits there for
// the whole classifier round trip, still holding its slot. Blocked counts
// too: the process is alive in its directory, waiting on the operator. This is the single
// predicate the capacity check and Stats() report from, so the number the daemon
// enforces can never diverge from the number it reports.
func (s AgentState) Active() bool {
	return s == AgentRunning || s == AgentStarting || s == AgentRouting || s == AgentBlocked
}

// Agent wraps a coding-agent subprocess with structured output streaming.
// The concrete protocol (claude stream-json, pi RPC, …) is delegated to Backend.
type Agent struct {
	ID        string     `json:"id"`
	WorkDir   string     `json:"work_dir"`
	Task      string     `json:"task"`
	Summary   string     `json:"summary"` // one-line summary for display in agent list
	State     AgentState `json:"state"`
	CreatedAt time.Time  `json:"created_at"`
	StartedAt *time.Time `json:"started_at,omitempty"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	Error     string     `json:"error,omitempty"`
	ExitCode  int        `json:"exit_code"`

	// Output buffer
	output      []OutputEntry
	outputBytes int // entry text stored so far (storeEntry)
	outputMu    sync.Mutex

	// Process management
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stdinMu  sync.Mutex
	stdout   io.ReadCloser
	stderr   io.ReadCloser
	done     chan struct{}
	doneOnce sync.Once
	mu       sync.Mutex

	// Configuration
	backend       Backend
	model         string
	effort        string
	allowedTools  []string
	maxTurns      int
	contextFiles  []string
	extraEnv      []string // see AgentOptions.ExtraEnv
	promptLogNote string   // logged instead of the full task (see AgentOptions.PromptLogNote)

	// Cost tracking (populated from BackendResult event)
	TotalCostUSD float64 `json:"total_cost_usd,omitempty"`

	// Smart routing result (nil if not routed)
	RouteResult *ClassificationResult `json:"route_result,omitempty"`

	// sessionID assigned by the backend (used by claude follow-up envelopes)
	sessionID string

	// Worktree isolation fields
	useWorktree    bool
	worktreePath   string
	worktreeBranch string
	sourceRepoPath string
	sourceBranch   string
	MergeResult    string `json:"merge_result,omitempty"`

	// Sound notification config (copied from Engine at start time)
	soundCfg config.SoundConfig

	// notify is called after output or state changes to signal the engine's observer.
	notify func()

	// summaryOnce guards the one-shot title call so an agent can never be
	// summarised twice (once per cheap-model call is a real cost).
	summaryOnce sync.Once

	// Operator questions (questions.go), all guarded by mu. openQuestions is
	// how many of this agent's questions are still unanswered; blockedSince
	// and blockedTotal account the time spent waiting on them, which the
	// agent's timeout does not count against it.
	openQuestions int
	blockedSince  time.Time
	blockedTotal  time.Duration

	// backgroundWork is the background work (tool_use id -> tool name) started
	// in the current turn and not yet looked at again, guarded by mu; see
	// handleResult.
	backgroundWork map[string]string

	// bridge and mcpConfigPath wire the ask_questions MCP server into the
	// subprocess (mcp_config.go). onExit runs once the subprocess is gone.
	bridge        QuestionBridge
	mcpConfigPath string
	onExit        func()
}

// OutputEntry represents a single output chunk from the agent.
// Source is one of: "text", "tool_use", "tool_result", "system", "error", "result", "user_input"
type OutputEntry struct {
	Timestamp time.Time `json:"timestamp"`
	Source    string    `json:"source"`
	Content   string    `json:"content"`

	// Structured fields for tool events
	ToolName string `json:"tool_name,omitempty"`
	ToolID   string `json:"tool_id,omitempty"`
	IsError  bool   `json:"is_error,omitempty"`
}

// newAgent creates a new agent instance
func newAgent(id, workDir, task string, opts AgentOptions, backend Backend) *Agent {
	summary := opts.Summary
	if summary == "" {
		summary = extractSummary(task)
	}
	return &Agent{
		ID:            id,
		WorkDir:       workDir,
		Task:          task,
		Summary:       summary,
		State:         AgentIdle,
		CreatedAt:     time.Now(),
		output:        make([]OutputEntry, 0),
		done:          make(chan struct{}),
		backend:       backend,
		model:         opts.Model,
		effort:        opts.Effort,
		allowedTools:  opts.AllowedTools,
		maxTurns:      opts.MaxTurns,
		contextFiles:  opts.ContextFiles,
		extraEnv:      opts.ExtraEnv,
		promptLogNote: opts.PromptLogNote,
		useWorktree:   opts.UseWorktree,
	}
}

// extractSummary derives a one-line summary from the task prompt.
func extractSummary(task string) string {
	for _, line := range strings.SplitN(task, "\n", 10) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if len(line) > 80 {
			return line[:77] + "..."
		}
		return line
	}
	return task
}

// promptLogLimit caps how much of a prompt is copied into the output stream.
// The full task stays available via the agent's Task field (`agents get`).
const promptLogLimit = 4000

// truncateForLog shortens s to at most max bytes (snapped to a rune boundary),
// appending an explicit marker with the elided size — never a silent cut.
func truncateForLog(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return fmt.Sprintf("%s\n… [%d bytes elided; full task available via agents get]", s[:cut], len(s)-cut)
}

// truncate shortens a string to maxLen, adding "..." if truncated.
func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return s[:maxLen]
	}
	return s[:maxLen-3] + "..."
}
