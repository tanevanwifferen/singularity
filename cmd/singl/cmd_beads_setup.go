package main

// status, install and init. install and init only print a plan unless --run
// is given: singularity never installs or initialises anything unasked.

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/mattn/go-isatty"
	"gitlab.com/tanevanwifferen1/singularity/internal/api"
	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/client"
)

// Seams for tests, which must never run a real package manager.
var (
	installExec beads.ExecFunc // nil: run the command
	stdinIsTTY  = func() bool { return isatty.IsTerminal(os.Stdin.Fd()) }
)

// initTimeout covers `bd init`, which is much slower than a read.
const beadsInitTimeout = beads.InitTimeout + 30*time.Second

// nextBeadsCommand is the command that makes a not-ready target ready.
func nextBeadsCommand(state api.BeadsState, project, repo string) string {
	switch {
	case state == beads.StateNotInstalled:
		return "singl beads install"
	case state != beads.StateNotInitialized:
		return ""
	case project != "":
		return "singl beads init --project " + project + " --run"
	}
	return "singl beads init --repo " + repo + " --run"
}

// beadsStatusJSON is the --json shape of `beads status`.
type beadsStatusJSON struct {
	Project      string               `json:"project"`
	ProjectName  string               `json:"project_name,omitempty"`
	Repo         string               `json:"repo,omitempty"`
	BeadsDir     string               `json:"beads_dir"`
	Prefix       string               `json:"prefix,omitempty"`
	ResolvedFrom string               `json:"resolved_from"`
	State        api.BeadsState       `json:"state"`
	Bd           beads.Tool           `json:"bd"`
	Bv           beads.Tool           `json:"bv"`
	Workspaces   []api.BeadsWorkspace `json:"workspaces"`
	Counts       *beads.Counts        `json:"counts,omitempty"`
	Error        string               `json:"error,omitempty"`
	Next         string               `json:"next,omitempty"`
}

func newBeadsStatusJSON(st *api.BeadsStatus, from string) beadsStatusJSON {
	res := st.Resolution
	primary := res.Primary()
	out := beadsStatusJSON{
		Project: res.Project, ProjectName: res.ProjectName, Repo: res.Repo,
		BeadsDir: primary.BeadsDir, Prefix: primary.Prefix, ResolvedFrom: from,
		State: res.State, Bd: st.Bd, Bv: st.Bv, Workspaces: res.Workspaces,
		Counts: st.Counts, Error: st.Error,
		Next: nextBeadsCommand(res.State, res.Project, res.Repo),
	}
	if out.Workspaces == nil {
		out.Workspaces = []api.BeadsWorkspace{}
	}
	return out
}

func fmtTool(name string, t beads.Tool) string {
	if !t.Installed {
		return fmt.Sprintf("%s: not installed  \n", name)
	}
	return fmt.Sprintf("%s: version `%s` at `%s`  \n", name, t.Version, t.Path)
}

func fmtBeadsStatus(s beadsStatusJSON) string {
	md := beadsHeader(s.Project, s.Repo, s.BeadsDir, s.Prefix, s.Workspaces)
	md += fmt.Sprintf("State: `%s`  \n", s.State)
	md += fmtTool("bd", s.Bd) + fmtTool("bv", s.Bv)
	if len(s.Workspaces) > 0 {
		md += "\n### Workspaces\n\n"
		for _, w := range s.Workspaces {
			repo := w.Repo
			if repo == "" {
				repo = "(root)"
			}
			md += fmt.Sprintf("- %s — prefix `%s` — `%s`\n", repo, w.Prefix, w.BeadsDir)
		}
	}
	if c := s.Counts; c != nil {
		md += fmt.Sprintf("\n### Issues\n\n- open: %d\n- ready: %d\n- in_progress: %d\n- blocked: %d\n- deferred: %d\n- closed: %d\n- total: %d\n",
			c.Open, c.Ready, c.InProgress, c.Blocked, c.Deferred, c.Closed, c.Total)
	}
	if s.Error != "" {
		md += fmt.Sprintf("\nCounts unavailable: %s\n", s.Error)
	}
	if s.Next != "" {
		md += fmt.Sprintf("\nNext: `%s`\n", s.Next)
	}
	return md
}

func runBeadsStatus(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("beads-status", flag.ContinueOnError)
	target := addBeadsTargetFlags(fs)
	if code, done := parseArgs(fs, args); done {
		return code
	}
	c, choice, code := beadsSession(ctx, target)
	if c == nil {
		return code
	}
	tctx, cancel := withTimeout(ctx)
	defer cancel()
	st, err := c.BeadsStatus(tctx, choice.target)
	if err != nil {
		return die(err)
	}
	out := newBeadsStatusJSON(st, choice.from)
	if globals.json {
		return printJSON(out)
	}
	return renderMarkdown(fmtBeadsStatus(out))
}

