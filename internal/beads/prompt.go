package beads

import (
	"fmt"
	"strings"
)

// AgentParagraph is the one paragraph appended to the prompt of every agent
// a flow or the queue spawns in a repository whose beads state is ready.
// This is the only place its text lives.
//
// projectHandle is empty for a repository outside any project. beadsDir is
// the workspace the agent should use; others lists further workspaces when
// the agent's work directory spans several.
func AgentParagraph(projectHandle, beadsDir string, others ...string) string {
	where := "This repository"
	if projectHandle != "" {
		where += fmt.Sprintf(" (project `%s`)", projectHandle)
	}
	text := fmt.Sprintf("## Issue tracking: beads\n\n"+
		"%s tracks work in beads, at `%s`. Run `bd prime` to learn the workflow. "+
		"File follow-up work you discover with `bd create` (add `--deps discovered-from:<id>` when it "+
		"came from a bead you were given) instead of leaving TODO comments. "+
		"If `bd where` does not show `%s`, prefix your bd commands with `BEADS_DIR=%s`. "+
		"Do not close or reassign a bead you were given: singularity closes it when the work is accepted.",
		where, beadsDir, beadsDir, beadsDir)
	if len(others) > 0 {
		text += " This work directory spans several beads workspaces; the others are `" +
			strings.Join(others, "`, `") + "`."
	}
	return text
}
