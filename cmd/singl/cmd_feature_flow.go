package main

// `feature flow`: one flow for several beads of a run.

import (
	"context"
	"flag"
	"fmt"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
)

// featureFlowEnvelope is the flow record, as `flow start` answers it, with
// what every feature verb says and the daemon's warnings. The flow has
// beads_dir.
type featureFlowEnvelope struct {
	api.Flow
	Project      string   `json:"project"`
	Warnings     []string `json:"warnings"`
	ResolvedFrom string   `json:"resolved_from"`
}

func runFeatureFlow(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("feature-flow", flag.ContinueOnError)
	var beadIDs idListFlag
	fs.Var(&beadIDs, "beads", "the beads of this flow (repeatable, or comma-separated; required)")
	prompt := fs.String("prompt", "", "extra instructions, after the goal the daemon builds from the beads")
	workdir := fs.String("workdir", "", "directory inside the run's workflow (default: the workflow dir)")
	opts := addFlowRunFlags(fs)
	target := addFeatureTargetFlags(fs, " (optional: refused when the run is not its own)")
	run := fs.String("run", "", "feature run ID, such as fr1 (required)")
	if code, done := parseArgs(fs, args); done {
		return code
	}
	switch {
	case *run == "":
		return usageError("--run is required")
	case !flagTyped(fs, "beads"):
		return usageError("--beads is required")
	}
	if code := opts.check(fs); code != 0 {
		return code
	}
	choice := target.choose()
	c, code := featureSession(ctx, choice)
	if c == nil {
		return code
	}
	req := opts.request()
	req.Goal, req.WorkDir = *prompt, absPath(*workdir)
	tctx, cancel := context.WithTimeout(ctx, featureTimeout)
	defer cancel()
	res, err := c.FeatureFlow(tctx, api.FeatureFlowRequest{BeadsTarget: choice.target, Run: *run,
		Beads: beadIDs, Flow: req})
	if err != nil {
		return die(err)
	}
	if globals.json {
		return printJSON(featureFlowEnvelope{Flow: res.Flow, Project: res.Project, Warnings: res.Warnings,
			ResolvedFrom: resolvedFrom})
	}
	return renderMarkdown(fmtFeatureFlow(res))
}

func fmtFeatureFlow(res *api.FeatureFlowResult) string {
	f := res.Flow
	md := fmt.Sprintf("## Flow `%s` started in feature run `%s`\n\n", f.ID, f.RunID)
	md += fmt.Sprintf("Beads: %s  \nState: `%s`  \nQueue: `%s`  \nWorkdir: `%s`  \nMax rounds: %d  \n",
		strings.Join(f.BeadIDs, ", "), f.State, f.QueueID, f.WorkDir, f.MaxRounds)
	if f.EnablePlanning {
		md += "Planning: enabled  \n"
	}
	for _, w := range res.Warnings {
		md += "\nWarning: " + oneLine(w) + "\n"
	}
	return md + fmt.Sprintf("\nWait for it: `singl feature wait --run %s` (not `flow wait`, which returns "+
		"before the commit)  \n", f.RunID)
}
