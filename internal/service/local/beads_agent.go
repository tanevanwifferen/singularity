package local

// What the daemon tells an agent it spawns about beads.

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// AgentContext is what an agent the daemon spawns in workDir is given: the
// paragraph to append to its prompt and the environment that makes its bd
// reach the right database. Both are empty unless that directory's beads
// are ready.
//
// beadsDir is the database of the bead the work is about, frozen when the
// work started, or empty. It decides which workspace bd is pinned to.
// Without it, bd is pinned only when there is one obvious workspace: the
// only one, or the one of the repository workDir is in. Otherwise (a
// workflow directory over several repos) BEADS_DIR is left unset, so bd
// resolves from whichever worktree the agent runs it in.
func (s *localBeadsService) AgentContext(ctx context.Context, workDir, beadsDir string) (paragraph string, env []string) {
	res, err := s.ResolvePath(ctx, workDir)
	if err != nil {
		res = nil
	}
	if beadsDir != "" {
		return s.beadAgentContext(ctx, workDir, beadsDir, res)
	}
	if res == nil || res.State != beads.StateReady || len(res.Workspaces) == 0 {
		return "", nil
	}
	// resolveScope has put the workspace of workDir's repo first.
	primary := res.Primary()
	if len(res.Workspaces) > 1 && !insideRepo(workDir, primary.Dir, s.mainRepo) {
		return beads.SpanningAgentParagraph(res.Project, res.BeadsDirs()), nil
	}
	return beads.AgentParagraph(res.Project, primary.BeadsDir), pinBeads(primary.BeadsDir)
}

// beadAgentContext is AgentContext for work on a bead. res is the best
// owner of workDir, which need not be the project the bead was looked up
// in: one repository can be part of several, and --project chooses.
func (s *localBeadsService) beadAgentContext(ctx context.Context, workDir, beadsDir string,
	res *service.BeadsResolution) (string, []string) {
	if res != nil && res.State == beads.StateNotInstalled {
		return "", nil
	}
	project, others := "", []string(nil)
	candidates := []*service.BeadsResolution{res}
	if res != nil {
		project = res.Project
		for _, owner := range res.Owners {
			if owner == res.Project {
				continue
			}
			other, err := s.Resolve(ctx, service.BeadsTarget{Project: service.ProjectHandle(owner), Repo: workDir})
			if err == nil {
				candidates = append(candidates, other)
			}
		}
	}
	for _, c := range candidates {
		if c == nil {
			continue
		}
		dirs := c.BeadsDirs()
		if i := slices.Index(dirs, beadsDir); i >= 0 {
			project, others = c.Project, slices.Delete(dirs, i, i+1)
			break
		}
	}
	return beads.AgentParagraph(project, beadsDir, others...), pinBeads(beadsDir)
}

func pinBeads(beadsDir string) []string { return []string{"BEADS_DIR=" + beadsDir} }

func insideRepo(path, repoDir string, mainRepo beads.MainRepoFunc) bool {
	main := mainOf(path, mainRepo)
	return main == repoDir || strings.HasPrefix(main, repoDir+string(filepath.Separator))
}
