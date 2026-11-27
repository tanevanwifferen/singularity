package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
	"gitlab.com/tanevanwifferen1/singularity/internal/client"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// queueWaitOutcome is what a poll of the queue's tallies concluded.
type queueWaitOutcome string

const (
	// queueWaitPending means the queue can still make progress on its own.
	queueWaitPending queueWaitOutcome = "pending"
	// queueWaitAnswerNeeded means a task stopped to ask the operator a
	// question. That is actionable, not a failure, so the wait returns
	// early and successfully — the caller is expected to answer it.
	queueWaitAnswerNeeded queueWaitOutcome = "waiting_human"
	// queueWaitDone means the queue drained and every task is done.
	queueWaitDone queueWaitOutcome = "done"
	// queueWaitFailed means the queue drained but something failed, was
	// cancelled, or was skipped because a dependency failed.
	queueWaitFailed queueWaitOutcome = "failed"
	// queueWaitTimedOut means --timeout elapsed first.
	queueWaitTimedOut queueWaitOutcome = "timeout"
)

// exitCode is the process exit status for the outcome. Only an actual
// failure or a timeout is an error; a queue waiting for an answer exits 0
// because the operator can act on it.
func (o queueWaitOutcome) exitCode() int {
	switch o {
	case queueWaitFailed, queueWaitTimedOut:
		return 1
	}
	return 0
}

// decideQueueWait maps a queue's tallies onto the wait outcome. Pure so the
// exit-code contract is testable without a daemon.
func decideQueueWait(info api.QueueInfo, timedOut bool) queueWaitOutcome {
	// A waiting_human task is reported even on the timeout tick: the
	// operator needs to know a question is outstanding, and the answer is
	// what unblocks the queue either way.
	if info.Waiting > 0 {
		return queueWaitAnswerNeeded
	}
	if timedOut {
		return queueWaitTimedOut
	}
	if !info.Drained() {
		return queueWaitPending
	}
	if info.Failed+info.Cancelled+info.Skipped > 0 {
		return queueWaitFailed
	}
	return queueWaitDone
}

// aggregateQueueInfo sums every queue's tallies into one synthetic Info, so
// a bare `queue wait` (no --queue) waits for the whole daemon with the same
// decision logic. The ID is left empty: the aggregate is not a queue.
func aggregateQueueInfo(infos []api.QueueInfo) api.QueueInfo {
	var out api.QueueInfo
	for _, i := range infos {
		out.Total += i.Total
		out.Blocked += i.Blocked
		out.Ready += i.Ready
		out.Running += i.Running
		out.Waiting += i.Waiting
		out.Done += i.Done
		out.Failed += i.Failed
		out.Cancelled += i.Cancelled
		out.Skipped += i.Skipped
		out.Paused = out.Paused || i.Paused
	}
	return out
}

// queueWaitUsage is the --help preamble. Hoisted out of fs.Usage so the
// exit-code contract it advertises can be asserted directly against
// queueWaitOutcome.exitCode.
const queueWaitUsage = `Usage: singl queue wait [--queue <id>] [--timeout SECS] [--interval SECS]
       singl queue wait --id <task-id> [--timeout SECS] [--interval SECS]

With --id it waits for that one task instead, and the exit code is 0 only when
the task is done: a failed, cancelled or skipped task, a task that is
waiting_human (returned early) and an expired --timeout all exit 1.

Without --id it blocks until the queue drains, polling the daemon (no
streaming). Returns early when a task is waiting_human: its agent asked a
question and nothing moves until it is answered (singl questions list / answer).

Exit codes without --id:
  0  the queue drained and every task is done
  0  a task is waiting_human; the output names it and its question
  1  the queue drained but at least one task failed or was cancelled
  1  --timeout expired

Flags:
`

func runQueueWait(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("queue-wait", flag.ContinueOnError)
	queueID := fs.String("queue", "", "queue to wait for (default: every queue)")
	taskID := fs.String("id", "", "wait for this one task instead of a queue (not with --queue)")
	timeout := fs.Int("timeout", 0, "give up after N seconds, exit 1 (0 = wait forever)")
	interval := fs.Int("interval", 5, "poll interval in seconds")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, queueWaitUsage)
		fs.PrintDefaults()
	}
	if code, done := parseArgs(fs, args); done {
		return code
	}
	if code := validateWaitFlags(*timeout, *interval); code != 0 {
		return code
	}
	// Asked by "was --id typed", not by its value: an empty --id "$TASK"
	// must not silently turn into a wait for every queue.
	byTask := slices.Contains(typedFlagsOtherThan(fs), "id")
	if byTask && (*taskID == "" || *queueID != "") {
		fmt.Fprintln(os.Stderr, "error: --id needs a task ID and cannot be combined with --queue")
		return 2
	}
	c, err := newClient()
	if err != nil {
		return die(err)
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	start := time.Now()
	every, limit := time.Duration(*interval)*time.Second, time.Duration(*timeout)*time.Second
	if byTask {
		return pollUntilSettled(ctx, every, limit, func(timedOut bool) (int, bool) {
			task, err := pollTask(ctx, c, *taskID)
			if err != nil {
				return die(err), true
			}
			outcome := decideTaskWait(*task, timedOut)
			if outcome == queueWaitPending {
				return 0, false
			}
			return reportTaskWait(*task, outcome, time.Since(start)), true
		})
	}
	return pollUntilSettled(ctx, every, limit, func(timedOut bool) (int, bool) {
		info, err := pollQueueInfo(ctx, c, *queueID)
		if err != nil {
			return die(err), true
		}
		outcome := decideQueueWait(*info, timedOut)
		if outcome == queueWaitPending {
			return 0, false
		}
		return reportQueueWait(ctx, c, *queueID, *info, outcome, time.Since(start)), true
	})
}

