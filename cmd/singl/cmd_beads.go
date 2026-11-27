package main

// The `beads` noun: the beads issue tracker of a project, through the
// daemon. Dispatch, the read verbs and the renderers are here; the writes
// are in cmd_beads_write.go, status/install/init in cmd_beads_setup.go and
// target resolution in cmd_beads_target.go. graph is in cmd_beads_graph.go.

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
	"gitlab.com/tanevanwifferen1/singularity/internal/client"
)

func cmdBeads(ctx context.Context, verb string, args []string) int {
	switch verb {
	case "list":
		return runBeadsList(ctx, "beads-list", args, false)
	case "ready":
		return runBeadsList(ctx, "beads-ready", args, true)
	case "show":
		return runBeadsShow(ctx, args)
	case "graph":
		return runBeadsGraph(ctx, args)
	case "create":
		return runBeadsCreate(ctx, args)
	case "update":
		return runBeadsUpdate(ctx, args)
	case "close":
		return runBeadsClose(ctx, args)
	case "comment":
		return runBeadsComment(ctx, args)
	case "dep":
		return runBeadsDep(ctx, args)
	case "status":
		return runBeadsStatus(ctx, args)
	case "install":
		return runBeadsInstall(ctx, args)
	case "init":
		return runBeadsInit(ctx, args)
	default:
		return nounHelp("beads", verb)
	}
}

// beadsSession chooses the target, connects and applies the target checks.
// A nil client means the caller must return code.
func beadsSession(ctx context.Context, flags beadsTargetFlags) (*client.Client, beadsChoice, int) {
	choice, err := flags.choose()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return nil, choice, 2
	}
	c, err := newClient()
	if err != nil {
		return nil, choice, die(err)
	}
	tctx, cancel := withTimeout(ctx)
	defer cancel()
	if code := prepareTarget(tctx, beadResolverFor(c), choice); code != 0 {
		return nil, choice, code
	}
	return c, choice, 0
}

// beadsEnvelope is the --json answer of an operation: the daemon's result,
// which names project and beads_dir, plus how the target was chosen.
type beadsEnvelope struct {
	*api.BeadsResult
	ResolvedFrom string `json:"resolved_from"`
}

// beadsListEnvelope always carries `issues`, an empty array included.
type beadsListEnvelope struct {
	*api.BeadsResult
	ResolvedFrom string           `json:"resolved_from"`
	Issues       []api.BeadsIssue `json:"issues"`
}

// beadsHeader is the first line of every markdown answer: which project
// answered, and with which prefix.
func beadsHeader(project, repo, beadsDir, prefix string, workspaces []api.BeadsWorkspace) string {
	who := "project `" + project + "`"
	if project == "" {
		who = "repository `" + repo + "`"
	}
	if len(workspaces) > 1 {
		parts := make([]string, len(workspaces))
		for i, w := range workspaces {
			parts[i] = fmt.Sprintf("%s (prefix `%s`)", w.Repo, w.Prefix)
		}
		return fmt.Sprintf("Beads — %s · %d workspaces: %s  \n\n", who, len(workspaces), strings.Join(parts, ", "))
	}
	s := "Beads — " + who
	if prefix != "" {
		s += " (prefix `" + prefix + "`)"
	}
	if beadsDir != "" {
		s += " · `" + beadsDir + "`"
	}
	return s + "  \n\n"
}

func resultHeader(r *api.BeadsResult) string {
	return beadsHeader(r.Project, r.Repo, r.BeadsDir, r.Prefix, r.Workspaces)
}

// fmtBeadRow renders one issue of a listing.
func fmtBeadRow(issue api.BeadsIssue) string {
	row := fmt.Sprintf("- `%s` P%d `%s` %s — %s", issue.ID, issue.Priority, issue.Status, issue.IssueType, issue.Title)
	if issue.Repo != "" {
		row += " [" + issue.Repo + "]"
	}
	if issue.Assignee != "" {
		row += " (" + issue.Assignee + ")"
	}
	return row + "\n"
}

