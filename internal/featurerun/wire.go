package featurerun

// What the feature verbs take and answer, daemon to client (sections 3.2,
// 3.4, 3.7 and 3.8). The CLI adds resolved_from.

import "gitlab.com/tanevanwifferen1/singularity/internal/beads"

// StartOptions is what `feature start` takes besides its target project.
type StartOptions struct {
	Target string `json:"target"`
	// Branch is the run's branch; empty means DefaultBranch.
	Branch string `json:"branch,omitempty"`
	// BaseDir is where the worktrees go, as for `workflows create`.
	BaseDir string `json:"base_dir,omitempty"`
	// Rules is the text of --rules-file.
	Rules     string `json:"rules,omitempty"`
	NoOverlap bool   `json:"no_overlap,omitempty"`
	// AutoLand makes the daemon land the run by itself when it is
	// ready_to_land.
	AutoLand bool `json:"auto_land,omitempty"`
}

// Info is the run of an answer.
type Info struct {
	ID           string          `json:"id"`
	Project      string          `json:"project"`
	Target       string          `json:"target"`
	State        State           `json:"state"`
	Branch       string          `json:"branch"`
	WorkflowDir  string          `json:"workflow_dir"`
	Slot         *int            `json:"slot"`
	Base         map[string]Base `json:"base"`
	Settings     *Settings       `json:"settings,omitempty"`
	Runtime      *Runtime        `json:"runtime,omitempty"`
	ScopeError   string          `json:"scope_error,omitempty"`
	ReleaseError string          `json:"release_error,omitempty"`
	// Land is the last land of the run.
	Land *Land `json:"land,omitempty"`
	// DefaultMoved counts, per repo, the commits of the default branch that
	// the run's branch does not have. Only `feature status` sets it.
	DefaultMoved map[string]int `json:"default_moved,omitempty"`
}

// Info is the answer's view of a run.
func (r *Run) Info() Info {
	return Info{ID: r.ID, Project: r.Project, Target: r.Target, State: r.State, Branch: r.Branch,
		WorkflowDir: r.WorkflowDir, Slot: r.Slot, Base: r.Base, Settings: r.Settings, Runtime: r.Runtime,
		ScopeError:   r.ScopeError,
		ReleaseError: r.ReleaseError, Land: r.Land}
}

// NotClaimed is a bead of the scope that a start did not claim.
type NotClaimed struct {
	Bead string `json:"bead"`
	Why  string `json:"why"`
}

// StartResult is the answer to `feature start`.
type StartResult struct {
	Project    string               `json:"project"`
	BeadsDir   string               `json:"beads_dir"`
	Run        Info                 `json:"run"`
	Claimed    []string             `json:"claimed"`
	NotClaimed []NotClaimed         `json:"not_claimed"`
	Warnings   []beads.GraphWarning `json:"warnings"`
}

// StatusBead is a bead of a graph with what the run knows about it.
type StatusBead struct {
	beads.GraphBead
	Flow    string            `json:"flow,omitempty"`
	Commits map[string]string `json:"commits,omitempty"`
	AddedBy string            `json:"added_by,omitempty"`
	Note    string            `json:"note,omitempty"`
}

// FlowInfo is one flow of a run.
type FlowInfo struct {
	ID           string   `json:"id"`
	BeadIDs      []string `json:"bead_ids"`
	State        string   `json:"state"`
	Rounds       int      `json:"rounds"`
	CommitTaskID string   `json:"commit_task_id,omitempty"`
	CommitState  string   `json:"commit_state,omitempty"`
	// Settled says that the flow has ended and what that means for its
	// beads is written.
	Settled bool `json:"settled"`
}

// The outcomes of `feature wait` (section 3.5). Pending is the daemon's
// answer while there is something to wait for; the CLI turns it into
// timeout when the time is up.
const (
	WaitPending      = "pending"
	WaitIdle         = "idle"
	WaitFlowFailed   = "flow_failed"
	WaitWaitingHuman = "waiting_human"
)

// Question is a task of a flow that waits for an answer.
type Question struct {
	TaskID   string `json:"task_id"`
	Title    string `json:"title"`
	Question string `json:"question"`
}

// ProgressResult is where the current flow of a run is: what `feature wait`
// polls.
type ProgressResult struct {
	Project  string `json:"project"`
	BeadsDir string `json:"beads_dir"`
	Run      Info   `json:"run"`
	Outcome  string `json:"outcome"`
	// Flow is the run's live flow, or else the last one to end; null when
	// the run has had none.
	Flow *FlowInfo `json:"flow"`
	// Waiting are the questions of a waiting_human outcome.
	Waiting []Question `json:"waiting"`
	// Reason says why a flow failed, or what is still awaited.
	Reason string `json:"reason,omitempty"`
	// Next is set when the outcome is not pending and the scope could be
	// computed.
	Next *Next `json:"next"`
}

// Next lists the beads an orchestrator looks at to choose its next step.
type Next struct {
	Ready         []string `json:"ready"`
	NeedsDecision []string `json:"needs_decision"`
	BlockedByRun  []string `json:"blocked_by_run"`
	Failed        []string `json:"failed"`
}

// StatusResult is the answer to `feature status`: the graph of the run's
// target with the run's own states, plus the run.
type StatusResult struct {
	Project  string               `json:"project"`
	BeadsDir string               `json:"beads_dir"`
	Target   string               `json:"target"`
	Run      Info                 `json:"run"`
	Beads    []StatusBead         `json:"beads"`
	Layers   [][]string           `json:"layers"`
	Edges    []beads.GraphEdge    `json:"edges"`
	Overlaps []beads.GraphOverlap `json:"overlaps"`
	Warnings []beads.GraphWarning `json:"warnings"`
	Counts   beads.GraphCounts    `json:"counts"`
	Flows    []FlowInfo           `json:"flows"`
	Next     Next                 `json:"next"`
	ScopeLog []ScopeChange        `json:"scope_log"`
	Progress Progress             `json:"progress"`
}

// ListEntry is one run of `feature list`.
type ListEntry struct {
	ID       string   `json:"id"`
	Project  string   `json:"project"`
	Target   string   `json:"target"`
	State    State    `json:"state"`
	Branch   string   `json:"branch"`
	Progress Progress `json:"progress"`
	// Counts are the states of the beads of the scope, as of the last
	// time it was computed; absent until then.
	Counts   *beads.GraphCounts `json:"counts,omitempty"`
	LiveFlow string             `json:"live_flow"`
}

// ListResult is the answer to `feature list`. Project is the filter, and
// BeadsDir is set when every listed run has the same one.
type ListResult struct {
	Project  string      `json:"project"`
	BeadsDir string      `json:"beads_dir"`
	Runs     []ListEntry `json:"runs"`
}

// LeftBead is a bead an abandon did not change, because the run no longer
// held it.
type LeftBead struct {
	Bead string `json:"bead"`
	Why  string `json:"why"`
}

// AbandonResult is the answer to `feature abandon`.
type AbandonResult struct {
	Project  string `json:"project"`
	BeadsDir string `json:"beads_dir"`
	Run      Info   `json:"run"`
	// Released are the beads that have their prior status again.
	Released []string   `json:"released"`
	Left     []LeftBead `json:"left"`
	// WorkflowRemoved says that the branch and the worktrees are gone.
	// While they are kept, RemoveCommand removes them.
	WorkflowRemoved bool   `json:"workflow_removed"`
	RemoveCommand   string `json:"remove_command,omitempty"`
	WorkflowError   string `json:"workflow_error,omitempty"`
	// Warnings are things that went wrong after the claims were released.
	Warnings []string `json:"warnings"`
}
