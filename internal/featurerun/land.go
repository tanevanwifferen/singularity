package featurerun

// The land of a run (plan section 3.6): what `feature land` takes and
// answers, and the record of the last land on the run. The record is saved
// before each step that changes something, so that a daemon that stops in
// the middle of a land finds where it was.

import "time"

// LandOutcome is how a land ended.
type LandOutcome string

// The outcomes of a land. Only landed and would_land are a success.
const (
	LandLanded    LandOutcome = "landed"
	LandWouldLand LandOutcome = "would_land"
	LandRefused   LandOutcome = "refused"
	LandConflict  LandOutcome = "conflict"
	// LandHookFailed: a pre-land hook found a problem on the updated
	// branch. No repo was merged.
	LandHookFailed LandOutcome = "hook_failed"
	// LandCheckFailed: the check command failed on the updated branch.
	LandCheckFailed LandOutcome = "check_failed"
	// LandMergeFailed: a merge into the default branch failed, and no repo
	// was merged.
	LandMergeFailed LandOutcome = "merge_failed"
	// LandDefaultMoved: the default branch moved after the update, so the
	// check did not test what would be merged. No repo was merged.
	LandDefaultMoved LandOutcome = "default_moved"
	// LandBranchMoved: the run's branch got a commit after the update, so
	// the check did not test what would be merged. No repo was merged.
	LandBranchMoved LandOutcome = "branch_moved"
	// LandPartial: some repos are merged and some are not. A new land
	// merges the rest.
	LandPartial LandOutcome = "partial"
	// LandPushFailed: everything is merged, but a push to origin failed. A
	// new land pushes the rest, then closes.
	LandPushFailed LandOutcome = "push_failed"
	// LandCloseFailed: everything is merged (and pushed, when the project
	// pushes), but the close of the beads failed. A new land closes the
	// rest.
	LandCloseFailed LandOutcome = "close_failed"
	// LandInterrupted: the daemon stopped during the land, before anything
	// was merged.
	LandInterrupted LandOutcome = "interrupted"
	// LandRunning is the outcome while the land runs.
	LandRunning LandOutcome = "running"
)

// Success reports whether the outcome is a success.
func (o LandOutcome) Success() bool { return o == LandLanded || o == LandWouldLand }

// The steps of a land, in order. The phase of a land is the step it is in or
// stopped in.
const (
	LandPhaseUpdate  = "update"
	LandPhaseHooks   = "hooks"
	LandPhaseCheck   = "check"
	LandPhaseMerge   = "merge"
	LandPhasePush    = "push"
	LandPhaseClose   = "close"
	LandPhaseCleanup = "cleanup"
	LandPhaseDone    = "done"
)

// The update results of a repo.
const (
	// UpdateNone: the branch has no commits that the default branch lacks,
	// so the repo has nothing to land and is skipped.
	UpdateNone = "no_commits"
	// UpdateUpToDate: the branch has the default branch already.
	UpdateUpToDate = "up_to_date"
	// UpdateWouldMerge: a dry run found that the update merges cleanly.
	UpdateWouldMerge = "would_merge"
	// UpdateMerging: the update merge has started in the worktree.
	UpdateMerging = "merging"
	// UpdateMerged: the default branch is merged into the branch.
	UpdateMerged = "merged"
	// UpdateConflict: the merge would conflict; nothing was changed.
	UpdateConflict = "conflict"
)

// LandMerge is the merge of one repo into its default branch.
type LandMerge struct {
	Style string `json:"style"`
	// Commit is the new tip of the default branch, recorded before the ref
	// moves; Merged says that it moved.
	Commit        string `json:"commit,omitempty"`
	DefaultBefore string `json:"default_before"`
	// Feature is the tip of the branch that was merged.
	Feature string `json:"feature,omitempty"`
	// CheckedOut is the worktree that has the default branch checked out,
	// where the merge moves the files too; empty when none has.
	CheckedOut string `json:"checked_out,omitempty"`
	Merged     bool   `json:"merged"`
}

// LandRepo is one repo of a land.
type LandRepo struct {
	// BaseRef is the default branch that the feature lands in.
	BaseRef      string   `json:"base_ref"`
	Update       string   `json:"update,omitempty"`
	UpdateCommit string   `json:"update_commit,omitempty"`
	Conflicts    []string `json:"conflicts,omitempty"`
	// DefaultAtUpdate is the tip of the default branch that the update
	// brought in; the merge is refused when the default branch moved since.
	DefaultAtUpdate string `json:"default_at_update,omitempty"`
	// FeatureAtUpdate is the tip of the run's branch before the update.
	FeatureAtUpdate string `json:"feature_at_update,omitempty"`
	// Checked is the tip of the run's branch when the check started (after
	// the update); the merge is refused when the branch moved since.
	Checked string `json:"checked,omitempty"`
	// Hooks are the pre-land hooks of this repo, in order; a dry run lists
	// them as planned.
	Hooks []LandHookResult `json:"hooks,omitempty"`
	Merge *LandMerge       `json:"merge,omitempty"`
	// Pushed says that the merged default branch is on origin.
	Pushed    bool   `json:"pushed"`
	PushError string `json:"push_error,omitempty"`
	Error     string `json:"error,omitempty"`
}