// fmtBead renders one issue as a markdown section.
func fmtBead(issue api.BeadsIssue) string {
	s := fmt.Sprintf("### %s — %s\n\n", issue.ID, issue.Title)
	s += fmt.Sprintf("Type: `%s` | Priority: `P%d` | Status: `%s`  \n", issue.IssueType, issue.Priority, issue.Status)
	if issue.Repo != "" {
		s += fmt.Sprintf("Repo: %s  \n", issue.Repo)
	}
	if issue.Assignee != "" {
		s += fmt.Sprintf("Assignee: %s  \n", issue.Assignee)
	}
	if len(issue.Labels) > 0 {
		labels := make([]string, len(issue.Labels))
		for i, l := range issue.Labels {
			labels[i] = "`" + l + "`"
		}
		s += fmt.Sprintf("Labels: %s  \n", strings.Join(labels, ", "))
	}
	if issue.CloseReason != "" {
		s += fmt.Sprintf("Close reason: %s  \n", issue.CloseReason)
	}
	section := func(title, body string) {
		if body != "" {
			s += fmt.Sprintf("\n#### %s\n\n%s\n", title, body)
		}
	}
	section("Description", issue.Description)
	section("Acceptance criteria", issue.AcceptanceCriteria)
	section("Design", issue.Design)
	section("Notes", issue.Notes)
	if len(issue.Dependencies) > 0 {
		s += "\n#### Dependencies\n\n"
		for _, d := range issue.Dependencies {
			s += fmt.Sprintf("- `%s` %s", d.TargetID(), d.Kind())
			if d.Status != "" {
				s += fmt.Sprintf(" `%s` — %s", d.Status, d.Title)
			}
			s += "\n"
		}
	}
	if len(issue.Comments) > 0 {
		s += "\n#### Comments\n\n"
		for _, c := range issue.Comments {
			when := ""
			if c.CreatedAt != nil {
				when = " (" + c.CreatedAt.Format("2006-01-02 15:04") + ")"
			}
			s += fmt.Sprintf("- **%s**%s: %s\n", c.Author, when, strings.ReplaceAll(c.Text, "\n", "\n  "))
		}
	}
	return s
}

func runBeadsList(ctx context.Context, name string, args []string, ready bool) int {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	target := addBeadsTargetFlags(fs)
	var filter api.BeadsListFilter
	if !ready {
		fs.StringVar(&filter.Status, "status", "", "filter by status: open, in_progress, blocked, deferred, closed")
		fs.StringVar(&filter.Priority, "priority", "", "filter by priority: 0-4 or P0-P4")
	}
	var labels idListFlag
	fs.Var(&labels, "label", "filter by label; all must match (repeatable, or comma-separated)")
	fs.StringVar(&filter.Assignee, "assignee", "", "filter by assignee")
	limit := fs.Int("limit", 0, "maximum issues per workspace (not given: bd's default; 0: no limit)")
	if code, done := parseArgs(fs, args); done {
		return code
	}
	filter.Labels = labels
	if flagTyped(fs, "limit") {
		switch {
		case *limit < 0:
			fmt.Fprintln(os.Stderr, "error: --limit must be 0 or more")
			return 2
		case *limit == 0:
			filter.Limit = -1
		default:
			filter.Limit = *limit
		}
	}
	c, choice, code := beadsSession(ctx, target)
	if c == nil {
		return code
	}
	tctx, cancel := withTimeout(ctx)
	defer cancel()
	req := api.BeadsListRequest{BeadsTarget: choice.target, Filter: filter}
	call, title := c.BeadsList, "Issues"
	if ready {
		call, title = c.BeadsReady, "Ready issues"
	}
	res, err := call(tctx, req)
	if err != nil {
		return die(err)
	}
	if globals.json {
		issues := res.Issues
		if issues == nil {
			issues = []api.BeadsIssue{}
		}
		return printJSON(beadsListEnvelope{BeadsResult: res, ResolvedFrom: choice.from, Issues: issues})
	}
	return renderMarkdown(fmtBeadList(title, res))
}

func fmtBeadList(title string, res *api.BeadsResult) string {
	md := resultHeader(res) + fmt.Sprintf("## %s (%d)\n\n", title, len(res.Issues))
	if len(res.Issues) == 0 {
		return md + "_No issues._\n"
	}
	for _, issue := range res.Issues {
		md += fmtBeadRow(issue)
	}
	return md
}

func runBeadsShow(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("beads-show", flag.ContinueOnError)
	target := addBeadsTargetFlags(fs)
	id := fs.String("id", "", "issue ID (required)")
	if code, done := parseArgs(fs, args); done {
		return code
	}
	if *id == "" {
		fmt.Fprintln(os.Stderr, "error: --id is required")
		return 2
	}
	c, choice, code := beadsSession(ctx, target)
	if c == nil {
		return code
	}
	tctx, cancel := withTimeout(ctx)
	defer cancel()
	res, err := c.BeadsShow(tctx, api.BeadsIssueRequest{BeadsTarget: choice.target, ID: *id})
	if err != nil {
		return die(err)
	}
	if globals.json {
		return printJSON(beadsEnvelope{BeadsResult: res, ResolvedFrom: choice.from})
	}
	md := resultHeader(res)
	if res.Issue != nil {
		md += fmtBead(*res.Issue)
	}
	return renderMarkdown(md)
}
