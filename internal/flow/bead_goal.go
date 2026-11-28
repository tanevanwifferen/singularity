package flow

import (
	"fmt"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
)

// GoalFromBead turns a beads issue into a title and a goal, the twin of
// GoalFromIssue for `flow start --bead` and `queue add --bead`. The goal
// carries the description, the acceptance criteria, design and notes when
// the bead has them, and the IDs it depends on.
//
// Unlike --jira, the daemon builds it: the bead is looked up in the project
// that owns the work directory, and the same lookup drives the lifecycle.
func GoalFromBead(issue *beads.Issue) (title, goal string) {
	if issue == nil {
		return "", ""
	}
	id := strings.TrimSpace(issue.ID)
	summary := strings.TrimSpace(issue.Title)
	switch {
	case id != "" && summary != "":
		title = fmt.Sprintf("%s: %s", id, summary)
	case summary != "":
		title = summary
	default:
		title = id
	}

	var b strings.Builder
	if id != "" {
		fmt.Fprintf(&b, "Bead: %s\n", id)
	}
	if summary != "" {
		fmt.Fprintf(&b, "Title: %s\n", summary)
	}
	if issue.IssueType != "" {
		fmt.Fprintf(&b, "Type: %s  Priority: P%d\n", issue.IssueType, issue.Priority)
	}
	if desc := strings.TrimSpace(issue.Description); desc != "" {
		fmt.Fprintf(&b, "\n%s\n", desc)
	}
	section := func(heading, body string) {
		if body = strings.TrimSpace(body); body != "" {
			fmt.Fprintf(&b, "\n## %s\n\n%s\n", heading, body)
		}
	}
	section("Acceptance criteria", issue.AcceptanceCriteria)
	section("Design", issue.Design)
	section("Notes", issue.Notes)

	var deps []string
	for _, d := range issue.Dependencies {
		target := d.TargetID()
		if target == "" {
			continue
		}
		var about []string
		for _, s := range []string{d.Kind(), d.Status} {
			if s != "" {
				about = append(about, s)
			}
		}
		line := "- " + target
		if len(about) > 0 {
			line += " (" + strings.Join(about, ", ") + ")"
		}
		// What the owner decided is the reason they closed the decision with.
		if reason := strings.TrimSpace(d.CloseReason); d.IssueType == "decision" && d.Status == "closed" && reason != "" {
			line += "\n  Decided: " + strings.ReplaceAll(reason, "\n", "\n  ")
		}
		deps = append(deps, line)
	}
	section("Depends on", strings.Join(deps, "\n"))

	return title, strings.TrimSpace(b.String())
}
