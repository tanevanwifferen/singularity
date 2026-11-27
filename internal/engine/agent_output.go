package engine

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// maxAgentErrorBytes caps Agent.Error, which tasks and flows persist.
const maxAgentErrorBytes = 16 * 1024

// streamOutput reads JSONL from the backend subprocess stdout, normalises each
// line via backend.ParseEvent, and dispatches the results. It drains the pipe
// to its end whatever a line holds (see readLines).
func (a *Agent) streamOutput(r io.ReadCloser) {
	err := readLines(r, func(line []byte) {
		if len(line) == 0 {
			return
		}
		events, err := a.backend.ParseEvent(line)
		if err != nil {
			a.appendOutput("error", fmt.Sprintf("parse error: %v", err))
			return
		}
		for _, ev := range events {
			a.handleBackendEvent(ev)
		}
	}, func(size int64) {
		a.appendOutput("error", oversizedEventNote(size))
	})
	// os.ErrClosed is waitForExit closing the pipe: the process is gone.
	if err != nil && !errors.Is(err, os.ErrClosed) {
		a.abortStream(err)
	}
}

// abortStream ends an agent whose stdout can no longer be read. EOF means the
// subprocess is exiting; any other error leaves it running with nobody
// reading: it would block on the full pipe, its result would never be seen
// and the agent would stay AgentRunning until its timeout. So an unfinished
// agent is marked errored and the process is ended. The worktree, if any, is
// kept.
func (a *Agent) abortStream(cause error) {
	msg := fmt.Sprintf("output stream aborted: %v (no further agent events will be read)", cause)

	a.mu.Lock()
	if a.State == AgentRunning || a.State == AgentStarting {
		now := time.Now()
		a.EndedAt = &now
		a.State = AgentError
		a.Error = msg
	}
	var proc *os.Process
	if a.cmd != nil {
		proc = a.cmd.Process
	}
	grace := a.terminationGrace()
	a.mu.Unlock()

	a.appendOutput("error", msg)

	// In the background: waitForExit, which closes done, waits for this
	// reader to return.
	if proc != nil {
		go func() { _ = terminateProcess(proc, a.done, grace) }()
	}
}

// streamStderr reads stderr and appends as error entries
func (a *Agent) streamStderr(r io.ReadCloser) {
	err := readLines(r, func(line []byte) {
		if len(line) > 0 {
			a.appendOutput("error", string(line))
		}
	}, func(size int64) {
		a.appendOutput("error", oversizedEventNote(size))
	})
	if err != nil && !errors.Is(err, os.ErrClosed) {
		a.appendOutput("error", fmt.Sprintf("stderr stream aborted: %v", err))
		// With the read end closed a writer gets an error; it cannot block.
		_ = r.Close()
	}
}

// storeEntry appends entry to the output buffer within the size limits (see
// content.go). Every write to the buffer goes through it.
func (a *Agent) storeEntry(entry OutputEntry) {
	a.outputMu.Lock()
	defer a.outputMu.Unlock()
	limit := min(maxEntryBytes, max(outputBudgetBytes-a.outputBytes, overBudgetEntryBytes))
	entry.Content = capText(entry.Content, limit)
	a.outputBytes += len(entry.Content)
	a.output = append(a.output, entry)
}

// getOutput returns output entries from the given offset.
func (a *Agent) getOutput(offset int) []OutputEntry {
	a.outputMu.Lock()
	defer a.outputMu.Unlock()

	if offset >= len(a.output) {
		return nil
	}
	if offset < 0 {
		offset = 0
	}

	result := make([]OutputEntry, len(a.output)-offset)
	copy(result, a.output[offset:])
	return result
}

// getFullOutput returns all text content joined as a single string.
func (a *Agent) getFullOutput() string {
	a.outputMu.Lock()
	defer a.outputMu.Unlock()

	var parts []string
	for _, entry := range a.output {
		if entry.Source == "text" || entry.Source == "tool_use" || entry.Source == "tool_result" {
			parts = append(parts, entry.Content)
		}
	}
	return strings.Join(parts, "\n")
}

// appendOutput appends an output entry (thread-safe).
// Output is suppressed after the agent has been killed.
func (a *Agent) appendOutput(source, content string) {
	a.mu.Lock()
	killed := a.State == AgentKilled
	a.mu.Unlock()
	if killed {
		return
	}

	a.storeEntry(OutputEntry{
		Timestamp: time.Now(),
		Source:    source,
		Content:   content,
	})

	if a.notify != nil {
		a.notify()
	}
}

// appendOutputLocked appends output when mu is already held (uses outputMu only).
func (a *Agent) appendOutputLocked(source, content string) {
	a.storeEntry(OutputEntry{
		Timestamp: time.Now(),
		Source:    source,
		Content:   content,
	})

	if a.notify != nil {
		a.notify()
	}
}

// GetConversationHistory returns the agent's conversation formatted as a transcript
// suitable for injecting into a new agent's prompt to resume the conversation.
func (a *Agent) GetConversationHistory() string {
	a.outputMu.Lock()
	defer a.outputMu.Unlock()

	var parts []string
	for _, entry := range a.output {
		switch entry.Source {
		case "text":
			parts = append(parts, entry.Content)
		case "tool_use":
			parts = append(parts, fmt.Sprintf("[Tool: %s] %s", entry.ToolName, entry.Content))
		case "tool_result":
			if entry.Content != "" {
				prefix := "[Tool Result]"
				if entry.IsError {
					prefix = "[Tool Error]"
				}
				parts = append(parts, fmt.Sprintf("%s %s", prefix, entry.Content))
			}
		case "user_input":
			parts = append(parts, fmt.Sprintf("[User Message] %s", entry.Content))
		case "error":
			parts = append(parts, fmt.Sprintf("[Error] %s", entry.Content))
		}
	}
	return strings.Join(parts, "\n")
}
