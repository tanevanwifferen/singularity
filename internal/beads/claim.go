package beads

// What a feature run may claim, and the two writes it does: the claim and the
// release (plan sections 2.6 and 2.7). Both are compare-and-swap updates: every
// run and every `flow start --bead` writes as the one actor singularity, so
// bd's own guard against another actor does not keep two of them apart.

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// The singl.state values a feature run writes. MetaStateQueued is a claimed
// bead that no flow has taken yet; the others are the run's bead states.
const (
	MetaStateQueued       = "queued"
	MetaStateInFlow       = GraphInFlow
	MetaStateDoneOnBranch = GraphDoneOnBranch
	MetaStateFailed       = GraphFailed
	MetaStateAbandoned    = metaStateAbandoned
	MetaStateLanded       = metaStateLanded
)

// LabelOnBranch marks a bead that is done on a run's branch (plan section 2.6).
const LabelOnBranch = "singl:on-branch"

// recordTypes are bd's own kinds of record. They are not work, and `bd ready`
// (1.3.4) does not offer them.
var recordTypes = map[string]bool{
	typeGate: true, "molecule": true, "message": true,
	"agent": true, "role": true, "rig": true, "merge-request": true,
}

// recordKind says why bd counts an issue as a record and not as work, or "".
func recordKind(issue *Issue) string {
	switch {
	case recordTypes[issue.IssueType]:
		return "type " + issue.IssueType
	case issue.Ephemeral:
		return "ephemeral record"
	case issue.IsTemplate:
		return "template"
	}
	return ""
}

// IsRecord reports whether an issue is one of bd's own records, which is not
// work.
func IsRecord(issue *Issue) bool { return recordKind(issue) != "" }

// RunHolding is the feature run that holds an issue, or "".
func RunHolding(issue *Issue) string { return holdingRun(issue) }

// Claimable reports whether a feature run may claim an issue: open work that
// nobody holds. why says what stands in the way.
func Claimable(issue *Issue) (ok bool, why string) {
	switch {
	case issue.Status == statusClosed:
		return false, "closed"
	case issue.IssueType == typeDecision:
		return false, "decision"
	case recordKind(issue) != "":
		return false, recordKind(issue)
	}
	if run := holdingRun(issue); run != "" {
		return false, "held by run " + run
	}
	switch {
	case issue.Status == statusInProgress && issue.Assignee != "":
		return false, "held by " + issue.Assignee
	case issue.Status != statusOpen:
		return false, "status " + issue.Status
	}
	return true, ""
}

// ErrGuard means a guarded update found the issue changed and wrote nothing.
var ErrGuard = errors.New("the bead changed meanwhile; nothing was written")

// guardExit is how `bd update` exits when an --if-status or --if-assignee
// guard does not hold.
const guardExit = 13

// GuardedUpdate is an update that happens only while the issue still has the
// status and assignee the caller saw. It is how a feature run claims and
// releases.
type GuardedUpdate struct {
	IfStatus, IfAssignee string
	Status, Assignee     string
	// Set and Unset are metadata keys.
	Set                     map[string]string
	Unset                   []string
	AddLabels, RemoveLabels []string
}

// UpdateGuarded applies u as actor.
func (r Runner) UpdateGuarded(ctx context.Context, ws Workspace, id string, u GuardedUpdate, actor string) error {
	if err := checkIDs(id); err != nil {
		return err
	}
	args := []string{"update", id, "--status=" + u.Status, "--assignee=" + u.Assignee,
		"--if-status=" + u.IfStatus, "--if-assignee=" + u.IfAssignee}
	keys := make([]string, 0, len(u.Set))
	for k := range u.Set {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		args = append(args, "--set-metadata="+k+"="+u.Set[k])
	}
	for _, k := range u.Unset {
		args = append(args, "--unset-metadata="+k)
	}
	for _, label := range u.AddLabels {
		args = append(args, "--add-label="+label)
	}
	for _, label := range u.RemoveLabels {
		args = append(args, "--remove-label="+label)
	}
	err := r.write(ctx, ws, "", nil, appendActor(args, actor)...)
	var bdErr *BdError
	if errors.As(err, &bdErr) && bdErr.ExitCode == guardExit {
		return fmt.Errorf("%w: %w", ErrGuard, err)
	}
	return err
}
