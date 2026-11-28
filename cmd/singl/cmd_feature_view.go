package main

// The markdown answers of the feature verbs.

import (
	"bufio"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
)

// confirmInput is where confirm reads from, a seam for tests.
var confirmInput io.Reader = os.Stdin

// confirm asks a yes-or-no question on stderr; only y or yes is a yes.
func confirm(question string) bool {
	fmt.Fprintf(os.Stderr, "%s [y/N] ", question)
	line, _ := bufio.NewReader(confirmInput).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}

func fmtFeatureStart(res *api.FeatureStartResult) string {
	run := res.Run
	md := fmt.Sprintf("## Feature run `%s` started\n\n", run.ID)
	md += fmt.Sprintf("Project: `%s` · target `%s` · state `%s`  \nBranch: `%s`  \nWorkflow: `%s`  \n",
		run.Project, run.Target, run.State, run.Branch, run.WorkflowDir)
	for _, repo := range slices.Sorted(maps.Keys(run.Base)) {
		base := run.Base[repo]
		md += fmt.Sprintf("- `%s` cut from `%s` @ `%s`\n", repo, base.Ref, shortCommit(base.Commit))
	}
	if line := fmtRuntime(run); line != "" {
		md += line + "  \n"
	}
	md += fmt.Sprintf("\nClaimed (%d): %s\n", len(res.Claimed), idList(res.Claimed))
	if len(res.NotClaimed) > 0 {
		md += "\nNot claimed:\n\n"
		for _, n := range res.NotClaimed {
			md += fmt.Sprintf("- `%s` — %s\n", n.Bead, oneLine(n.Why))
		}
	}
	if len(res.Warnings) > 0 {
		md += "\nWarnings:\n\n"
		for _, w := range res.Warnings {
			md += "- " + oneLine(w.Detail) + "\n"
		}
	}
	return md
}

