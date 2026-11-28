package local

// The end of a flow of a feature run, written to the run and its beads: the
// third outcome of the bead lifecycle, "mark on branch" (plan sections 2.6
// and 4). The lifecycle (internal/beadsync) finds the end and calls until it
// is written.
//
// It is safe to repeat at any point, so that it happens once across a daemon
// restart: the bd updates set the same values again, a comment that the bead
// has already is not added twice, the record is saved after each bead, and the
// signature of a written end is kept on it.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/beadsync"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

var _ beadsync.RunSettler = (*localFeatureService)(nil)

// beadWrite is what a run writes to a bead it holds: singl.state, for a bead
// done on the branch its label and commits, and a comment.
type beadWrite struct {
	state   string
	commits map[string]string
	comment string
}

// writeBead writes w to a bead the run holds. A bead the run does not hold,
// because someone closed or took it, is left alone.
func (s *localFeatureService) writeBead(ctx context.Context, run *featurerun.Run, issue *beads.Issue,
	w beadWrite) error {
	if issue == nil || !run.Owns(issue) {
		return nil
	}
	update := beads.GuardedUpdate{
		IfStatus: issue.Status, IfAssignee: issue.Assignee,
		Status: beadStatusInProgress, Assignee: beads.Actor,
		Set: map[string]string{beads.MetaState: w.state},
	}
	if w.state == beads.MetaStateDoneOnBranch {
		update.AddLabels = []string{beads.LabelOnBranch}
		update.Set[beads.MetaCommits] = fullCommits(w.commits)
	}
	if err := s.guarded(ctx, run.BeadsDir, issue, update); err != nil {
		return fmt.Errorf("marking %s as %s: %w", issue.ID, w.state, err)
	}
	if w.comment == "" {
		return nil
	}
	shown, err := s.beads.ShowIn(ctx, run.BeadsDir, issue.ID)
	if err != nil {
		return fmt.Errorf("reading the comments of %s: %w", issue.ID, err)
	}
	if slices.ContainsFunc(shown.Comments, func(c beads.Comment) bool {
		return strings.TrimSpace(c.Text) == w.comment
	}) {
		return nil
	}
	if err := s.beads.CommentAsDaemon(ctx, run.BeadsDir, issue.ID, w.comment); err != nil {
		return fmt.Errorf("commenting on %s: %w", issue.ID, err)
	}
	return nil
}

