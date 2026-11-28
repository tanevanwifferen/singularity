// Package featurerun is the record of a feature run
// (docs/plans/beads-feature-runs.md, section 2): the daemon object that binds
// one target bead to one workflow. It has the record, its store and the pure
// derivation of a run's view from the record and bd's data. It runs no bd and
// no git; the daemon's feature service does (internal/service/local).
package featurerun

import (
	"strconv"
	"strings"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
)

// State is a run state (section 2.5).
type State string

const (
	StateActive      State = "active"
	StateWaiting     State = "waiting"
	StateStopped     State = "stopped"
	StateReadyToLand State = "ready_to_land"
	StateLanding     State = "landing"
	StateLandFailed  State = "land_failed"
	StateLanded      State = "landed"
	StateAbandoned   State = "abandoned"
)

var states = []State{StateActive, StateWaiting, StateStopped, StateReadyToLand,
	StateLanding, StateLandFailed, StateLanded, StateAbandoned}

// Valid reports whether s is a run state.
func (s State) Valid() bool {
	for _, known := range states {
		if s == known {
			return true
		}
	}
	return false
}

// Terminal reports whether the run has ended for good.
func (s State) Terminal() bool { return s == StateLanded || s == StateAbandoned }

// Who added a bead to a run.
const (
	AddedByStart = "start"
	AddedBySweep = "sweep"
)

// The changes of the scope log.
const (
	ScopeAdded   = "added"
	ScopeRemoved = "removed"
)

// NoteCarried marks a bead that left the scope after its work was done on
// the branch: it stays in the run and lands with the branch.
const NoteCarried = "carried"

// Base is where one repo's branch was cut from.
type Base struct {
	Ref    string `json:"ref"`
	Commit string `json:"commit"`
}

// Repo is one repository of a run's workflow.
type Repo struct {
	// Path is the main checkout, Worktree the run's own.
	Path          string `json:"path"`
	Worktree      string `json:"worktree"`
	DefaultBranch string `json:"default_branch"`
}

// Prior is what a bead was before the run claimed it, for the release.
type Prior struct {
	Status   string `json:"status"`
	Assignee string `json:"assignee"`
	// Metadata is the singl.* metadata the bead had before the claim, such
	// as the note of an abandoned run about its work.
	Metadata map[string]string `json:"metadata,omitempty"`
}

// Bead is one bead of a run.
type Bead struct {
	// State is stored only for in_flow, done_on_branch, failed and landed.
	// The other states come from the graph.
	State   string            `json:"state,omitempty"`
	Flow    string            `json:"flow,omitempty"`
	Commits map[string]string `json:"commits,omitempty"`
	// Prior is set before the run claims the bead, so that no claim can
	// exist that the record does not know. A release still looks at bd
	// first: Prior alone does not say that the run holds the bead.
	Prior   *Prior    `json:"prior"`
	AddedAt time.Time `json:"added_at"`
	AddedBy string    `json:"added_by"`
	Note    string    `json:"note,omitempty"`
	// ClaimError is why the last claim of the bead failed.
	ClaimError string `json:"claim_error,omitempty"`
}

// The outcomes of a FlowResult.
const (
	// FlowMarked is an accepted flow whose commit step is done: every bead
	// the reviewer met is marked done on the branch.
	FlowMarked = "marked"
	// FlowFailed is any other end: nothing was marked done.
	FlowFailed = "failed"
)

// FlowResult is what the daemon wrote about one end of a flow of the run. It
// outlives the flow's own record.
type FlowResult struct {
	// Sig tells this end of the flow from every other one (beadsync).
	Sig     string `json:"sig"`
	Outcome string `json:"outcome"`
	// Reason says why a failed flow marked nothing.
	Reason string `json:"reason,omitempty"`
	// Flow is the flow as it ended.
	Flow FlowInfo  `json:"flow"`
	At   time.Time `json:"at"`
}

// Done reports whether the bead's work is finished on the run's branch.
func (b *Bead) Done() bool {
	return b != nil && (b.State == stateDoneOnBranch || b.State == stateLanded)
}

