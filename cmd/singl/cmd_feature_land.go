package main

// `feature land`: land a feature run into the local default branch of each
// repo, or with --dry-run say what that would do.

import (
	"context"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
)

type featureLandEnvelope struct {
	*api.FeatureLandResult
	ResolvedFrom string `json:"resolved_from"`
}

func runFeatureLand(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("feature-land", flag.ContinueOnError)
	var opts api.FeatureLandOptions
	fs.BoolVar(&opts.DryRun, "dry-run", false, "say what a land would do; change nothing but a fetch")
	fs.BoolVar(&opts.KeepWorkflow, "keep-workflow", false, "keep the branch and the worktrees after the land")
	fs.BoolVar(&opts.NoCheck, "no-check", false,
		"do not run the check (refused unless the project sets feature_runs.land.allow_skip_check)")
	fs.BoolVar(&opts.NoWait, "no-wait", false, "fail when another land of the project runs, instead of waiting")
	c, target, run, code := runVerb(ctx, fs, args)
	if c == nil {
		return code
	}
	// A land takes as long as the project's check. An interrupt stops the
	// waiting here only: the daemon finishes the land.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, err := c.FeatureLand(ctx, api.FeatureLandRequest{BeadsTarget: target, Run: run, Options: opts})
	if err != nil {
		return die(err)
	}
	if globals.json {
		code = printJSON(featureLandEnvelope{FeatureLandResult: res, ResolvedFrom: resolvedFrom})
	} else {
		code = renderMarkdown(fmtFeatureLand(res))
	}
	if !res.Outcome.Success() {
		fmt.Fprintf(os.Stderr, "error: %s: %s\n", res.Outcome, oneLine(res.Reason))
		return 1
	}
	if res.WorkflowError != "" {
		fmt.Fprintf(os.Stderr, "warning: landed, but the workflow was not removed: %s\n", oneLine(res.WorkflowError))
	}
	return code
}

func fmtFeatureLand(res *api.FeatureLandResult) string {
	title := fmt.Sprintf("## Land of feature run `%s`: `%s`\n\n", res.Run, res.Outcome)
	if res.DryRun {
		title = fmt.Sprintf("## Dry run of the land of feature run `%s`: `%s`\n\n", res.Run, res.Outcome)
	}
	md := title + fmt.Sprintf("Run state: `%s`", res.State)
	if res.MergeStyle != "" {
		md += fmt.Sprintf(" · merge style `%s`", res.MergeStyle)
	}
	md += "\n"
	if res.Reason != "" {
		md += "\n" + oneLine(res.Reason) + "\n"
	}
	if len(res.Repos) > 0 {
		md += "\n"
	}
	for _, name := range slices.Sorted(maps.Keys(res.Repos)) {
		md += "- " + fmtLandRepo(name, res.Repos[name]) + "\n"
	}
	for _, name := range slices.Sorted(maps.Keys(res.Repos)) {
		for _, h := range res.Repos[name].Hooks {
			if h.Failed() && h.Output != "" {
				md += fmt.Sprintf("\nHook `%s` in `%s`:\n\n```\n%s\n```\n", h.Name, name, h.Output)
			}
		}
	}
	if c := res.Check; c != nil {
		switch {
		case c.Skipped:
			md += "\nCheck: skipped (--no-check)\n"
		case res.DryRun:
			md += fmt.Sprintf("\nCheck: `%s` would run in the workflow dir\n", c.Command)
		default:
			md += fmt.Sprintf("\nCheck: `%s` exited %d in %.0f s\n", c.Command, c.Exit, c.DurationSecs)
			if c.Output != "" {
				md += "\n```\n" + c.Output + "\n```\n"
			}
		}
	}
	if res.DryRun && len(res.CloseOrder) > 0 {
		md += "\nWould close, in this order: " + idList(res.CloseOrder) + "\n"
	} else if len(res.Closed) > 0 {
		md += "\nClosed, in this order: " + idList(res.Closed) + "\n"
	}
	if res.WorkflowRemoved {
		md += "\nThe workflow and the run's branch are removed.\n"
	} else if res.WorkflowError != "" {
		md += "\nThe workflow was not removed: " + oneLine(res.WorkflowError) + "\n"
	}
	for _, w := range res.Warnings {
		md += "\nWarning: " + oneLine(w) + "\n"
	}
	return md
}

func fmtLandRepo(name string, r *featurerun.LandRepo) string {
	parts := []string{fmt.Sprintf("`%s` into `%s`", name, r.BaseRef)}
	if r.Update != "" {
		parts = append(parts, "update "+r.Update)
	}
	if len(r.Conflicts) > 0 {
		parts = append(parts, "conflicts: "+strings.Join(r.Conflicts, ", "))
	}
	if m := r.Merge; m != nil {
		state := "not merged"
		if m.Merged {
			state = "merged"
		}
		parts = append(parts, fmt.Sprintf("%s %s `%s` (was `%s`)", m.Style, state, shortCommit(m.Commit),
			shortCommit(m.DefaultBefore)))
		if m.CheckedOut != "" && m.Merged {
			parts = append(parts, "files moved in "+m.CheckedOut)
		}
		switch {
		case r.Pushed:
			parts = append(parts, "pushed to origin")
		case r.PushError != "":
			parts = append(parts, "push failed: "+oneLine(r.PushError))
		}
	}
	for _, h := range r.Hooks {
		switch {
		case h.Planned:
			parts = append(parts, fmt.Sprintf("hook `%s` would run", h.Name))
		case len(h.Moved) > 0:
			parts = append(parts, fmt.Sprintf("hook `%s` FAILED: it moved HEAD in %d worktree(s) (exit %d)", h.Name,
				len(h.Moved), h.Exit))
		case len(h.Changed) > 0:
			parts = append(parts, fmt.Sprintf("hook `%s` FAILED: it changed %d path(s) (exit %d)", h.Name,
				len(h.Changed), h.Exit))
		case h.TimedOut:
			parts = append(parts, fmt.Sprintf("hook `%s` FAILED: it timed out", h.Name))
		case h.Failed():
			parts = append(parts, fmt.Sprintf("hook `%s` FAILED (exit %d)", h.Name, h.Exit))
		default:
			parts = append(parts, fmt.Sprintf("hook `%s` passed", h.Name))
		}
	}
	if r.Error != "" {
		parts = append(parts, "error: "+oneLine(r.Error))
	}
	return strings.Join(parts, " · ")
}
