package service

import (
	"context"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
)

// Beads DTOs, aliased from internal/beads the way the Jira ones alias
// internal/jira: the types carry bd's own snake_case tags.
type (
	// BeadsIssue is one beads issue.
	BeadsIssue = beads.Issue
	// BeadsDependency is one dependency edge of an issue.
	BeadsDependency = beads.Dependency
	// BeadsComment is one comment on an issue.
	BeadsComment = beads.Comment
	// BeadsState is ready, not_initialized or not_installed.
	BeadsState = beads.State
	// BeadsWorkspace is one beads database.
	BeadsWorkspace = beads.Workspace
	// BeadsResolution says where a target's beads are and their state.
	BeadsResolution = beads.Resolution
	// BeadsProjectState is a project's state plus issue counts.
	BeadsProjectState = beads.ProjectState
	// BeadsStatus is the answer to `singl beads status`.
	BeadsStatus = beads.Status
	// BeadsCounts is issue counts by status.
	BeadsCounts = beads.Counts
	// BeadsResult is the answer to an operation on issues.
	BeadsResult = beads.Result
	// BeadsListFilter narrows list and ready.
	BeadsListFilter = beads.ListFilter
	// BeadsCreateSpec describes a new issue.
	BeadsCreateSpec = beads.CreateSpec
	// BeadsUpdateSpec changes an issue.
	BeadsUpdateSpec = beads.UpdateSpec
	// BeadsInitPlan is what initialising would run.
	BeadsInitPlan = beads.InitPlan
	// BeadsInitResult is the answer to init.
	BeadsInitResult = beads.InitResult
	// BeadsInstallPlan is how bd or bv would be installed.
	BeadsInstallPlan = beads.InstallPlan
	// BeadsGraph is a target bead with every bead it needs.
	BeadsGraph = beads.Graph
	// BeadsGraphBead is one bead of a graph.
	BeadsGraphBead = beads.GraphBead
	// BeadsGraphOptions narrows what a graph shows.
	BeadsGraphOptions = beads.GraphOptions
	// BeadsGraphCounts counts the beads of a graph by state.
	BeadsGraphCounts = beads.GraphCounts
)

// BeadsState and tool values mirroring internal/beads.
const (
	BeadsReady          = beads.StateReady
	BeadsNotInitialized = beads.StateNotInitialized
	BeadsNotInstalled   = beads.StateNotInstalled

	BeadsToolBd = beads.ToolBd
	BeadsToolBv = beads.ToolBv
)

// The states of a bead in a graph, mirroring internal/beads; the last four
// only a feature run gives.
const (
	BeadsGraphClosed        = beads.GraphClosed
	BeadsGraphWaiting       = beads.GraphWaiting
	BeadsGraphReady         = beads.GraphReady
	BeadsGraphNeedsDecision = beads.GraphNeedsDecision
	BeadsGraphBlockedByRun  = beads.GraphBlockedByRun
	BeadsGraphHeld          = beads.GraphHeld
	BeadsGraphInFlow        = beads.GraphInFlow
	BeadsGraphDoneOnBranch  = beads.GraphDoneOnBranch
	BeadsGraphFailed        = beads.GraphFailed
	BeadsGraphLanded        = beads.GraphLanded
)

// BeadsRunTag is the feature run that holds an issue and the state it
// wrote on the issue (its singl.state metadata), or "" and "".
func BeadsRunTag(issue *BeadsIssue) (run, state string) {
	run = beads.RunHolding(issue)
	if run == "" {
		return "", ""
	}
	return run, issue.Metadata.String(beads.MetaState)
}

// PlanBeadsInstall says how bd or bv would be installed on THIS host.
// Installing runs on the client, which has the user's terminal, so this is
// not a daemon call. Views reach internal/beads through here.
func PlanBeadsInstall(tool string, lookPath func(string) (string, error)) (BeadsInstallPlan, error) {
	return beads.PlanInstall(tool, lookPath)
}

