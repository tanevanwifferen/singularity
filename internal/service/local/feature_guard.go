package local

// A feature run owns its worktree and its beads. Plain `flow start` and
// `queue add` may use neither: a run does one flow at a time (decision 4),
// and the first run that claims a bead keeps it (decision 5).

import (
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
)

// refuseRunDir refuses plain work in the workflow of a live run.
func refuseRunDir(runs *featurerun.Registry, workDir string) error {
	run, ok := runs.At(strings.TrimSpace(workDir))
	if !ok {
		return nil
	}
	// TODO(M3): `feature flow` does not exist yet; drop the clause that
	// says so when it does.
	return conflictf("work_dir %s is in the workflow of feature run %s (branch %s): use `singl feature flow --run %s` "+
		"(not part of this version yet), or end the run with `singl feature abandon --run %s`",
		workDir, run.ID, run.Branch, run.ID, run.ID)
}

// refuseRunBead refuses a bead that a live run holds. bd would not: the run
// and a plain flow both claim as singularity, and the plain flow would close
// the bead.
func (s *localBeadsService) refuseRunBead(ws beads.Workspace, issue *beads.Issue) error {
	holder := beads.RunHolding(issue)
	if holder == "" {
		return nil
	}
	if run, ok := s.runs.Live(holder, ws.BeadsDir); ok {
		return conflictf("bead %s is held by feature run %s (branch %s): it is worked on in that run",
			issue.ID, run.ID, run.Branch)
	}
	return nil
}
