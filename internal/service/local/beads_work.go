package local

// Daemon-internal beads operations, behind --bead and the lifecycle. They
// are deliberately not on service.BeadsService: they act as the singularity
// actor and address a database by its directory, and no client may do
// either.

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// beadWork is one bead looked up for a piece of work about to start.
type beadWork struct {
	res   *beads.Resolution
	ws    beads.Workspace
	issue *beads.Issue
}

// lookupBead finds bead id in the project that owns workDir — not wherever
// the caller happens to be. projectArg, when given, is only checked: it must
// be one of the projects that own workDir.
func (s *localBeadsService) lookupBead(ctx context.Context, workDir, projectArg, id string) (*beadWork, error) {
	if workDir == "" {
		return nil, invalidBeads("a work dir is required to find bead %s", id)
	}
	if !beads.ValidID(id) {
		return nil, invalidBeads("invalid bead id %q", id)
	}
	res, err := s.ready(ctx, service.BeadsTarget{
		Project: service.ProjectHandle(projectArg), Repo: workDir,
	})
	if err != nil {
		return nil, err
	}
	ws, err := pickWorkspace(res, id, true)
	if err != nil {
		return nil, err
	}
	issue, err := s.runner.Show(ctx, ws, id)
	if err != nil {
		return nil, mapBeadsErr(err)
	}
	if err := s.refuseRunBead(ws, issue); err != nil {
		return nil, err
	}
	if issue.Status == "closed" {
		return nil, errFromSentinel{sentinel: service.ErrConflict, original: fmt.Errorf(
			"bead %s is already closed; reopen it first (`singl beads update %s--id %s --status open`)",
			id, targetFlag(res), id)}
	}
	if blockers := openBlockers(issue); len(blockers) > 0 {
		return nil, errFromSentinel{sentinel: service.ErrConflict, original: fmt.Errorf(
			"bead %s is blocked by %s: bd refuses to close a blocked issue, so it would stay open after the work. "+
				"Finish the blockers first, or remove a dependency that is wrong (`singl beads dep remove %s--id %s --on %s`)",
			id, strings.Join(blockers, ", "), targetFlag(res), id, blockers[0])}
	}
	issue.Repo = ws.Repo
	return &beadWork{res: res, ws: ws, issue: issue}, nil
}

// openBlockers lists the unfinished issues that make bd refuse to close
// this one. It takes the dependency kinds bd's close guard does: a child of
// a blocked parent can be closed.
func openBlockers(issue *beads.Issue) []string {
	var out []string
	for _, d := range issue.Dependencies {
		kind := d.Kind()
		if (kind == "blocks" || kind == "conditional-blocks") && d.Status != "" && d.Status != "closed" {
			out = append(out, d.TargetID())
		}
	}
	return out
}

func targetFlag(res *beads.Resolution) string {
	if res.Project != "" {
		return "--project " + res.Project + " "
	}
	return "--repo " + res.Repo + " "
}

// claimBead sets the bead in_progress, assigned to singularity. bd refuses
// when another actor holds it.
func (s *localBeadsService) claimBead(ctx context.Context, work *beadWork) error {
	err := s.write(work.ws, func() error {
		_, err := s.runner.Claim(ctx, work.ws, work.issue.ID, beads.Actor)
		return err
	})
	if err != nil {
		return mapBeadsErr(err)
	}
	return nil
}

// revertClaim puts a claimed bead back the way it was, after the work it was
// claimed for could not be started. Best effort: the failure to start is
// the error the caller reports.
func (s *localBeadsService) revertClaim(ctx context.Context, work *beadWork, cause error) {
	prior := work.issue
	if prior.Status == "in_progress" && prior.Assignee == beads.Actor {
		return // singularity already held it before this call
	}
	ctx = context.WithoutCancel(ctx)
	status, assignee := prior.Status, prior.Assignee
	err := s.write(work.ws, func() error {
		if _, err := s.runner.Update(ctx, work.ws, prior.ID,
			beads.UpdateSpec{Status: &status, Assignee: &assignee}, beads.Actor); err != nil {
			return err
		}
		_, err := s.runner.Comment(ctx, work.ws, prior.ID,
			fmt.Sprintf("singularity could not start work on this bead and released it: %v", cause), beads.Actor)
		return err
	})
	if err != nil {
		log.Printf("beads: releasing %s after a failed start: %v", prior.ID, err)
	}
}

func workspaceAtBeadsDir(beadsDir string) beads.Workspace {
	return beads.Workspace{Dir: filepath.Dir(beadsDir), BeadsDir: beadsDir}
}

// ShowIn reads a bead from the database frozen on a flow or task.
func (s *localBeadsService) ShowIn(ctx context.Context, beadsDir, id string) (*beads.Issue, error) {
	return s.runner.Show(ctx, workspaceAtBeadsDir(beadsDir), id)
}

// CloseAsDaemon closes a bead as the actor that claimed it.
func (s *localBeadsService) CloseAsDaemon(ctx context.Context, beadsDir, id, reason string) error {
	ws := workspaceAtBeadsDir(beadsDir)
	return s.write(ws, func() error {
		_, err := s.runner.Close(ctx, ws, id, reason, beads.Actor, false)
		return err
	})
}

// CommentAsDaemon comments on a bead as singularity.
func (s *localBeadsService) CommentAsDaemon(ctx context.Context, beadsDir, id, text string) error {
	ws := workspaceAtBeadsDir(beadsDir)
	return s.write(ws, func() error {
		_, err := s.runner.Comment(ctx, ws, id, text, beads.Actor)
		return err
	})
}
