package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
	"gitlab.com/tanevanwifferen1/singularity/internal/client"
)

// beadsOp is one write on the daemon.
type beadsOp func(ctx context.Context, c *client.Client, target api.BeadsTarget) (*api.BeadsResult, error)

// runBeadsWrite is the shared tail of the write verbs: connect, run, and
// report either the JSON envelope or done(result) under the header.
func runBeadsWrite(ctx context.Context, target beadsTargetFlags, op beadsOp, done func(*api.BeadsResult) string) int {
	c, choice, code := beadsSession(ctx, target)
	if c == nil {
		return code
	}
	tctx, cancel := withTimeout(ctx)
	defer cancel()
	res, err := op(tctx, c, choice.target)
	if err != nil {
		return die(err)
	}
	if globals.json {
		return printJSON(beadsEnvelope{BeadsResult: res, ResolvedFrom: choice.from})
	}
	return renderMarkdown(resultHeader(res) + done(res))
}

// issueDone renders the issue a write answered with.
func issueDone(verb string) func(*api.BeadsResult) string {
	return func(res *api.BeadsResult) string {
		if res.Issue == nil {
			return verb + ".\n"
		}
		return fmt.Sprintf("## %s `%s`\n\n", verb, res.Issue.ID) + fmtBeadRow(*res.Issue)
	}
}

// required reports the first empty required flag as a usage error.
func required(pairs ...string) bool {
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] == "" {
			fmt.Fprintf(os.Stderr, "error: --%s is required\n", pairs[i])
			return false
		}
	}
	return true
}

func runBeadsCreate(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("beads-create", flag.ContinueOnError)
	target := addBeadsTargetFlags(fs)
	var spec api.BeadsCreateSpec
	fs.StringVar(&spec.Title, "title", "", "issue title (required)")
	fs.StringVar(&spec.Description, "description", "", "issue description")
	fs.StringVar(&spec.Type, "type", "", "bug, feature, task, epic, chore (bd default: task)")
	fs.StringVar(&spec.Priority, "priority", "", "0-4 or P0-P4, 0 is highest (bd default: 2)")
	var labels, deps idListFlag
	fs.Var(&labels, "labels", "labels (repeatable, or comma-separated)")
	fs.Var(&deps, "deps", "dependencies as <id> or <type>:<id>, e.g. discovered-from:x-1 (repeatable, or comma-separated)")
	repoName := fs.String("repo-name", "", "which repo's beads, when several repos of the project have their own")
	if code, done := parseArgs(fs, args); done {
		return code
	}
	if !required("title", spec.Title) {
		return 2
	}
	spec.Labels, spec.Deps = labels, deps
	return runBeadsWrite(ctx, target, func(ctx context.Context, c *client.Client, t api.BeadsTarget) (*api.BeadsResult, error) {
		return c.BeadsCreate(ctx, api.BeadsCreateRequest{BeadsTarget: t, Spec: spec, RepoName: *repoName})
	}, issueDone("Created"))
}

func runBeadsUpdate(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("beads-update", flag.ContinueOnError)
	target := addBeadsTargetFlags(fs)
	id := fs.String("id", "", "issue ID (required)")
	values := map[string]*string{
		"status":      fs.String("status", "", "new status: open, in_progress, blocked, deferred"),
		"priority":    fs.String("priority", "", "new priority: 0-4 or P0-P4"),
		"assignee":    fs.String("assignee", "", `new assignee ("" unassigns)`),
		"title":       fs.String("title", "", "new title"),
		"description": fs.String("description", "", "new description"),
	}
	if code, done := parseArgs(fs, args); done {
		return code
	}
	if !required("id", *id) {
		return 2
	}
	// Only a typed flag changes a field, so --assignee "" can unassign.
	typed := func(name string) *string {
		if flagTyped(fs, name) {
			return values[name]
		}
		return nil
	}
	spec := api.BeadsUpdateSpec{
		Status: typed("status"), Priority: typed("priority"), Assignee: typed("assignee"),
		Title: typed("title"), Description: typed("description"),
	}
	if spec.Empty() {
		fmt.Fprintln(os.Stderr, "error: nothing to update: pass --status, --priority, --assignee, --title or --description")
		return 2
	}
	return runBeadsWrite(ctx, target, func(ctx context.Context, c *client.Client, t api.BeadsTarget) (*api.BeadsResult, error) {
		return c.BeadsUpdate(ctx, api.BeadsUpdateRequest{BeadsTarget: t, ID: *id, Spec: spec})
	}, issueDone("Updated"))
}

