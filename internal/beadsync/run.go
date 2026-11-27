package beadsync

// The flows of a feature run (plan section 2.6 and the table of section 4).
// Such a flow closes nothing: when it is accepted and committed, the beads the
// reviewer met are marked done on the run's branch. The record of the run is
// the feature service's, behind its lock, so the lifecycle only finds each end
// of a flow and says so, once per end, with the same signature rule as for
// every other outcome. The service writes it.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
)

// RunSettler writes the end of a feature run's flow to the run and its beads.
type RunSettler interface {
	// SettleRunFlow writes the end with the signature sig. It must be safe
	// to repeat: the lifecycle calls it again until it has succeeded and the
	// flow is marked. It answers ErrRunEndMoved when the flow has no longer
	// that end.
	SettleRunFlow(ctx context.Context, flowID, sig string) error
}

// ErrRunEndMoved means the flow moved on, so there is nothing to write for
// the end that was asked for.
var ErrRunEndMoved = errors.New("the flow is no longer at that end")

// SetRunSettler is set before Start. Without one, run flows are left alone.
func (l *Lifecycle) SetRunSettler(s RunSettler) { l.runs = s }

// TaskGetter reads one task.
type TaskGetter interface {
	Get(taskID string) (queue.Task, error)
}

// RunEnd is one end of a flow of a feature run.
type RunEnd struct {
	// Sig tells this end from every other one of the flow: a continued flow
	// or a retried commit step ends at another time.
	Sig string
	// Why says why none of the flow's beads is done on the branch. It is
	// empty for an accepted flow whose commit step is done.
	Why string
	// Hint is the command that gets a failed flow going again.
	Hint string
	// Until is when the commit step ended; later commits are not the flow's.
	Until time.Time
}

// RunFlowEnd says how a flow ended. ok is false while it has not: the flow is
// live, or it is accepted and its commit step is not settled.
func RunFlowEnd(f flow.Flow, tasks TaskGetter) (end RunEnd, ok bool) {
	if !f.State.Terminal() {
		return RunEnd{}, false
	}
	rounds := len(f.Rounds)
	if f.State != flow.StateAccepted {
		end = RunEnd{
			Sig:  fmt.Sprintf("%s:%d", f.State, endStamp(f.EndedAt)),
			Why:  fmt.Sprintf("ended %s after %d round(s)", f.State, rounds),
			Hint: "Continue it with: singl flow continue --id " + f.ID,
		}
		if f.Error != "" {
			end.Why += " (" + f.Error + ")"
		}
		return end, true
	}
	prefix := fmt.Sprintf("accepted:%s", f.CommitTaskID)
	stuck := func(sig, format string, args ...any) (RunEnd, bool) {
		return RunEnd{Sig: prefix + ":" + sig,
			Why: fmt.Sprintf("was accepted in round %d but ", rounds) + fmt.Sprintf(format, args...)}, true
	}
	if f.CommitTaskID == "" || tasks == nil {
		return stuck("none", "no commit step was recorded for it")
	}
	commit, err := tasks.Get(f.CommitTaskID)
	switch {
	case errors.Is(err, queue.ErrNotFound):
		return stuck("gone", "its commit task %s is no longer in the queue", f.CommitTaskID)
	case err != nil || !commit.State.Terminal():
		return RunEnd{}, false
	case commit.State != queue.StateDone:
		end, ok = stuck(fmt.Sprintf("%s:%d", commit.State, endStamp(commit.EndedAt)),
			"its commit step %s ended %s", commit.ID, commit.State)
		end.Hint = retryHint(commit.ID)
		return end, ok
	}
	end = RunEnd{Sig: fmt.Sprintf("%s:done:%d", prefix, endStamp(commit.EndedAt)), Hint: retryHint(commit.ID)}
	if commit.EndedAt != nil {
		end.Until = *commit.EndedAt
	}
	return end, true
}

// retryHint tells how to run the commit step of a run flow again. The daemon
// refuses it once another flow of the run has worked.
func retryHint(taskID string) string {
	return "Retry the commit step with: singl queue retry --id " + taskID +
		" (possible only until another flow of the run starts or goes on)"
}

// reportRun reports the end of a run flow, unless the flow's record says it
// was reported.
func (l *Lifecycle) reportRun(ctx context.Context, f flow.Flow) {
	if l.runs == nil {
		return
	}
	var tasks TaskGetter
	if l.tasks != nil {
		tasks = l.tasks
	}
	end, ok := RunFlowEnd(f, tasks)
	if !ok {
		return
	}
	l.report(ctx, outcome{
		kind: "flow", id: f.ID, beadID: "of feature run " + f.RunID, sig: end.Sig,
		settle: func(ctx context.Context) error { return l.runs.SettleRunFlow(ctx, f.ID, end.Sig) },
		mark:   func(sig string) error { return l.flows.MarkBeadSynced(f.ID, sig) },
	}, f.BeadSynced)
}

// RunHeads records the HEAD of each of a run's worktrees, by repo name, with
// "" for one without a readable commit.
func RunHeads(ctx context.Context, worktrees map[string]string) map[string]string {
	heads := map[string]string{}
	for repo, dir := range worktrees {
		hash, err := headOf(ctx, dir)
		if err != nil {
			hash = ""
		}
		heads[repo] = hash
	}
	return heads
}

// RunCommits names, per repo, the commit the work of a run flow ended at in
// each worktree: the rule of WorkDirCommits, with the worktrees given by name.
// It answers ErrNoNewCommit when no repo has one.
func RunCommits(ctx context.Context, worktrees map[string]string, span WorkSpan) (map[string]string, error) {
	made := map[string]string{}
	for _, repo := range slices.Sorted(maps.Keys(worktrees)) {
		dir := worktrees[repo]
		if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		hash, err := newCommitOf(ctx, dir, span.Heads[repo], span)
		if err != nil {
			return nil, err
		}
		if hash != "" {
			made[repo] = hash
		}
	}
	if len(made) == 0 {
		return nil, fmt.Errorf("%w in any repository of the run from the work", ErrNoNewCommit)
	}
	return made, nil
}
