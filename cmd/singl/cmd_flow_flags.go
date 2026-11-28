package main

// The flags of how a flow runs, which `flow start` and `feature flow` share.

import (
	"flag"
	"fmt"
	"os"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
)

type flowRunFlags struct {
	title, reviewPrompt, model, effort, backend *string
	reviewerModel, reviewerEffort               *string
	plannerModel, plannerEffort                 *string
	maxRounds, timeout, maxRetries              *int
	planning                                    *bool
	contextFiles                                pathListFlag
	allowedTools                                idListFlag
	smartRoute                                  func(model, effort string) bool
}

func addFlowRunFlags(fs *flag.FlagSet) *flowRunFlags {
	f := &flowRunFlags{
		reviewPrompt: fs.String("review-prompt", "", "extra instructions for the reviewer"),
		maxRounds:    fs.Int("max-rounds", 0, "give up after N rejected rounds, 1..20 (0 = daemon default of 3)"),
		title:        fs.String("title", "", "short label for the flow"),
		model:        fs.String("model", "", "model override for every step"),
		effort:       fs.String("effort", "", "effort level: low|medium|high"),
		// Shared with `queue add` and `agents spawn` on purpose. A flow's tasks
		// have to route exactly as the same prompt would from either of those,
		// and the precedence lives in one helper so the TaskOptions.RouteEnabled
		// bug — an effort pinned without a word about routing being routed
		// anyway — cannot be reintroduced at a third call site.
		smartRoute: smartRouteFlags(fs),
		timeout:    fs.Int("timeout", 0, "agent timeout in seconds (0 = daemon default)"),
		backend:    fs.String("backend", "", "agent backend: claude, pi or herdr (default: daemon default)"),
		maxRetries: fs.Int("max-retries", 0, "unsupported: the flow wire contract carries no per-task retry count"),

		reviewerModel:  fs.String("reviewer-model", "", "model for the review step only (default: sonnet)"),
		reviewerEffort: fs.String("reviewer-effort", "", "effort for the review step only (default: --effort)"),
		planning:       fs.Bool("planning", false, "run a planning phase before round 1, refining the goal before the implementer starts"),
		plannerModel:   fs.String("planner-model", "", "model for the planning step only (default: --model)"),
		plannerEffort:  fs.String("planner-effort", "", "effort for the planning step only (default: --effort)"),
	}
	fs.Var(&f.contextFiles, "context-file", "file to inject into every step's context (repeatable)")
	fs.Var(&f.allowedTools, "allowed-tools", "restrict every step's agent to these tools (repeatable, or comma-separated)")
	return f
}

// check refuses --max-retries; a non-zero answer is the exit code. It is
// rejected rather than ignored, the rule `queue add --file` established: an
// operator who passed it believed a flaky step would be retried. It would not
// be. api.FlowStartRequest has no field for it and queue.TaskOptions has none
// either, so there is nowhere on the wire for the number to go — a flow's
// liveness bound is --timeout and its round bound is --max-rounds. Kept
// registered so `--max-retries 2` says that instead of "flag provided but not
// defined".
func (f *flowRunFlags) check(fs *flag.FlagSet) int {
	if !flagTyped(fs, "max-retries") {
		return 0
	}
	fmt.Fprintf(os.Stderr, "error: --max-retries (%d) is not supported by flows: no per-task retry count reaches the daemon\n", *f.maxRetries)
	fmt.Fprintln(os.Stderr, "hint: bound a step with --timeout and the flow with --max-rounds")
	return 2
}

// request is a flow start with what these flags say; the caller adds what
// the flow works on and where.
func (f *flowRunFlags) request() api.FlowStartRequest {
	base := api.TaskOptions{
		Model:        *f.model,
		Effort:       *f.effort,
		Backend:      *f.backend,
		TimeoutSecs:  *f.timeout,
		ContextFiles: f.contextFiles,
		AllowedTools: f.allowedTools,
	}
	work, review := composeFlowOpts(base, *f.reviewerModel, *f.reviewerEffort, f.smartRoute)
	return api.FlowStartRequest{
		Title:          *f.title,
		ReviewGoal:     *f.reviewPrompt,
		MaxRounds:      *f.maxRounds,
		Opts:           work,
		ReviewOpts:     review,
		EnablePlanning: *f.planning,
		PlanOpts:       planOptsFromFlags(base, *f.plannerModel, *f.plannerEffort, f.smartRoute),
	}
}
