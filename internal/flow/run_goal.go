package flow

// The goal of a flow of a feature run (plan section 3.3): one flow for
// several beads. The daemon builds it, because only the daemon has the run's
// record of what is on the branch already.

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
)

// RunBead names a bead of the feature that the flow does not implement.
type RunBead struct {
	ID, Title string
	// Commits are, per repo, the commits of a bead done on the branch.
	Commits map[string]string
}

// RunLeftover is an earlier flow of the run that marked nothing as done, so
// that uncommitted changes in the tree may be its work.
type RunLeftover struct {
	FlowID string
	// BeadIDs are its beads that are still not done.
	BeadIDs []string
	// Why is how it ended, ready to follow "flow f1".
	Why string
}

// RunGoalSpec is what the goal of a feature run flow is built from.
type RunGoalSpec struct {
	RunID, Branch       string
	Target, TargetTitle string
	// Beads are the beads of the flow, as `bd show` has them.
	Beads []*beads.Issue
	// Done are the beads finished on the branch, Later the unfinished ones
	// that are not in this flow.
	Done, Later []RunBead
	// Rules is the run's house rules text; Extra is the flow's --prompt.
	Rules, Extra string
	// Dirty names the repos that have uncommitted changes at the start, and
	// Leftovers the flows that the changes may be from.
	Dirty     []string
	Leftovers []RunLeftover
}

// ShortCommit is a commit hash cut for people to read.
func ShortCommit(hash string) string {
	if len(hash) > 12 {
		return hash[:12]
	}
	return hash
}

// CommitList writes commits per repo as "api@1a2b3c4, web@0c9a5b2".
func CommitList(commits map[string]string, sep string) string {
	var parts []string
	for _, repo := range slices.Sorted(maps.Keys(commits)) {
		parts = append(parts, repo+"@"+ShortCommit(commits[repo]))
	}
	return strings.Join(parts, sep)
}

// RunGoal builds the goal of a feature run flow. A later section wins over an
// earlier one.
func RunGoal(s RunGoalSpec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Feature run %s — branch %s — target %s %q.\n", s.RunID, s.Branch, s.Target, s.TargetTitle)
	if len(s.Beads) == 1 {
		b.WriteString("This flow implements 1 bead. Do it; do nothing else of the feature.\n")
	} else {
		fmt.Fprintf(&b, "This flow implements %d beads. Do all of them; do nothing else of the feature.\n", len(s.Beads))
	}
	for _, issue := range s.Beads {
		_, goal := GoalFromBead(issue)
		fmt.Fprintf(&b, "\n# Bead %s\n\n%s\n", issue.ID, goal)
	}
	if len(s.Done) > 0 {
		b.WriteString("\n## Already on this branch (do not redo)\n\n")
		for _, done := range s.Done {
			fmt.Fprintf(&b, "- %s %s", done.ID, done.Title)
			if len(done.Commits) > 0 {
				b.WriteString(" — " + CommitList(done.Commits, ", "))
			}
			b.WriteString("\n")
		}
	}
	if len(s.Later) > 0 {
		names := make([]string, len(s.Later))
		for i, later := range s.Later {
			names[i] = fmt.Sprintf("%s (%s)", later.ID, later.Title)
		}
		fmt.Fprintf(&b, "\n## Not in this flow\n\nThe other beads of the feature are done elsewhere (in later flows, or by the run that holds them): %s.\n"+
			"If your work needs them, stop and ask (ask_questions); do not implement them.\n", strings.Join(names, ", "))
	}
	if len(s.Dirty) > 0 {
		writeLeftovers(&b, s.Dirty, s.Leftovers)
	}
	if rules := strings.TrimSpace(s.Rules); rules != "" {
		fmt.Fprintf(&b, "\n## House rules\n\nLater sections win on a conflict.\n\n%s\n", rules)
	}
	if extra := strings.TrimSpace(s.Extra); extra != "" {
		fmt.Fprintf(&b, "\n## Extra instructions\n\n%s\n", extra)
	}
	return strings.TrimSpace(b.String())
}

// writeLeftovers says what to do with the uncommitted changes of earlier work.
// The work of another bead is not this flow's to throw away: it may have passed
// its review, with only the commit step failed, or wait for `flow continue`.
func writeLeftovers(b *strings.Builder, dirty []string, leftovers []RunLeftover) {
	fmt.Fprintf(b, "\n## Uncommitted changes from earlier work\n\nThe tree had uncommitted changes when this "+
		"flow started, in: %s. No flow of the run was live, so they are left from earlier.\n", strings.Join(dirty, ", "))
	if len(leftovers) > 0 {
		b.WriteString("\nThese earlier flows of the run marked nothing as done, so changes may be theirs:\n\n")
		for _, l := range leftovers {
			fmt.Fprintf(b, "- flow %s (beads %s) %s\n", l.FlowID, strings.Join(l.BeadIDs, ", "), l.Why)
		}
	}
	b.WriteString("\nThe commit step of this flow commits whatever is in the tree.\n\n" +
		"- What belongs to a bead of this flow: keep what is correct, and fix or remove the rest.\n" +
		"- What belongs to any other bead is that bead's work, also when it was rejected or never committed. " +
		"Do not remove, revert or rewrite it. If it is wrong, is in your way, or you cannot tell whose it is, " +
		"ask (ask_questions) before you touch it.\n\n" +
		"Say in your report whose changes you found, and what you kept, changed and removed.\n")
}