// ScopeChange is one bead that joined or left the scope after the start.
type ScopeChange struct {
	At     time.Time `json:"at"`
	Bead   string    `json:"bead"`
	Change string    `json:"change"`
}

// Progress counts the beads that are the run's own work.
type Progress struct {
	Done  int `json:"done"`
	Total int `json:"total"`
}

// Run is one feature run, as stored.
type Run struct {
	ID      string `json:"id"`
	Project string `json:"project"`
	Target  string `json:"target"`
	// BeadsDir is the bd workspace of the target, fixed at start.
	BeadsDir    string `json:"beads_dir"`
	Branch      string `json:"branch"`
	WorkflowDir string `json:"workflow_dir"`
	// Repos are the repositories of the workflow.
	Repos map[string]Repo `json:"repos"`
	Base  map[string]Base `json:"base"`
	// Slot is the runtime slot; null while a project has no runtime slots.
	Slot *int `json:"slot"`
	// Runtime is the runtime of the run, fixed at its start; nil when the
	// project had no runtime block then.
	Runtime *Runtime         `json:"runtime,omitempty"`
	State   State            `json:"state"`
	Beads   map[string]*Bead `json:"beads"`
	Flows   []string         `json:"flows"`
	// FlowResults holds, per flow, the last end that was written.
	FlowResults map[string]*FlowResult `json:"flow_results,omitempty"`
	// LastFlow is the flow that went to work last: it was started, or set
	// going again. A run's flows work one at a time, so it is also the last
	// to end. Read it with LastWorker.
	LastFlow string `json:"last_flow,omitempty"`
	// WorkBases says, for a flow that was set going again after another one
	// had worked, where its commits are counted from: what is on the branch
	// before that is not known to be its own.
	WorkBases map[string]WorkBase `json:"work_bases,omitempty"`
	ScopeLog  []ScopeChange       `json:"scope_log"`
	// Rules is the run-level house rules text.
	Rules string `json:"rules,omitempty"`
	// Settings are copied from the project's config at the start; a run
	// from before they existed has none.
	Settings *Settings `json:"settings,omitempty"`
	// Land is the last land of the run.
	Land *Land `json:"land,omitempty"`
	// ScopeError is why the scope cannot be computed, such as a cycle.
	ScopeError string `json:"scope_error,omitempty"`
	// Releasing is set while an abandon, or the undo of a failed start, has
	// claims it could not release. The sweep then claims nothing.
	Releasing    bool   `json:"releasing,omitempty"`
	ReleaseError string `json:"release_error,omitempty"`
	// Progress is as of the last time the scope was computed, and so are
	// Counts, the states of the beads of the scope; a run from before M6
	// has none until then.
	Progress  Progress           `json:"progress"`
	Counts    *beads.GraphCounts `json:"counts,omitempty"`
	CreatedAt time.Time          `json:"created_at"`
	EndedAt   *time.Time         `json:"ended_at,omitempty"`
}

// WorkBase is a point that the commits of a flow are counted from.
type WorkBase struct {
	Since time.Time `json:"since"`
	// Heads is the HEAD of each worktree at that point, by repo name.
	Heads map[string]string `json:"heads"`
}

// LastWorker is the flow that went to work last, or "". No other flow of the
// run has worked since it did.
func (r *Run) LastWorker() string {
	if r.LastFlow != "" || len(r.Flows) == 0 {
		return r.LastFlow
	}
	return r.Flows[len(r.Flows)-1]
}

// Dirs are the directories of the run's workflow.
func (r *Run) Dirs() []string {
	out := []string{r.WorkflowDir}
	for _, repo := range r.Repos {
		out = append(out, repo.Worktree)
	}
	return out
}

const idPrefix = "fr"

// idSeq is the number of a run ID, or 0 for anything else.
func idSeq(id string) int {
	digits, ok := strings.CutPrefix(id, idPrefix)
	if !ok {
		return 0
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n < 0 {
		return 0
	}
	return n
}
