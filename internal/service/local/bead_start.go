package local

// Starting work from a bead (`flow start --bead`, `queue add --bead`). The
// bead is looked up in the project that owns the work directory, the goal is
// built from it, and it is claimed before the work is recorded. If the work
// then cannot be recorded, the claim is undone. What happens to the bead
// when the work ends is internal/beadsync's, so it happens with nobody
// waiting.

import (
	"context"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/beadsync"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

func (s *localFlowService) startFromBead(ctx context.Context, req service.FlowStartRequest) (*service.Flow, error) {
	if s.beads == nil {
		return nil, service.ErrUnavailable
	}
	if req.IssueKey != "" {
		return nil, invalidBeads("bead_id and issue_key (Jira) are mutually exclusive")
	}
	work, err := s.beads.lookupBead(ctx, req.WorkDir, req.Project, req.BeadID)
	if err != nil {
		return nil, err
	}
	title, goal := flow.GoalFromBead(work.issue)
	req.Goal = flow.AppendInstructions(goal, req.Goal)
	if strings.TrimSpace(req.Title) == "" {
		req.Title = title
	}
	req.BeadsDir = work.ws.BeadsDir
	req.BeadHeads = beadsync.SnapshotHeads(ctx, req.WorkDir)
	// Checked before the claim: a request that cannot start must leave the
	// bead alone.
	if err := flow.ValidateStart(req); err != nil {
		return nil, mapFlowErr(err)
	}
	// Once claimed, the flow is recorded or the claim undone, whether or
	// not the caller is still there.
	ctx = context.WithoutCancel(ctx)
	if err := s.beads.claimBead(ctx, work); err != nil {
		return nil, err
	}
	f, err := s.mgr.Start(req)
	if err != nil {
		s.beads.revertClaim(ctx, work, err)
		return nil, mapFlowErr(err)
	}
	return &f, nil
}

// queuedCommitSentence closes the prompt of a task queued from a bead:
// unlike a flow, nothing else commits queued work, and the lifecycle closes
// the bead with the commit hash.
const queuedCommitSentence = "Commit your work on the current branch (descriptive message, no push, " +
	"never --no-verify) and report the commit hash."

// claimBeads rewrites the specs that name a bead and claims those beads. It
// looks every bead up before it claims any, so a batch with one bad bead is
// rejected with nothing touched, like any other invalid batch.
func (s *localQueueService) claimBeads(ctx context.Context, in []service.TaskSpec) ([]service.TaskSpec, []*beadWork, error) {
	specs := append([]service.TaskSpec(nil), in...)
	works := make([]*beadWork, len(specs))
	hasBead := false
	for i := range specs {
		spec := &specs[i]
		if spec.BeadID == "" {
			continue
		}
		if s.beads == nil {
			return nil, nil, service.ErrUnavailable
		}
		// A merge-back that fails still leaves the task done, so the
		// lifecycle would close the bead with the work on no branch.
		if spec.Opts.UseWorktree {
			return nil, nil, invalidBeads("use_worktree cannot be combined with a bead: a merge-back that fails " +
				"still ends the task done, and the bead would be closed with the work unmerged. " +
				"Create a worktree first (singl workflows create) and pass it as work_dir")
		}
		work, err := s.beads.lookupBead(ctx, spec.WorkDir, spec.Project, spec.BeadID)
		if err != nil {
			return nil, nil, err
		}
		title, goal := flow.GoalFromBead(work.issue)
		spec.Prompt = flow.AppendInstructions(goal, spec.Prompt) + "\n\n" + queuedCommitSentence
		if strings.TrimSpace(spec.Title) == "" {
			spec.Title = title
		}
		spec.BeadsDir = work.ws.BeadsDir
		works[i], hasBead = work, true
	}
	if !hasBead {
		return specs, nil, nil
	}
	var claimed []*beadWork
	cctx := context.WithoutCancel(ctx)
	for _, work := range works {
		if work == nil {
			continue
		}
		if err := s.beads.claimBead(cctx, work); err != nil {
			s.releaseBeads(cctx, claimed, err)
			return nil, nil, err
		}
		claimed = append(claimed, work)
	}
	return specs, claimed, nil
}

func (s *localQueueService) releaseBeads(ctx context.Context, claimed []*beadWork, cause error) {
	for _, work := range claimed {
		s.beads.revertClaim(ctx, work, cause)
	}
}