func fmtInstallPlan(plan beads.InstallPlan, current beads.Tool, viewer bool) string {
	md := fmt.Sprintf("## Install plan for %s\n\n", plan.Tool)
	if current.Installed {
		md += fmt.Sprintf("%s is already installed: version `%s` at `%s`.  \n\n", plan.Tool, current.Version, current.Path)
	}
	md += fmt.Sprintf("Method: `%s`  \nCommand: `%s`  \nSource: %s  \n", plan.Method, plan.Display, plan.Source)
	for _, note := range plan.Notes {
		md += fmt.Sprintf("\n- %s", note)
	}
	run := "singl beads install --run"
	if viewer {
		run = "singl beads install --viewer --run"
	}
	return md + fmt.Sprintf("\n\nNothing was run. To execute the command: `%s`\n", run)
}

// installTarget is what `beads install` was explicitly pointed at, if
// anything. Installing is a matter of this host, so it needs no target and
// has no cwd fallback; a named one is resolved so the answer can say what it
// means for that project. Without one, the fields every beads answer carries
// are there and empty.
type installTarget struct {
	choice beadsChoice
	named  bool
}

func (t installTarget) fields(res *api.BeadsResolution, out map[string]any) {
	out["project"], out["beads_dir"], out["resolved_from"] = "", "", ""
	if res == nil {
		return
	}
	out["project"], out["beads_dir"], out["resolved_from"] = res.Project, res.Primary().BeadsDir, t.choice.from
	out["state"] = res.State
}

// resolve asks the daemon about the named target; nil without one.
func (t installTarget) resolve(ctx context.Context, c *client.Client) (*api.BeadsResolution, error) {
	if !t.named {
		return nil, nil
	}
	tctx, cancel := withTimeout(ctx)
	defer cancel()
	return c.BeadsResolve(tctx, t.choice.target)
}

func installHeader(res *api.BeadsResolution) string {
	if res == nil {
		return "Beads — this host (install is not about a project)  \n\n"
	}
	primary := res.Primary()
	return beadsHeader(res.Project, res.Repo, primary.BeadsDir, primary.Prefix, res.Workspaces)
}

// runBeadsInstall runs on this host, not through the daemon: a package
// manager needs the user's terminal.
func runBeadsInstall(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("beads-install", flag.ContinueOnError)
	flags := addBeadsTargetFlags(fs)
	viewer := fs.Bool("viewer", false, "install the bv viewer instead of bd")
	run := fs.Bool("run", false, "execute the plan (without it nothing is run)")
	if code, done := parseArgs(fs, args); done {
		return code
	}
	var target installTarget
	if choice, err := flags.choose(); err == nil && choice.from == fromFlag {
		target = installTarget{choice: choice, named: true}
	}
	tool := beads.ToolBd
	if *viewer {
		tool = beads.ToolBv
	}
	plan, err := beads.PlanInstall(tool, exec.LookPath)
	if err != nil {
		return die(err)
	}
	// The daemon is only needed to name a target, or to re-probe after a
	// run; printing a plan must work without one.
	var c *client.Client
	var res *api.BeadsResolution
	if target.named {
		if c, err = newClient(); err != nil {
			return die(err)
		}
		if res, err = target.resolve(ctx, c); err != nil {
			return die(err)
		}
	}
	current := beads.ProbeTool(ctx, tool)
	if !*run {
		if globals.json {
			out := map[string]any{"plan": plan, "current": current, "ran": false}
			target.fields(res, out)
			return printJSON(out)
		}
		return renderMarkdown(installHeader(res) + fmtInstallPlan(plan, current, *viewer))
	}

	// With --json, stdout belongs to the answer; the installer talks on
	// stderr.
	var out io.Writer = os.Stdout
	if globals.json {
		out = os.Stderr
	}
	fmt.Fprintf(os.Stderr, "running: %s\n", plan.Display)
	if err := beads.RunInstall(ctx, plan, os.Stdin, out, os.Stderr, stdinIsTTY(), installExec); err != nil {
		return die(err)
	}

	after := beads.ProbeTool(ctx, tool)
	states, serr := refreshBeadsStates(ctx)
	if serr == nil && target.named {
		res, serr = target.resolve(ctx, c)
	}
	if serr != nil {
		fmt.Fprintf(os.Stderr, "warning: installed, but the daemon could not re-probe: %v\n", serr)
	}
	if globals.json {
		out := map[string]any{"plan": plan, "current": after, "ran": true, "projects": states}
		target.fields(res, out)
		return printJSON(out)
	}
	md := installHeader(res) + "## Installed\n\n"
	md += fmtTool(tool, after)
	if !after.Installed {
		md += fmt.Sprintf("\nThe command succeeded but `%s` is not on this PATH yet.\n", tool)
	}
	if res != nil {
		md += fmt.Sprintf("State of the named target: `%s`  \n", res.State)
	}
	if len(states) > 0 {
		md += "\n### Projects\n\n"
		for _, s := range states {
			md += "- " + fmtProjectBeads(s) + "\n"
		}
	}
	return renderMarkdown(md)
}

