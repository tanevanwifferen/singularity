package main

// The `feature` noun: feature runs, through the daemon. A run is addressed by
// --run and a new one by --project; neither is ever taken from the cwd.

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
	"gitlab.com/tanevanwifferen1/singularity/internal/client"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// featureTimeout bounds the verbs that fetch, create worktrees or write many
// beads. It is the client's own backstop.
const featureTimeout = 10 * time.Minute

// maxRulesFile bounds --rules-file, which has to fit in a request.
const maxRulesFile = 256 << 10

func cmdFeature(ctx context.Context, verb string, args []string) int {
	switch verb {
	case "start":
		return runFeatureStart(ctx, args)
	case "flow":
		return runFeatureFlow(ctx, args)
	case "wait":
		return runFeatureWait(ctx, args)
	case "status":
		return runFeatureStatus(ctx, args)
	case "list":
		return runFeatureList(ctx, args)
	case "abandon":
		return runFeatureAbandon(ctx, args)
	case "land":
		return runFeatureLand(ctx, args)
	default:
		return nounHelp("feature", verb)
	}
}

type featureTargetFlags struct{ project, repo *string }

func addFeatureTargetFlags(fs *flag.FlagSet, use string) featureTargetFlags {
	return featureTargetFlags{
		project: fs.String("project", "", "project handle or key"+use),
		repo:    fs.String("repo", "", "repository or worktree path, instead of --project"),
	}
}

// choose takes the target from the flags only. Unlike the beads verbs, a
// feature verb has no fallback: not the cwd, SINGL_REPO or .singl.json.
func (f featureTargetFlags) choose() beadsChoice {
	repo := *f.repo
	if repo == "" && globals.repoSource == fromFlag {
		repo = globals.repo
	}
	choice := beadsChoice{target: api.BeadsTarget{Project: service.ProjectHandle(*f.project), Repo: absPath(repo)}}
	if choice.target.Project != "" || choice.target.Repo != "" {
		choice.from = fromFlag
	}
	return choice
}

// featureSession connects and checks that --project and --repo agree. A nil
// client means the caller must return code.
func featureSession(ctx context.Context, choice beadsChoice) (*client.Client, int) {
	c, err := newClient()
	if err != nil {
		return nil, die(err)
	}
	tctx, cancel := withTimeout(ctx)
	defer cancel()
	if code := prepareTarget(tctx, beadResolverFor(c), choice); code != 0 {
		return nil, code
	}
	return c, 0
}

func usageError(format string, args ...any) int {
	fmt.Fprintf(os.Stderr, "error: "+format+"\n", args...)
	return 2
}

// resolvedFrom is the resolved_from of an answer about a run: the run was
// named by a flag, whether or not a target was too.
const resolvedFrom = fromFlag

type featureStartEnvelope struct {
	*api.FeatureStartResult
	ResolvedFrom string `json:"resolved_from"`
}

type featureStatusEnvelope struct {
	*api.FeatureStatus
	ResolvedFrom string `json:"resolved_from"`
}

type featureListEnvelope struct {
	*api.FeatureList
	// ResolvedFrom is empty when no project filters the list.
	ResolvedFrom string `json:"resolved_from"`
}

type featureAbandonEnvelope struct {
	*api.FeatureAbandonResult
	ResolvedFrom string `json:"resolved_from"`
}

func runFeatureStart(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("feature-start", flag.ContinueOnError)
	target := addFeatureTargetFlags(fs, " (this or --repo is required)")
	var opts api.FeatureStartOptions
	fs.StringVar(&opts.Target, "target", "", "target bead ID, usually an epic (required)")
	fs.StringVar(&opts.Branch, "branch", "", "branch of the run (default feat/<target>-<title>)")
	fs.StringVar(&opts.BaseDir, "base-dir", "", "base directory for worktrees, as for `workflows create`")
	rulesFile := fs.String("rules-file", "", "file with house rules for this run")
	fs.BoolVar(&opts.NoOverlap, "no-overlap", false, "refuse to start when another run holds a bead of the graph")
	fs.BoolVar(&opts.AutoLand, "auto-land", false,
		"land the run by itself when it is ready_to_land and the check passes (as the project's land.auto)")
	if code, done := parseArgs(fs, args); done {
		return code
	}
	choice := target.choose()
	switch {
	case opts.Target == "":
		return usageError("--target is required")
	case choice.from == "":
		return usageError("pass --project <handle> (see `singl project list`) or --repo <path>; " +
			"a feature run never takes its project from the cwd")
	}
	if *rulesFile != "" {
		rules, err := os.ReadFile(*rulesFile)
		if err != nil {
			return die(fmt.Errorf("--rules-file: %w", err))
		}
		if len(rules) > maxRulesFile {
			return die(fmt.Errorf("--rules-file %s is %d bytes; the limit is %d", *rulesFile, len(rules), maxRulesFile))
		}
		opts.Rules = string(rules)
	}
	opts.BaseDir = absPath(opts.BaseDir)
	c, code := featureSession(ctx, choice)
	if c == nil {
		return code
	}
	// A start runs the project's setup, which may take as long as its
	// check_timeout_secs. An interrupt stops the waiting here only: the
	// daemon finishes the start (or undoes it when the setup fails).
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, err := c.FeatureStart(ctx, api.FeatureStartRequest{BeadsTarget: choice.target, Options: opts})
	if err != nil {
		return die(err)
	}
	if globals.json {
		return printJSON(featureStartEnvelope{FeatureStartResult: res, ResolvedFrom: choice.from})
	}
	return renderMarkdown(fmtFeatureStart(res))
}