func runBeadsClose(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("beads-close", flag.ContinueOnError)
	target := addBeadsTargetFlags(fs)
	id := fs.String("id", "", "issue ID (required)")
	reason := fs.String("reason", "", "why it is closed")
	force := fs.Bool("force", false, "close even though another actor holds it (singularity holds the beads of its flows) or a guard refuses")
	if code, done := parseArgs(fs, args); done {
		return code
	}
	if !required("id", *id) {
		return 2
	}
	return runBeadsWrite(ctx, target, func(ctx context.Context, c *client.Client, t api.BeadsTarget) (*api.BeadsResult, error) {
		return c.BeadsClose(ctx, api.BeadsCloseRequest{BeadsTarget: t, ID: *id, Reason: *reason, Force: *force})
	}, issueDone("Closed"))
}

func runBeadsComment(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("beads-comment", flag.ContinueOnError)
	target := addBeadsTargetFlags(fs)
	id := fs.String("id", "", "issue ID (required)")
	body := fs.String("body", "", "comment text (required)")
	if code, done := parseArgs(fs, args); done {
		return code
	}
	if !required("id", *id, "body", *body) {
		return 2
	}
	return runBeadsWrite(ctx, target, func(ctx context.Context, c *client.Client, t api.BeadsTarget) (*api.BeadsResult, error) {
		return c.BeadsAddComment(ctx, api.BeadsCommentRequest{BeadsTarget: t, ID: *id, Body: *body})
	}, func(*api.BeadsResult) string { return fmt.Sprintf("Comment added to `%s`.\n", *id) })
}

func runBeadsDep(ctx context.Context, args []string) int {
	if len(args) == 0 || (args[0] != "add" && args[0] != "remove") {
		if len(args) > 0 && isHelpVerb(args[0]) {
			return nounHelp("beads", "help")
		}
		fmt.Fprintln(os.Stderr, "usage: singl beads dep <add|remove> --id <id> --on <id> [--type blocks]")
		return 2
	}
	action := args[0]
	fs := flag.NewFlagSet("beads-dep-"+action, flag.ContinueOnError)
	target := addBeadsTargetFlags(fs)
	id := fs.String("id", "", "the dependent issue (required)")
	on := fs.String("on", "", "the issue it depends on (required)")
	kind := new(string)
	if action == "add" {
		kind = fs.String("type", "", "dependency type (bd default: blocks)")
	}
	if code, done := parseArgs(fs, args[1:]); done {
		return code
	}
	if !required("id", *id, "on", *on) {
		return 2
	}
	return runBeadsWrite(ctx, target, func(ctx context.Context, c *client.Client, t api.BeadsTarget) (*api.BeadsResult, error) {
		req := api.BeadsDepRequest{BeadsTarget: t, ID: *id, DependsOn: *on, Type: *kind}
		if action == "add" {
			return c.BeadsDepAdd(ctx, req)
		}
		return c.BeadsDepRemove(ctx, req)
	}, func(*api.BeadsResult) string {
		if action == "add" {
			return fmt.Sprintf("`%s` now depends on `%s`.\n", *id, *on)
		}
		return fmt.Sprintf("`%s` no longer depends on `%s`.\n", *id, *on)
	})
}
