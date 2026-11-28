package beads

import (
	"fmt"
	"strings"
)

// The paragraph appended to the prompt of every agent a flow or the queue
// spawns in a repository whose beads state is ready. This is the only place
// its text lives. It has two forms: AgentParagraph for an agent whose
// session is pinned to one workspace with BEADS_DIR, and
// SpanningAgentParagraph for one whose work directory spans several, where
// nothing is pinned.

const paragraphHeading = "## Issue tracking: beads\n\n"

const (
	paragraphFollowUps = "Run `bd prime` to learn the workflow. " +
		"File follow-up work you discover with `bd create` (add `--deps discovered-from:<id>` when it " +
		"came from a bead you were given) instead of leaving TODO comments. "
	paragraphHandsOff = "Do not close or reassign a bead you were given: singularity closes it when the " +
		"work is accepted."
)

func paragraphSubject(projectHandle string) string {
	if projectHandle == "" {
		return "This repository"
	}
	return fmt.Sprintf("This repository (project `%s`)", projectHandle)
}

func quotedDirs(dirs []string) string {
	return "`" + strings.Join(dirs, "`, `") + "`"
}

// AgentParagraph is for an agent whose bd is pinned to beadsDir.
//
// projectHandle is empty for a repository outside any project. others lists
// further workspaces when the agent's work directory spans several; the
// pinned one is then the workspace of the bead the work is about.
func AgentParagraph(projectHandle, beadsDir string, others ...string) string {
	text := paragraphHeading +
		fmt.Sprintf("%s tracks work in beads, at `%s`. ", paragraphSubject(projectHandle), beadsDir) +
		paragraphFollowUps +
		fmt.Sprintf("If `bd where` does not show `%s`, prefix your bd commands with `BEADS_DIR=%s`. ",
			beadsDir, beadsDir) +
		paragraphHandsOff
	if len(others) > 0 {
		text += " This work directory spans several beads workspaces; the others are " + quotedDirs(others) +
			". `BEADS_DIR` points your bd at `" + beadsDir + "` wherever you run it: for work that belongs " +
			"to another repository, prefix the command with `BEADS_DIR=<its directory>`."
	}
	return text
}

// SpanningAgentParagraph is for an agent whose work directory spans several
// workspaces and is inside none of their repositories. No workspace is the
// right default, so BEADS_DIR is not set and bd picks by directory.
func SpanningAgentParagraph(projectHandle string, beadsDirs []string) string {
	return paragraphHeading +
		fmt.Sprintf("%s tracks work in beads, in several workspaces: %s. ",
			paragraphSubject(projectHandle), quotedDirs(beadsDirs)) +
		"Each repository has its own: run bd from inside the repository (or its worktree) the work " +
		"belongs to. " +
		paragraphFollowUps +
		"If `bd where` there does not show that repository's workspace, prefix your bd commands with " +
		"`BEADS_DIR=<its directory>`. " +
		paragraphHandsOff
}

// RunParagraph follows the beads paragraph for an agent of a flow of the
// feature run id.
func RunParagraph(id string) string {
	return fmt.Sprintf("You work in feature run %s. File follow-up work with `bd create --deps "+
		"discovered-from:<bead>`. Do not close, reopen or reassign the beads of the feature: they stay "+
		"in_progress until the feature lands.", id)
}