// FindBeadsViewer locates the bv executable on this host.
func FindBeadsViewer(lookPath func(string) (string, error)) (string, bool) {
	return beads.FindBv(lookPath)
}

// BeadsTarget names whose beads an operation is about: a project (handle or
// key), an absolute repository or worktree path, or both, in which case the
// path must belong to the project. There is no default target: the daemon
// keeps no "current repository" for beads.
type BeadsTarget struct {
	Project ProjectHandle `json:"project,omitempty"`
	Repo    string        `json:"repo,omitempty"`
}

// BeadsService covers the beads issue tracker. The daemon shells out to
// `bd --json` in the resolved workspace.
//
// Operations on issues need a ready workspace and otherwise return
// ErrBeadsNotInstalled or ErrBeadsNotInitialized, with the next command to
// run in the message. A failing bd is ErrBeadsFailed with bd's stderr, and
// an unknown issue is ErrNotFound. Resolve, ResolvePath, States and Status
// never fail merely because beads is not ready: reporting that is their job.
type BeadsService interface {
	// Resolve says where the target's beads are and in what state.
	Resolve(ctx context.Context, target BeadsTarget) (*BeadsResolution, error)

	// ResolvePath maps a directory (repo, worktree or workflow directory)
	// to its project and that project's beads.
	ResolvePath(ctx context.Context, path string) (*BeadsResolution, error)

	// States reports every configured project's state and counts.
	States(ctx context.Context) ([]BeadsProjectState, error)

	// Status reports the bd and bv installations, the target's workspaces
	// and its issue counts.
	Status(ctx context.Context, target BeadsTarget) (*BeadsStatus, error)

	// List and Ready merge the target's workspaces; every issue carries
	// the repo it came from when it came from a repo.
	List(ctx context.Context, target BeadsTarget, filter BeadsListFilter) (*BeadsResult, error)
	Ready(ctx context.Context, target BeadsTarget, filter BeadsListFilter) (*BeadsResult, error)

	// Show returns one issue with its dependencies and comments. With
	// several workspaces the issue ID's prefix picks the one.
	Show(ctx context.Context, target BeadsTarget, id string) (*BeadsResult, error)

	// Graph returns the target bead and every bead it needs, in layers,
	// with a state each. It changes nothing. A dependency cycle among them
	// is ErrConflict, with the cycle in the message.
	Graph(ctx context.Context, target BeadsTarget, id string, opts BeadsGraphOptions) (*BeadsGraph, error)

	// Create files an issue. repoName picks the workspace when several
	// contribute and the target names no repo.
	Create(ctx context.Context, target BeadsTarget, spec BeadsCreateSpec, repoName string) (*BeadsResult, error)

	Update(ctx context.Context, target BeadsTarget, id string, spec BeadsUpdateSpec) (*BeadsResult, error)

	// Close closes an issue. bd refuses to close one that another actor
	// holds (singularity holds the beads of its flows) unless force is set.
	Close(ctx context.Context, target BeadsTarget, id, reason string, force bool) (*BeadsResult, error)

	Comment(ctx context.Context, target BeadsTarget, id, body string) (*BeadsResult, error)
	DepAdd(ctx context.Context, target BeadsTarget, id, dependsOn, kind string) (*BeadsResult, error)
	DepRemove(ctx context.Context, target BeadsTarget, id, dependsOn string) (*BeadsResult, error)

	// Export brings .beads/issues.jsonl up to date for the bv viewer.
	Export(ctx context.Context, target BeadsTarget, repoName string) (*BeadsResult, error)

	// Init plans `bd init` in the target's main repository root, and runs
	// it only when run is true.
	Init(ctx context.Context, target BeadsTarget, prefix string, run bool) (*BeadsInitResult, error)

	// Refresh drops cached probe results, after a client installed bd or
	// anything else changed behind the daemon's back. An empty target
	// drops everything.
	Refresh(ctx context.Context, target BeadsTarget) error
}