// LandHookResult is one pre-land hook in one repo.
type LandHookResult struct {
	Name string `json:"name"`
	// Kind is "run" or the builtin's name.
	Kind string `json:"kind"`
	// Planned is set by a dry run: the hook would run.
	Planned      bool    `json:"planned,omitempty"`
	Exit         int     `json:"exit"`
	TimedOut     bool    `json:"timed_out,omitempty"`
	DurationSecs float64 `json:"duration_secs"`
	// Output is the end of the output, on a failure.
	Output string `json:"output,omitempty"`
	// Changed are the worktree's paths that the hook changed, as git status
	// --porcelain shows them. A hook only detects, so a change fails it.
	Changed []string `json:"changed,omitempty"`
	// Moved are the worktrees whose HEAD the hook moved: it committed,
	// reset or checked out. That fails it too, and a land refuses to merge
	// the commits it made (HeadMove.Commits) while the branch has them.
	Moved []HeadMove `json:"moved,omitempty"`
}

// HeadMove is a worktree whose HEAD a hook moved.
type HeadMove struct {
	Repo string `json:"repo"`
	// Before and After are "<branch>@<commit>", or "(detached)@<commit>".
	Before string `json:"before"`
	After  string `json:"after"`
	// BeforeCommit is the commit HEAD was at before the hook.
	BeforeCommit string `json:"before_commit"`
	// Commits are the commits that After has and Before has not, newest
	// first: what the hook put there, which nobody reviewed.
	Commits []string `json:"commits,omitempty"`
}

// Failed reports whether the hook ran and found a problem.
func (h LandHookResult) Failed() bool {
	return !h.Planned && (h.Exit != 0 || h.TimedOut || len(h.Changed) > 0 || len(h.Moved) > 0)
}

// Lands reports whether the repo has something to merge.
func (r *LandRepo) Lands() bool { return r.Update != UpdateNone }

// LandCheck is the check command of a land.
type LandCheck struct {
	Command string `json:"command"`
	// Skipped is set for --no-check.
	Skipped bool `json:"skipped,omitempty"`
	// Planned is set by a dry run: the check would run, and has not.
	Planned      bool    `json:"planned,omitempty"`
	Exit         int     `json:"exit"`
	TimedOut     bool    `json:"timed_out,omitempty"`
	DurationSecs float64 `json:"duration_secs"`
	// Output is the end of the output, on a failure.
	Output string `json:"output,omitempty"`
}

// Land is the record of the last land of a run.
type Land struct {
	Attempt int         `json:"attempt"`
	Outcome LandOutcome `json:"outcome"`
	Phase   string      `json:"phase"`
	Error   string      `json:"error,omitempty"`
	// MergeStyle is the style this land merges with.
	MergeStyle   string               `json:"merge_style"`
	Repos        map[string]*LandRepo `json:"repos"`
	Check        *LandCheck           `json:"check"`
	CloseOrder   []string             `json:"close_order"`
	Closed       []string             `json:"closed"`
	KeepWorkflow bool                 `json:"keep_workflow,omitempty"`
	// Push says that this land pushes what it merged (land.push).
	Push bool `json:"push,omitempty"`
	// Auto says that the daemon started this land by itself (land.auto).
	Auto bool `json:"auto,omitempty"`
	// WorkflowRemoved says that the cleanup removed the branch and the
	// worktrees; WorkflowError why it did not.
	WorkflowRemoved bool       `json:"workflow_removed"`
	WorkflowError   string     `json:"workflow_error,omitempty"`
	StartedAt       time.Time  `json:"started_at"`
	EndedAt         *time.Time `json:"ended_at,omitempty"`
}

// Merged reports whether every repo that lands is merged into its default
// branch.
func (l *Land) Merged() bool {
	for _, repo := range l.Repos {
		if repo.Lands() && (repo.Merge == nil || !repo.Merge.Merged) {
			return false
		}
	}
	return true
}

// AnyMerged reports whether some repo is merged.
func (l *Land) AnyMerged() bool {
	for _, repo := range l.Repos {
		if repo.Merge != nil && repo.Merge.Merged {
			return true
		}
	}
	return false
}

// LandWorker is what a run's LastFlow says while a land commits to the
// branch: the merge of its update step is the work of no flow (note 67).
const LandWorker = "land"

// Settings are what a run copies from the project's feature_runs config at
// its start (plan section 5.2).
type Settings struct {
	MergeStyle string `json:"merge_style,omitempty"`
	// AutoLand is `feature start --auto-land`: the daemon lands the run by
	// itself when it is ready_to_land, as with the project's land.auto.
	AutoLand bool `json:"auto_land,omitempty"`
}

// LandOptions is what `feature land` takes.
type LandOptions struct {
	DryRun       bool `json:"dry_run,omitempty"`
	KeepWorkflow bool `json:"keep_workflow,omitempty"`
	NoCheck      bool `json:"no_check,omitempty"`
	// NoWait fails with CONFLICT when another land of the project runs,
	// instead of waiting for it.
	NoWait bool `json:"no_wait,omitempty"`
}

// LandResult is the answer to `feature land`.
type LandResult struct {
	Project  string      `json:"project"`
	BeadsDir string      `json:"beads_dir"`
	Run      string      `json:"run"`
	State    State       `json:"state"`
	DryRun   bool        `json:"dry_run"`
	Outcome  LandOutcome `json:"outcome"`
	// Reason says why a land did not land.
	Reason     string               `json:"reason,omitempty"`
	MergeStyle string               `json:"merge_style"`
	Repos      map[string]*LandRepo `json:"repos"`
	Check      *LandCheck           `json:"check"`
	// CloseOrder is the order the beads close in; Closed those closed.
	CloseOrder      []string `json:"close_order"`
	Closed          []string `json:"closed"`
	WorkflowRemoved bool     `json:"workflow_removed"`
	WorkflowError   string   `json:"workflow_error,omitempty"`
	Warnings        []string `json:"warnings"`
}