// pollUntilSettled calls poll every interval until it reports done, and
// returns its exit code. Once timeout (0 = none) has passed, poll is told so
// and must settle.
func pollUntilSettled(ctx context.Context, interval, timeout time.Duration, poll func(timedOut bool) (code int, done bool)) int {
	var deadline <-chan time.Time
	if timeout > 0 {
		t := time.NewTimer(timeout)
		defer t.Stop()
		deadline = t.C
	}
	timedOut := false
	for {
		if code, done := poll(timedOut); done {
			return code
		}
		select {
		case <-ctx.Done():
			return die(ctx.Err())
		case <-deadline:
			// Re-poll once with the flag set so the report carries the
			// state as of the timeout rather than the previous tick's.
			timedOut = true
		case <-time.After(interval):
		}
	}
}

// pollQueueInfo fetches the tallies to decide on: one queue's, or the sum
// across every queue when no --queue was given.
func pollQueueInfo(ctx context.Context, c *client.Client, queueID string) (*api.QueueInfo, error) {
	tctx, cancel := withTimeout(ctx)
	defer cancel()
	if queueID != "" {
		return c.QueueInfo(tctx, queueID)
	}
	infos, err := c.QueueQueues(tctx)
	if err != nil {
		return nil, err
	}
	agg := aggregateQueueInfo(infos)
	return &agg, nil
}

// reportQueueWait renders the settled wait. The notable tasks (the ones
// asking a question, or the ones that failed) are fetched only now, so the
// poll loop itself stays a single cheap call per tick.
func reportQueueWait(ctx context.Context, c *client.Client, queueID string, info api.QueueInfo, outcome queueWaitOutcome, waited time.Duration) int {
	var notable []api.Task
	switch outcome {
	case queueWaitAnswerNeeded:
		notable = fetchQueueTasks(ctx, c, queueID, service.TaskWaitingHuman)
	case queueWaitFailed:
		notable = fetchQueueTasks(ctx, c, queueID, service.TaskFailed, service.TaskCancelled, service.TaskSkipped)
	}
	waitedSecs := waited.Round(time.Millisecond).Seconds()
	if globals.json {
		printJSON(map[string]any{
			"queue_id":    queueID,
			"outcome":     string(outcome),
			"info":        info,
			"tasks":       notable,
			"waited_secs": waitedSecs,
			"timed_out":   outcome == queueWaitTimedOut,
		})
	} else {
		renderMarkdown(fmtQueueWait(queueID, info, outcome, notable, waited))
	}
	switch outcome {
	case queueWaitTimedOut:
		fmt.Fprintf(os.Stderr, "error: timed out after %s waiting for the queue to drain (%d blocked, %d ready, %d running)\n",
			fmtWaitDur(waited), info.Blocked, info.Ready, info.Running)
	case queueWaitFailed:
		fmt.Fprintf(os.Stderr, "error: queue drained with %d failed, %d cancelled, %d skipped task(s)\n",
			info.Failed, info.Cancelled, info.Skipped)
	}
	return outcome.exitCode()
}

// fetchQueueTasks lists the tasks in the given states, best-effort: the
// wait's own verdict is already decided, so a listing error must not turn a
// successful drain into a failure. It only costs the detail lines.
func fetchQueueTasks(ctx context.Context, c *client.Client, queueID string, states ...api.TaskState) []api.Task {
	tctx, cancel := withTimeout(ctx)
	defer cancel()
	tasks, err := c.QueueList(tctx, queueID, states)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not list tasks: %v\n", err)
		return nil
	}
	return tasks
}

func fmtQueueWait(queueID string, info api.QueueInfo, outcome queueWaitOutcome, notable []api.Task, waited time.Duration) string {
	label := queueID
	if label == "" {
		label = "all queues"
	}
	md := fmt.Sprintf("## Queue `%s`: %s after %s\n\n", label, outcome, fmtWaitDur(waited))
	md += fmt.Sprintf("%d/%d done — %d failed, %d cancelled, %d skipped, %d waiting, %d running, %d ready, %d blocked  \n",
		info.Done, info.Total, info.Failed, info.Cancelled, info.Skipped,
		info.Waiting, info.Running, info.Ready, info.Blocked)
	switch outcome {
	case queueWaitAnswerNeeded:
		md += "\nA task is waiting for you. Answer it to let the queue continue:\n\n"
		for _, t := range notable {
			md += fmt.Sprintf("- `%s` %s\n  question: %s\n  `singl queue answer --id %s --message \"...\"`\n",
				t.ID, taskLabel(t), t.Question, t.ID)
		}
		md += "\n`queue answer` gives every open question of the task the same answer; " +
			"`singl questions list` shows them one by one.\n"
	case queueWaitFailed:
		md += "\nDid not finish:\n\n"
		for _, t := range notable {
			md += fmt.Sprintf("- `%s` [%s] %s", t.ID, t.State, taskLabel(t))
			if t.Error != "" {
				md += " — " + t.Error
			}
			md += "\n"
		}
	}
	return md
}
