package main

// `feature wait` (plan section 3.5): wait until the run's current flow has
// ended and what that means for its beads is written. `flow wait` cannot do
// this: it returns before the commit step.

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
)

// featureWaitTimedOut is the one outcome the daemon does not name.
const featureWaitTimedOut = "timeout"

const featureWaitUsage = `Usage: singl feature wait --run <id> [--timeout SECS] [--interval SECS]

Blocks until the run's current flow has ended and its outcome is written: the
commit step has settled and the beads are marked. Use it instead of "flow
wait", which returns before the commit.

Exit codes and outcomes:
  0  idle           no live flow; the last one was accepted and its beads are
                    marked. run.state says what is next
  1  flow_failed    the last flow ended rejected, errored or cancelled, or its
                    commit step failed or made no commit
  1  waiting_human  returned early: a step of the flow asked a question
  1  timeout        --timeout expired

Flags:
`

type featureWaitEnvelope struct {
	*api.FeatureProgress
	ResolvedFrom string  `json:"resolved_from"`
	TimedOut     bool    `json:"timed_out"`
	WaitedSecs   float64 `json:"waited_secs"`
}

func runFeatureWait(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("feature-wait", flag.ContinueOnError)
	target := addFeatureTargetFlags(fs, " (optional: refused when the run is not its own)")
	run := fs.String("run", "", "feature run ID, such as fr1 (required)")
	timeout := fs.Int("timeout", 0, "give up after N seconds, exit 1 (0 = wait forever)")
	interval := fs.Int("interval", 5, "poll interval in seconds")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, featureWaitUsage)
		fs.PrintDefaults()
	}
	if code, done := parseArgs(fs, args); done {
		return code
	}
	if *run == "" {
		return usageError("--run is required")
	}
	if code := validateWaitFlags(*timeout, *interval); code != 0 {
		return code
	}
	choice := target.choose()
	c, code := featureSession(ctx, choice)
	if c == nil {
		return code
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	start := time.Now()
	every, limit := time.Duration(*interval)*time.Second, time.Duration(*timeout)*time.Second
	return pollUntilSettled(ctx, every, limit, func(timedOut bool) (int, bool) {
		tctx, cancel := context.WithTimeout(ctx, featureTimeout)
		defer cancel()
		res, err := c.FeatureProgress(tctx, api.FeatureRunRequest{BeadsTarget: choice.target, Run: *run})
		if err != nil {
			return die(err), true
		}
		if res.Outcome == featurerun.WaitPending {
			if !timedOut {
				return 0, false
			}
			res.Outcome = featureWaitTimedOut
		}
		return reportFeatureWait(res, time.Since(start)), true
	})
}

func reportFeatureWait(res *api.FeatureProgress, waited time.Duration) int {
	timedOut := res.Outcome == featureWaitTimedOut
	code := 0
	if globals.json {
		code = printJSON(featureWaitEnvelope{FeatureProgress: res, ResolvedFrom: resolvedFrom, TimedOut: timedOut,
			WaitedSecs: waited.Round(time.Millisecond).Seconds()})
	} else {
		code = renderMarkdown(fmtFeatureWait(res, waited))
	}
	switch res.Outcome {
	case featurerun.WaitIdle:
		return code
	case featureWaitTimedOut:
		fmt.Fprintf(os.Stderr, "error: timed out after %s waiting for feature run %s\n", fmtWaitDur(waited), res.Run.ID)
	case featurerun.WaitWaitingHuman:
		fmt.Fprintf(os.Stderr, "error: the flow of feature run %s is not done: it is waiting for an answer\n", res.Run.ID)
	default:
		fmt.Fprintf(os.Stderr, "error: %s: %s\n", res.Outcome, oneLine(res.Reason))
	}
	return 1
}

func fmtFeatureWait(res *api.FeatureProgress, waited time.Duration) string {
	md := fmt.Sprintf("## Feature run `%s`: %s after %s\n\nRun state: `%s`  \n", res.Run.ID, res.Outcome,
		fmtWaitDur(waited), res.Run.State)
	if f := res.Flow; f != nil {
		md += fmt.Sprintf("Flow: `%s` `%s`, %d round(s), beads %s  \n", f.ID, f.State, f.Rounds,
			strings.Join(f.BeadIDs, ", "))
	} else {
		md += "The run has had no flow.  \n"
	}
	if res.Reason != "" {
		md += "Reason: " + oneLine(res.Reason) + "  \n"
	}
	for _, q := range res.Waiting {
		md += fmt.Sprintf("\nTask `%s` (%s) asks:\n\n%s\n\nAnswer it, then wait again: "+
			"`singl queue answer --id %s --message \"...\"` (one by one: `singl questions list`)\n",
			q.TaskID, q.Title, q.Question, q.TaskID)
	}
	if n := res.Next; n != nil {
		md += fmt.Sprintf("\nReady: %s  \nNeeds decision: %s  \nBlocked by another run: %s  \nFailed: %s  \n",
			idList(n.Ready), idList(n.NeedsDecision), idList(n.BlockedByRun), idList(n.Failed))
	}
	return md
}