// refreshBeadsStates makes the daemon probe again and reports what it sees.
func refreshBeadsStates(ctx context.Context) ([]api.BeadsProjectState, error) {
	c, err := newClient()
	if err != nil {
		return nil, err
	}
	tctx, cancel := withTimeout(ctx)
	defer cancel()
	if err := c.BeadsRefresh(tctx, api.BeadsTarget{}); err != nil {
		return nil, err
	}
	return c.BeadsStates(tctx)
}

// fmtProjectBeads is the one-line beads state of a project, shared by
// `beads install`, `project status|info` and `prime`.
func fmtProjectBeads(s api.BeadsProjectState) string {
	line := "`" + s.Project + "` — `" + string(s.State) + "`"
	return line + beadsStateDetail(s)
}

// fmtProjectBeadsLine is the Beads line of `project status|info`. A daemon
// that does not report beads gives no line.
func fmtProjectBeadsLine(s *api.BeadsProjectState) string {
	if s == nil {
		return ""
	}
	return "\nBeads: `" + string(s.State) + "`" + beadsStateDetail(*s) + "  \n"
}

// beadsStateDetail is what follows the state: counts when ready, the next
// command when not.
func beadsStateDetail(s api.BeadsProjectState) string {
	if s.State != beads.StateReady {
		next := nextBeadsCommand(s.State, s.Project, "")
		return " — `" + next + "`"
	}
	var detail []string
	if len(s.Workspaces) > 1 {
		var prefixes []string
		for _, w := range s.Workspaces {
			prefixes = append(prefixes, w.Repo+" `"+w.Prefix+"`")
		}
		detail = append(detail, "workspaces: "+strings.Join(prefixes, ", "))
	} else if s.Prefix != "" {
		detail = append(detail, "prefix `"+s.Prefix+"`")
	}
	if c := s.Counts; c != nil {
		detail = append(detail, fmt.Sprintf("%d open, %d ready, %d in progress", c.Open, c.Ready, c.InProgress))
	} else if s.Error != "" {
		detail = append(detail, "counts unavailable")
	}
	if len(detail) == 0 {
		return ""
	}
	return " — " + strings.Join(detail, " — ")
}

func fmtInit(r *api.BeadsInitResult) string {
	who := "project `" + r.Project + "`"
	if r.Project == "" {
		who = "repository `" + r.Plan.Dir + "`"
	}
	md := fmt.Sprintf("Beads — %s · `%s`  \n\n", who, r.BeadsDir)
	if !r.Ran {
		md += "## Init plan\n\n"
		md += fmt.Sprintf("Directory: `%s`  \nCommand: `%s`  \n", r.Plan.Dir, r.Plan.Display)
		for _, note := range r.Plan.Notes {
			md += "\n- " + note
		}
		return md + "\n\nNothing was run. To execute the command, repeat this with `--run`.\n"
	}
	md += fmt.Sprintf("## Ran `%s`\n\n", r.Plan.Display)
	if r.Output != "" {
		md += "```\n" + r.Output + "\n```\n\n"
	}
	md += fmt.Sprintf("State: `%s`  \n", r.State)
	if r.Prefix != "" {
		md += fmt.Sprintf("Prefix: `%s`  \n", r.Prefix)
	}
	return md
}

func runBeadsInit(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("beads-init", flag.ContinueOnError)
	target := addBeadsTargetFlags(fs)
	prefix := fs.String("prefix", "", "issue ID prefix (bd default: the directory name)")
	run := fs.Bool("run", false, "execute the plan (without it nothing is run)")
	if code, done := parseArgs(fs, args); done {
		return code
	}
	c, choice, code := beadsSession(ctx, target)
	if c == nil {
		return code
	}
	tctx, cancel := context.WithTimeout(ctx, beadsInitTimeout)
	defer cancel()
	res, err := c.BeadsInit(tctx, api.BeadsInitRequest{BeadsTarget: choice.target, Prefix: *prefix, Run: *run})
	if err != nil {
		return die(err)
	}
	if globals.json {
		return printJSON(struct {
			*api.BeadsInitResult
			ResolvedFrom string `json:"resolved_from"`
		}{res, choice.from})
	}
	return renderMarkdown(fmtInit(res))
}
