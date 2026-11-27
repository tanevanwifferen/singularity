package main

// `queue wait --id`: the wait for one task.

import (
	"context"
	"fmt"
	"os"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
	"gitlab.com/tanevanwifferen1/singularity/internal/client"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// decideTaskWait maps one task onto the wait outcome; failed covers cancelled
// and skipped, as in decideQueueWait. A settled task beats the timeout.
func decideTaskWait(t api.Task, timedOut bool) queueWaitOutcome {
	switch t.State {
	case service.TaskDone:
		return queueWaitDone
	case service.TaskFailed, service.TaskCancelled, service.TaskSkipped:
		return queueWaitFailed
	case service.TaskWaitingHuman:
		return queueWaitAnswerNeeded
	}
	if timedOut {
		return queueWaitTimedOut
	}
	return queueWaitPending
}

// taskWaitExitCode is 0 only for a done task, so that `queue wait --id X &&
// ...` runs on finished work only. This differs from the queue form on
// waiting_human.
func taskWaitExitCode(o queueWaitOutcome) int {
	if o == queueWaitDone {
		return 0
	}
	return 1
}

func pollTask(ctx context.Context, c *client.Client, taskID string) (*api.Task, error) {
	tctx, cancel := withTimeout(ctx)
	defer cancel()
	return c.QueueGet(tctx, taskID)
}

func reportTaskWait(t api.Task, outcome queueWaitOutcome, waited time.Duration) int {
	if globals.json {
		printJSON(map[string]any{
			"task_id":     t.ID,
			"outcome":     string(outcome),
			"task":        t,
			"waited_secs": waited.Round(time.Millisecond).Seconds(),
			"timed_out":   outcome == queueWaitTimedOut,
		})
	} else {
		renderMarkdown(fmtTaskWait(t, outcome, waited))
	}
	switch outcome {
	case queueWaitTimedOut:
		fmt.Fprintf(os.Stderr, "error: timed out after %s waiting for task %s (state %s)\n",
			fmtWaitDur(waited), t.ID, t.State)
	case queueWaitFailed:
		fmt.Fprintf(os.Stderr, "error: task %s ended %s\n", t.ID, t.State)
	case queueWaitAnswerNeeded:
		fmt.Fprintf(os.Stderr, "error: task %s is not done: it is waiting for an answer\n", t.ID)
	}
	return taskWaitExitCode(outcome)
}

func fmtTaskWait(t api.Task, outcome queueWaitOutcome, waited time.Duration) string {
	md := fmt.Sprintf("## Task `%s`: %s after %s\n\n%s — state `%s`", t.ID, outcome, fmtWaitDur(waited), taskLabel(t), t.State)
	if t.AgentID != "" {
		md += fmt.Sprintf(", agent `%s`", t.AgentID)
	}
	md += "\n"
	switch outcome {
	case queueWaitAnswerNeeded:
		md += fmt.Sprintf("\nquestion: %s\n\nAnswer it, then wait again: `singl queue answer --id %s --message \"...\"`\n",
			t.Question, t.ID)
	case queueWaitFailed:
		if t.Error != "" {
			md += "\nerror: " + t.Error + "\n"
		}
	}
	return md
}
