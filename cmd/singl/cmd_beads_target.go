package main

// Which project a beads command means. One orchestrator often drives many
// projects at once, so the project is addressed explicitly: --project or
// --repo. The cwd fallback stays for a human at a terminal, and warns when
// something that is not a terminal relies on it.
//
// The same file holds the --bead checks of `flow start` and `queue add`.

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
	"gitlab.com/tanevanwifferen1/singularity/internal/client"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// Where a beads target came from, the resolved_from field of every answer.
const (
	fromFlag   = "flag"
	fromEnv    = "env"
	fromConfig = "config"
	fromCwd    = "cwd"
)

type beadsTargetFlags struct {
	project *string
	repo    *string
}

func addBeadsTargetFlags(fs *flag.FlagSet) beadsTargetFlags {
	return beadsTargetFlags{
		project: fs.String("project", "", "project handle or key (pass this or --repo; the cwd fallback is for humans)"),
		repo:    fs.String("repo", "", "repository or worktree path (default: --repo, SINGL_REPO, .singl.json, cwd git root)"),
	}
}

// beadsChoice is the target a command names and how it named it.
type beadsChoice struct {
	target api.BeadsTarget
	from   string
}

func absPath(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// choose applies the precedence: --project or a --repo flag (verb or
// global), then SINGL_REPO, then .singl.json, then the cwd's git root. An
// explicit --project ignores every fallback.
func (f beadsTargetFlags) choose() (beadsChoice, error) {
	project, repo := *f.project, *f.repo
	if repo == "" && globals.repoSource == fromFlag {
		repo = globals.repo
	}
	if project != "" || repo != "" {
		return beadsChoice{
			target: api.BeadsTarget{Project: service.ProjectHandle(project), Repo: absPath(repo)},
			from:   fromFlag,
		}, nil
	}
	if globals.repo == "" {
		return beadsChoice{}, fmt.Errorf("no target: pass --project <handle> (see `singl project list`) or --repo <path>")
	}
	from := globals.repoSource
	if from == "" {
		from = fromCwd
	}
	return beadsChoice{target: api.BeadsTarget{Repo: absPath(globals.repo)}, from: from}, nil
}

// projectHandle normalises a handle or a bare key to the handle.
func projectHandle(p string) string {
	if p == "" {
		return ""
	}
	return "proj-" + strings.TrimPrefix(p, "proj-")
}

func ownsPath(res *api.BeadsResolution, project string) bool {
	want := projectHandle(project)
	for _, owner := range res.Owners {
		if owner == want {
			return true
		}
	}
	return false
}

func describeOwner(res *api.BeadsResolution) string {
	if len(res.Owners) > 0 {
		return strings.Join(res.Owners, ", ")
	}
	return "no project"
}

// beadsPathResolver is (*client.Client).BeadsResolvePath's shape, a seam so
// the checks are testable without a daemon.
type beadsPathResolver func(ctx context.Context, path string) (*api.BeadsResolution, error)

// cwdWarning is the line printed when a script or agent relied on the cwd.
func cwdWarning(res *api.BeadsResolution, path string) string {
	if res.Project != "" {
		return fmt.Sprintf("warning: beads target resolved from cwd to project %s (%s); pass --project %s",
			res.Project, path, res.Project)
	}
	return fmt.Sprintf("warning: beads target resolved from cwd to repository %s; pass --repo %s", res.Repo, res.Repo)
}

// prepareTarget finishes a choice before the operation runs. It returns a
// non-zero exit code when the command must stop: 2 when --project and
// --repo name different projects. For a cwd fallback used with stdout not a
// terminal it prints the warning; the exit code is unaffected.
func prepareTarget(ctx context.Context, resolve beadsPathResolver, choice beadsChoice) int {
	t := choice.target
	explicitBoth := t.Project != "" && t.Repo != ""
	warn := choice.from == fromCwd && !isTTY
	if !explicitBoth && !warn {
		return 0
	}
	res, err := resolve(ctx, t.Repo)
	if err != nil {
		if explicitBoth {
			return die(err)
		}
		return 0 // the operation itself will report it
	}
	if explicitBoth && !ownsPath(res, string(t.Project)) {
		fmt.Fprintf(os.Stderr, "error: --project %s and --repo %s disagree: that path belongs to %s\n",
			t.Project, t.Repo, describeOwner(res))
		return 2
	}
	if warn {
		fmt.Fprintln(os.Stderr, cwdWarning(res, t.Repo))
	}
	return 0
}

// beadSource is the --bead / --project / --repo triple of `flow start` and
// `queue add`.
type beadSource struct {
	bead    *string
	project *string
	repo    *string
}

func addBeadFlags(fs *flag.FlagSet) beadSource {
	return beadSource{
		bead:    fs.String("bead", "", "beads issue ID to build the task from (looked up in the project that owns --workdir)"),
		project: fs.String("project", "", "with --bead: the project you mean; refused if it does not own --workdir"),
		repo:    fs.String("repo", "", "with --bead: the repository you mean, instead of --project"),
	}
}

// usage validates the flag combination; a non-empty answer is a usage error.
func (b beadSource) usage(jira bool) string {
	switch {
	case *b.bead != "" && jira:
		return "--bead and --jira are mutually exclusive"
	case *b.bead == "" && (*b.project != "" || *b.repo != ""):
		return "--project and --repo only apply together with --bead"
	}
	return ""
}

// checkOwner verifies that --project and --repo, when given, mean the same
// project as --workdir. The daemon looks the bead up by workdir and checks
// --project again; this check is what turns a disagreement into exit 2. A
// non-zero answer is the exit code to return.
func (b beadSource) checkOwner(ctx context.Context, resolve beadsPathResolver, workdir string) int {
	repo := *b.repo
	if repo == "" && globals.repoSource == fromFlag {
		repo = globals.repo
	}
	if *b.bead == "" || (*b.project == "" && repo == "") {
		return 0
	}
	res, err := resolve(ctx, absPath(workdir))
	if err != nil {
		return die(err)
	}
	if *b.project != "" && !ownsPath(res, *b.project) {
		return notOwner("--project "+*b.project, "--workdir "+workdir, res)
	}
	if repo == "" {
		return 0
	}
	other, err := resolve(ctx, absPath(repo))
	if err != nil {
		return die(err)
	}
	if other.Project != res.Project || other.Repo != res.Repo {
		fmt.Fprintf(os.Stderr, "error: --repo %s (%s) and --workdir %s (%s) belong to different projects\n",
			repo, projectOrRepo(other), workdir, projectOrRepo(res))
		return 2
	}
	return 0
}

// notOwner reports a project that does not own a work dir, a usage error.
func notOwner(project, workdir string, res *api.BeadsResolution) int {
	fmt.Fprintf(os.Stderr, "error: %s does not own %s, which belongs to %s\n", project, workdir, describeOwner(res))
	return 2
}

// checkBatchOwners is checkOwner for `queue add --file`, where each task
// with a bead_id names its own project and workdir.
func checkBatchOwners(ctx context.Context, resolve beadsPathResolver, specs []api.TaskSpec) int {
	for i, spec := range specs {
		if spec.BeadID == "" || spec.Project == "" {
			continue
		}
		res, err := resolve(ctx, absPath(spec.WorkDir))
		if err != nil {
			return die(err)
		}
		if !ownsPath(res, spec.Project) {
			return notOwner(fmt.Sprintf("task %d: project %s", i+1, spec.Project), "workdir "+spec.WorkDir, res)
		}
	}
	return 0
}

func projectOrRepo(res *api.BeadsResolution) string {
	if res.Project != "" {
		return res.Project
	}
	return "repository " + res.Repo
}

// beadResolverFor is the production resolver; tests replace it.
var beadResolverFor = func(c *client.Client) beadsPathResolver { return c.BeadsResolvePath }

// withBeadTag marks a flow or task label with the bead it works on.
func withBeadTag(label, beadID string) string {
	if beadID == "" {
		return label
	}
	return label + " [bead " + beadID + "]"
}

// fmtBeadLine is the Bead line of `flow show` and `queue show`.
func fmtBeadLine(beadID, beadsDir string) string {
	if beadID == "" {
		return ""
	}
	if beadsDir == "" {
		return fmt.Sprintf("Bead: %s  \n", beadID)
	}
	return fmt.Sprintf("Bead: %s (`%s`)  \n", beadID, beadsDir)
}