// fullCommits is the value of singl.commits: repo@hash, comma-separated.
func fullCommits(commits map[string]string) string {
	var parts []string
	for repo, hash := range commits {
		parts = append(parts, repo+"@"+hash)
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

// SettleRunFlow writes the end of a run flow that has the signature sig.
func (s *localFeatureService) SettleRunFlow(ctx context.Context, flowID, sig string) (err error) {
	if s.runs == nil || s.flows == nil {
		return service.ErrUnavailable
	}
	f, err := s.flows.Get(flowID)
	if err != nil {
		return beadsync.ErrRunEndMoved
	}
	run, ok := s.runs.Get(f.RunID)
	if !ok {
		return nil
	}
	defer s.lock(run.BeadsDir)()
	defer func() {
		if err == nil || errors.Is(err, beadsync.ErrRunEndMoved) {
			s.unsettled.Delete(flowID)
		} else {
			s.unsettled.Store(flowID, err.Error())
		}
	}()
	// An abandon says itself where the work of the run is.
	if run, ok = s.runs.Get(f.RunID); !ok || run.State.Terminal() || run.Releasing {
		return nil
	}
	// Read again under the lock: `flow continue` may have been quicker.
	if f, err = s.flows.Get(flowID); err != nil {
		return beadsync.ErrRunEndMoved
	}
	end, ended := beadsync.RunFlowEnd(f, s.taskGetter())
	if !ended || end.Sig != sig {
		return beadsync.ErrRunEndMoved
	}
	if written := run.FlowResults[f.ID]; written != nil && written.Sig == sig {
		return nil // only the mark on the flow was lost
	}
	// A shutdown must not kill bd in the middle of a write.
	ctx = context.WithoutCancel(ctx)
	s.adoptFlows(run)
	// Another flow has worked since this one: a retried commit step, or a
	// removed queue, ends it again. The commits made by now are not all its
	// own, so such an end marks nothing and writes no bead.
	late := run.LastWorker() != f.ID
	why, commits := "ended again after another flow of the run had worked", map[string]string(nil)
	if !late {
		if why, commits, err = runCommits(ctx, run, f, end); err != nil {
			return err
		}
	}
	_, index, err := s.listing(ctx, run.BeadsDir)
	if err != nil {
		return err
	}
	changed := 0
	skipped := notAttempted(f)
	beadIDs := f.BeadIDs
	if late {
		beadIDs = nil
	}
	for _, id := range beadIDs {
		entry := run.Beads[id]
		// A bead that another flow took, or that this one marked already,
		// stays as it is.
		if entry == nil || entry.Flow != f.ID || entry.State != stateInFlow && entry.State != stateFailed {
			continue
		}
		detail, untouched := skipped[id]
		var w beadWrite
		state := ""
		switch {
		case untouched:
			w = beadWrite{state: beads.MetaStateQueued, comment: fmt.Sprintf("flow %s of feature run %s was "+
				"accepted without an attempt at this bead%s. It is ready for a later flow.", f.ID, run.ID, detail)}
		case why == "":
			state = stateDoneOnBranch
			w = beadWrite{state: beads.MetaStateDoneOnBranch, commits: commits, comment: fmt.Sprintf(
				"done on branch `%s` in feature run %s (flow %s), commit `%s`; closes when the feature lands",
				run.Branch, run.ID, f.ID, flow.CommitList(commits, "`, `"))}
		default:
			state = stateFailed
			w = beadWrite{state: beads.MetaStateFailed, comment: strings.TrimSpace(fmt.Sprintf(
				"feature run %s: flow %s %s; the bead is left in_progress. %s", run.ID, f.ID, why, end.Hint))}
		}
		if err := s.writeBead(ctx, run, index[id], w); err != nil {
			return err
		}
		entry.State, entry.Commits = state, w.commits
		if untouched {
			entry.Flow = ""
		}
		changed++
		if err := s.runs.Put(run); err != nil {
			return err
		}
	}

	written := &featurerun.FlowResult{Sig: sig, Outcome: featurerun.FlowMarked, Reason: why, At: s.now()}
	if why != "" {
		written.Outcome = featurerun.FlowFailed
	}
	// An end that changes no bead is no new event: it keeps the time of the
	// one before. A late one keeps what was said then, and so does a commit
	// step retried after the beads were marked, whatever it ends as.
	if before := run.FlowResults[f.ID]; before != nil && changed == 0 {
		written.At = before.At
		if late || before.Outcome == featurerun.FlowMarked {
			written.Outcome, written.Reason = before.Outcome, before.Reason
		}
	}
	written.Flow = s.flowInfo(run, f)
	written.Flow.Settled = true
	if run.FlowResults == nil {
		run.FlowResults = map[string]*featurerun.FlowResult{}
	}
	run.FlowResults[f.ID] = written
	if err := s.runs.Put(run); err != nil {
		return err
	}
	// The run state and what joined the scope. The sweep does it again, so
	// a failure here does not undo that the end is written.
	if _, err := s.sync(ctx, run); err != nil {
		log.Printf("feature runs: %s: after flow %s: %v", run.ID, f.ID, err)
	}
	return nil
}

// runCommits are the commits of an accepted, committed run flow, per repo.
// why says why there is nothing to mark done.
func runCommits(ctx context.Context, run *featurerun.Run, f flow.Flow,
	end beadsync.RunEnd) (why string, commits map[string]string, err error) {
	if end.Why != "" {
		return end.Why, nil, nil
	}
	span := beadsync.WorkSpan{Since: f.CreatedAt, Until: end.Until, Heads: f.BeadHeads}
	if base, ok := run.WorkBases[f.ID]; ok {
		span.Since, span.Heads = base.Since, base.Heads
	}
	commits, err = beadsync.RunCommits(ctx, worktrees(run), span)
	switch {
	case errors.Is(err, beadsync.ErrNoNewCommit):
		return fmt.Sprintf("was accepted in round %d but there is no new commit from its work on the branch",
			len(f.Rounds)), nil, nil
	case err != nil:
		return "", nil, fmt.Errorf("reading the commits of flow %s: %w", f.ID, err)
	}
	return "", commits, nil
}

// notAttempted are the beads that the accepting review of a flow did not see
// an attempt at, each with what the reviewer said, ready to follow a
// sentence.
func notAttempted(f flow.Flow) map[string]string {
	out := map[string]string{}
	round := f.CurrentRound()
	if f.State != flow.StateAccepted || round == nil || round.Verdict == nil {
		return out
	}
	for _, r := range round.Verdict.NotAttempted() {
		out[r.ID] = ""
		if r.Detail != "" {
			out[r.ID] = " (the reviewer: " + r.Detail + ")"
		}
	}
	return out
}