// fmtRuntime is one line about the run's runtime (slot, setup, teardown),
// or "" when it has none.
func fmtRuntime(run featurerun.Info) string {
	if run.Runtime == nil && run.Slot == nil {
		return ""
	}
	parts := []string{}
	if run.Slot != nil {
		parts = append(parts, fmt.Sprintf("slot %d", *run.Slot))
	}
	if rt := run.Runtime; rt != nil {
		for _, c := range []struct {
			name string
			run  *featurerun.CommandRun
		}{{"setup", rt.SetupRun}, {"teardown", rt.TeardownRun}} {
			switch {
			case c.run == nil:
			case c.run.EndedAt == nil:
				parts = append(parts, c.name+" running")
			case c.run.Failed():
				parts = append(parts, fmt.Sprintf("%s FAILED (exit %d) %s", c.name, c.run.Exit, oneLine(c.run.Error)))
			default:
				parts = append(parts, c.name+" done")
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "Runtime: " + strings.Join(parts, " · ")
}

func idList(ids []string) string {
	if len(ids) == 0 {
		return "none"
	}
	return strings.Join(ids, ", ")
}

// fmtFeatureStatus draws the run, then its graph the way `beads graph` does.
func fmtFeatureStatus(res *api.FeatureStatus) string {
	run := res.Run
	var out strings.Builder
	fmt.Fprintf(&out, "%s · %s · %s · %s · %d/%d done\n", run.ID, run.Project, run.State, run.Branch,
		res.Progress.Done, res.Progress.Total)
	if run.ScopeError != "" {
		fmt.Fprintf(&out, "Scope error: %s\n", oneLine(run.ScopeError))
	}
	if run.ReleaseError != "" {
		fmt.Fprintf(&out, "Release error: %s\n", oneLine(run.ReleaseError))
	}
	if line := fmtRuntime(run); line != "" {
		out.WriteString(line + "\n")
	}
	var moved []string
	for _, repo := range slices.Sorted(maps.Keys(run.DefaultMoved)) {
		if n := run.DefaultMoved[repo]; n > 0 {
			moved = append(moved, fmt.Sprintf("%s +%d", repo, n))
		}
	}
	if len(moved) > 0 {
		fmt.Fprintf(&out, "Default branch moved: %s\n", strings.Join(moved, ", "))
	}
	for _, line := range []struct {
		label string
		ids   []string
	}{
		{"Ready", res.Next.Ready}, {"Needs decision", res.Next.NeedsDecision},
		{"Blocked by another run", res.Next.BlockedByRun}, {"Failed", res.Next.Failed},
		{"Added since start", addedSinceStart(res)},
	} {
		if len(line.ids) > 0 {
			fmt.Fprintf(&out, "%s: %s\n", line.label, strings.Join(line.ids, ", "))
		}
	}
	if l := run.Land; l != nil {
		fmt.Fprintf(&out, "Last land: %s (step %s, attempt %d", l.Outcome, l.Phase, l.Attempt)
		if l.Auto {
			out.WriteString(", started by the daemon: land.auto")
		}
		out.WriteString(")")
		if l.Error != "" {
			fmt.Fprintf(&out, ": %s", oneLine(l.Error))
		}
		out.WriteString("\n")
	}
	if run.State == featurerun.StateReadyToLand {
		fmt.Fprintf(&out, "Next: singl feature land --run %s --dry-run, then singl feature land --run %s\n", run.ID, run.ID)
	}
	for _, f := range res.Flows {
		beadList := strings.Join(f.BeadIDs, ", ")
		if len(f.BeadIDs) == 0 {
			beadList = "update flow"
		}
		fmt.Fprintf(&out, "Flow %s: %s, %d round(s), %s", f.ID, f.State, f.Rounds, beadList)
		if f.CommitTaskID != "" {
			fmt.Fprintf(&out, " · commit step %s %s", f.CommitTaskID, f.CommitState)
		}
		if !f.Settled {
			out.WriteString(" · not settled")
		}
		out.WriteString("\n")
	}
	if run.ScopeError != "" {
		return out.String()
	}

	graph := &api.BeadsGraph{Project: res.Project, Target: res.Target, Run: &run.ID, Layers: res.Layers,
		Edges: res.Edges, Overlaps: res.Overlaps, Warnings: res.Warnings, Counts: res.Counts}
	states := map[string]string{}
	var carried []string
	for _, b := range res.Beads {
		if b.Note == featurerun.NoteCarried {
			carried = append(carried, b.ID)
			continue
		}
		graph.Beads = append(graph.Beads, b.GraphBead)
		states[b.ID] = b.State
	}
	if len(carried) > 0 {
		fmt.Fprintf(&out, "Carried (left the scope, lands with the branch): %s\n", strings.Join(carried, ", "))
	}
	out.WriteString("\n")
	tree := fmtBeadsGraph(graph, api.BeadsGraphOptions{AllStates: true})
	out.WriteString(withRunStates(tree, graph, states))
	return out.String()
}

// withRunStates appends to each row of the tree the run state of its bead,
// where the row does not say it.
func withRunStates(tree string, graph *api.BeadsGraph, states map[string]string) string {
	lines := strings.Split(strings.TrimRight(tree, "\n"), "\n")
	// The rows are the last lines, one per bead in layer order.
	row := len(lines) - len(graph.Beads)
	for _, ids := range graph.Layers {
		for _, id := range ids {
			switch state := states[id]; state {
			// The tree marks these two itself.
			case beads.GraphClosed, beads.GraphNeedsDecision:
			default:
				lines[row] += "  · " + state
			}
			row++
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

// addedSinceStart are the beads of the run that joined after it started.
func addedSinceStart(res *api.FeatureStatus) []string {
	var out []string
	for _, b := range res.Beads {
		if b.AddedBy == featurerun.AddedBySweep {
			out = append(out, b.ID)
		}
	}
	slices.SortFunc(out, beads.CompareIDs)
	return out
}

func fmtFeatureList(res *api.FeatureList) string {
	md := fmt.Sprintf("## Feature runs (%d)\n\n", len(res.Runs))
	if len(res.Runs) == 0 {
		return md + "_No feature runs._\n"
	}
	for _, r := range res.Runs {
		md += fmt.Sprintf("- `%s` `%s` %s · target `%s` · `%s` · %d/%d done", r.ID, r.State, r.Project,
			r.Target, r.Branch, r.Progress.Done, r.Progress.Total)
		if r.LiveFlow != "" {
			md += " · flow `" + r.LiveFlow + "`"
		}
		md += "\n"
	}
	return md
}

func fmtFeatureAbandon(res *api.FeatureAbandonResult) string {
	md := fmt.Sprintf("## Feature run `%s` abandoned\n\n", res.Run.ID)
	md += fmt.Sprintf("Released (%d): %s\n", len(res.Released), idList(res.Released))
	if len(res.Left) > 0 {
		md += "\nLeft as they are:\n\n"
		for _, l := range res.Left {
			md += fmt.Sprintf("- `%s` — %s\n", l.Bead, oneLine(l.Why))
		}
	}
	for _, w := range res.Warnings {
		md += "\nWarning: " + oneLine(w) + "\n"
	}
	if res.WorkflowRemoved {
		return md + fmt.Sprintf("\nThe workflow and the branch `%s` are removed.\n", res.Run.Branch)
	}
	return md + fmt.Sprintf("\nThe branch `%s` and its worktrees are kept. Remove them with:\n\n    %s\n",
		res.Run.Branch, res.RemoveCommand)
}
