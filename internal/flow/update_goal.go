package flow

// The goal of an update flow of a feature run (plan section 6b): bring the
// default branch into the run's branch, resolve the conflicts with the
// project's merge rules, and make the land check pass. An agent does it and
// a reviewer reviews it; the daemon never resolves a conflict itself.

import (
	"fmt"
	"strings"
)

// UpdateRepo is one repository of the run, for an update flow.
type UpdateRepo struct {
	Name, Worktree, DefaultBranch string
	// Behind counts the commits of the default branch that the run's
	// branch does not have.
	Behind int
	// Merged says that an earlier land merged this repo already: the flow
	// must not change it.
	Merged bool
}

// UpdateGoalSpec is what the goal of an update flow is built from.
type UpdateGoalSpec struct {
	RunID, Branch       string
	Target, TargetTitle string
	Repos               []UpdateRepo
	// MergeRules are the project's rules for conflicts; Check is the
	// command that a land runs.
	MergeRules, Check string
	// LastLand says how the last land failed, or is empty.
	LastLand string
	// Rules are the house rules; Extra is the flow's --prompt.
	Rules, Extra string
}

// UpdateGoal builds the goal of an update flow. A later section wins over an
// earlier one.
func UpdateGoal(s UpdateGoalSpec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Feature run %s — branch %s — target %s %q.\n", s.RunID, s.Branch, s.Target, s.TargetTitle)
	b.WriteString("This is an update flow: it brings the default branch into this branch so that the feature " +
		"can land. It implements no bead. Change nothing else of the feature.\n\n## Update\n\n")
	b.WriteString("In each repository below that is not merged already, if the default branch is not in this " +
		"branch yet, merge it without " +
		"committing: `git merge --no-ff --no-commit <default>` in the worktree (the default branch is the local " +
		"branch of that name). Resolve every conflict: keep the intent of both sides. For generated files run the " +
		"generator; never merge them by hand. Do not commit, do not abort the merge, and do not rebase: the " +
		"commit step of this flow commits the merge.\n\n")
	for _, r := range s.Repos {
		if r.Merged {
			fmt.Fprintf(&b, "- %s: `%s`, default branch `%s`; merged by an earlier land of this run. Change nothing "+
				"in this worktree and commit nothing there: a land refuses a commit that it cannot merge any more\n",
				r.Name, r.Worktree, r.DefaultBranch)
			continue
		}
		state := "has it already"
		if r.Behind > 0 {
			state = fmt.Sprintf("lacks %d commit(s) of it", r.Behind)
		}
		fmt.Fprintf(&b, "- %s: `%s`, default branch `%s`; this branch %s\n", r.Name, r.Worktree, r.DefaultBranch, state)
	}
	if rules := strings.TrimSpace(s.MergeRules); rules != "" {
		fmt.Fprintf(&b, "\n## Merge rules\n\n%s\n", rules)
	}
	if check := strings.TrimSpace(s.Check); check != "" {
		fmt.Fprintf(&b, "\n## Check\n\nA land runs `%s` in the workflow directory on the merged tree, and lands only "+
			"when it exits 0. Make it pass: fix what the merge broke, in the smallest change. Do not weaken or "+
			"skip a test to make it pass.\n", check)
	}
	if last := strings.TrimSpace(s.LastLand); last != "" {
		fmt.Fprintf(&b, "\n## The last land\n\n%s\n", last)
	}
	b.WriteString("\n## Review\n\nThe reviewer judges the conflict resolutions and the fixes, not the changes that " +
		"come from the default branch itself. `git diff` against the default branch shows only this branch's " +
		"changes.\n")
	if rules := strings.TrimSpace(s.Rules); rules != "" {
		fmt.Fprintf(&b, "\n## House rules\n\nLater sections win on a conflict.\n\n%s\n", rules)
	}
	if extra := strings.TrimSpace(s.Extra); extra != "" {
		fmt.Fprintf(&b, "\n## Extra instructions\n\n%s\n", extra)
	}
	return strings.TrimSpace(b.String())
}