// runVerb parses the flags of a verb on one run. A nil client means the
// caller must return code.
func runVerb(ctx context.Context, fs *flag.FlagSet, args []string) (*client.Client, api.BeadsTarget, string, int) {
	target := addFeatureTargetFlags(fs, " (optional: refused when the run is not its own)")
	run := fs.String("run", "", "feature run ID, such as fr1 (required)")
	if code, done := parseArgs(fs, args); done {
		return nil, api.BeadsTarget{}, "", code
	}
	if *run == "" {
		return nil, api.BeadsTarget{}, "", usageError("--run is required")
	}
	choice := target.choose()
	c, code := featureSession(ctx, choice)
	return c, choice.target, *run, code
}

func runFeatureStatus(ctx context.Context, args []string) int {
	c, target, run, code := runVerb(ctx, flag.NewFlagSet("feature-status", flag.ContinueOnError), args)
	if c == nil {
		return code
	}
	tctx, cancel := context.WithTimeout(ctx, featureTimeout)
	defer cancel()
	res, err := c.FeatureStatus(tctx, api.FeatureRunRequest{BeadsTarget: target, Run: run})
	if err != nil {
		return die(err)
	}
	if globals.json {
		return printJSON(featureStatusEnvelope{FeatureStatus: res, ResolvedFrom: resolvedFrom})
	}
	// As it is, like `beads graph`: the tree has columns.
	fmt.Print(fmtFeatureStatus(res))
	return 0
}

func runFeatureList(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("feature-list", flag.ContinueOnError)
	target := addFeatureTargetFlags(fs, " (optional filter)")
	var states idListFlag
	fs.Var(&states, "state", "filter by run state (repeatable, or comma-separated)")
	if code, done := parseArgs(fs, args); done {
		return code
	}
	req := api.FeatureListRequest{}
	for _, s := range states {
		state := featurerun.State(strings.TrimSpace(s))
		if !state.Valid() {
			return usageError("unknown run state %q", s)
		}
		req.States = append(req.States, state)
	}
	choice := target.choose()
	req.BeadsTarget = choice.target
	c, code := featureSession(ctx, choice)
	if c == nil {
		return code
	}
	tctx, cancel := withTimeout(ctx)
	defer cancel()
	res, err := c.FeatureList(tctx, req)
	if err != nil {
		return die(err)
	}
	if globals.json {
		return printJSON(featureListEnvelope{FeatureList: res, ResolvedFrom: choice.from})
	}
	return renderMarkdown(fmtFeatureList(res))
}

func runFeatureAbandon(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("feature-abandon", flag.ContinueOnError)
	removeWorkflow := fs.Bool("remove-workflow", false,
		"also remove the worktrees and delete the local and remote branch (asks first on a terminal)")
	c, target, run, code := runVerb(ctx, fs, args)
	if c == nil {
		return code
	}
	// Asked before anything happens: a "no" leaves the run as it was.
	if *removeWorkflow && stdinIsTTY() && !confirm(fmt.Sprintf("Abandon %s and remove its workflow? This deletes "+
		"the worktrees, with uncommitted changes, and the local and remote branch.", run)) {
		fmt.Fprintln(os.Stderr, "not confirmed: nothing was changed")
		return 1
	}
	// An abandon runs the project's teardown, as long as its
	// check_timeout_secs at most; the daemon finishes it after an interrupt.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, err := c.FeatureAbandon(ctx, api.FeatureAbandonRequest{BeadsTarget: target, Run: run,
		RemoveWorkflow: *removeWorkflow})
	if err != nil {
		return die(err)
	}
	code = 0
	if globals.json {
		code = printJSON(featureAbandonEnvelope{FeatureAbandonResult: res, ResolvedFrom: resolvedFrom})
	} else {
		code = renderMarkdown(fmtFeatureAbandon(res))
	}
	// The run is abandoned, but not all that was asked for happened.
	if res.WorkflowError != "" {
		fmt.Fprintf(os.Stderr, "error: the workflow was not removed: %s\n", res.WorkflowError)
		return 1
	}
	return code
}
