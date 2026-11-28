package views

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/service"
	"gitlab.com/tanevanwifferen1/singularity/internal/theme"
)

// runsShown reports whether the list shows the Runs section: there are runs
// to show, or their load failed.
func (v *BeadsView) runsShown() bool {
	return v.phase == beadsReady && (len(v.shownRuns()) > 0 || v.runs.err != nil)
}

// runRows is how many run rows the section shows: all of them, up to a
// third of the list's height.
func (v *BeadsView) runRows() int {
	return min(len(v.shownRuns()), max((v.height-beadsChromeLines)/3, 1))
}

// runsSectionLines is the height of the section: its title, its rows (or
// its error) and the title of the issues below it.
func (v *BeadsView) runsSectionLines() int {
	switch {
	case !v.runsShown():
		return 0
	case v.runs.err != nil:
		return 2
	}
	return v.runRows() + 2
}

// renderRunsSection is the section above the issue list.
func (v *BeadsView) renderRunsSection() string {
	if !v.runsShown() {
		return ""
	}
	th := theme.GetTheme()
	var s strings.Builder
	if v.runs.err != nil {
		s.WriteString(th.DashboardErrorStyle.Render(" "+clipRunes(beadLine("Feature runs: "+v.runs.err.Error()),
			max(v.width-2, 20))) + "\n")
	} else {
		shown := v.shownRuns()
		s.WriteString(th.DashboardTitle.Render(fmt.Sprintf(" Feature runs (%d)", len(shown))) + "\n")
		start, end := calcViewport(v.runRows(), 0, v.runs.cursor, len(shown))
		flowCol := 0
		for _, r := range shown[start:end] {
			if r.LiveFlow != "" {
				flowCol = max(flowCol, len([]rune(beadLine(r.LiveFlow)))+2)
			}
		}
		for i := start; i < end; i++ {
			s.WriteString(v.renderRunRow(shown[i], v.runs.focus && i == v.runs.cursor, flowCol) + "\n")
		}
	}
	s.WriteString(th.DashboardTitle.Render(" Issues") + "\n")
	return s.String()
}

// renderRunRow is one run: id, state, target, live flow, progress and
// branch, cut to the width. The live flow comes before the long progress
// text, so that an 80-column terminal still shows it; flowCol is the width
// of its column (0 when no row shown has a live flow).
func (v *BeadsView) renderRunRow(r service.FeatureListEntry, selected bool, flowCol int) string {
	th := theme.GetTheme()
	flow := ""
	if r.LiveFlow != "" {
		flow = "▶ " + beadLine(r.LiveFlow)
	}
	row := fmt.Sprintf("%-5s %-13s %-10s ", beadLine(r.ID), r.State, beadLine(r.Target))
	if flowCol > 0 {
		row += fmt.Sprintf("%-*s ", flowCol, flow)
	}
	row += runProgress(r.Progress.Done, r.Progress.Total, r.Counts) + "  " + beadLine(r.Branch)
	row = clipRunes(row, max(v.width-3, 20))
	if selected {
		return th.SelectedBranchStyle.Render("> " + row)
	}
	return th.BranchStyle.Render("  " + row)
}

// runProgress is "5/8 done", and what the rest of the scope is doing.
func runProgress(done, total int, counts *service.BeadsGraphCounts) string {
	parts := []string{fmt.Sprintf("%d/%d done", done, total)}
	if counts != nil {
		for _, c := range []struct {
			n    int
			what string
		}{
			{counts.InFlow, "in flow"}, {counts.Ready, "ready"}, {counts.Waiting, "waiting"},
			{counts.NeedsDecision, "need a decision"}, {counts.Held, "held"},
			{counts.BlockedByRun, "held by another run"}, {counts.Failed, "failed"},
		} {
			if c.n > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", c.n, c.what))
			}
		}
	}
	return strings.Join(parts, " · ")
}

// beadStateIcon marks a bead's state in a run's graph.
func beadStateIcon(state string) string {
	switch state {
	case service.BeadsGraphClosed, service.BeadsGraphLanded:
		return "✓"
	case service.BeadsGraphDoneOnBranch:
		return "●"
	case service.BeadsGraphInFlow:
		return "▶"
	case service.BeadsGraphReady:
		return "○"
	case service.BeadsGraphNeedsDecision:
		return "◆"
	case service.BeadsGraphBlockedByRun, service.BeadsGraphHeld:
		return "⊘"
	case service.BeadsGraphFailed:
		return "✗"
	}
	return "·"
}

// issueRunTag is "fr2·on-branch" for an issue that a feature run holds.
func issueRunTag(issue service.BeadsIssue) string {
	run, state := service.BeadsRunTag(&issue)
	if run == "" {
		return ""
	}
	switch state {
	case service.BeadsGraphDoneOnBranch:
		state = "on-branch"
	case "":
		return beadLine(run)
	}
	return beadLine(run + "·" + strings.ReplaceAll(state, "_", "-"))
}

// runNext is what the owner or the orchestrator does next with the run, as
// a command the view shows and does not run (plan section 8).
func runNext(st *service.FeatureStatus, liveFlow string) string {
	id := st.Run.ID
	switch st.Run.State {
	case service.FeatureReadyToLand:
		return fmt.Sprintf("Ready to land: singl feature land --run %s --dry-run, then singl feature land --run %s", id, id)
	case service.FeatureLandFailed:
		return fmt.Sprintf("The land failed: do what its reason says, then singl feature land --run %s", id)
	case service.FeatureLanding:
		return "A land runs now."
	case service.FeatureStopped:
		return fmt.Sprintf("Stopped: %s failed and nothing else can run. The owner decides (singl flow continue "+
			"--id <flow>, or singl feature abandon --run %s)", strings.Join(st.Next.Failed, ", "), id)
	case service.FeatureWaiting:
		waits := append(append([]string{}, st.Next.NeedsDecision...), st.Next.BlockedByRun...)
		return "Waiting: nothing can run now; it waits for " + idsOrNone(waits)
	case service.FeatureActive:
		if liveFlow != "" {
			return fmt.Sprintf("Flow %s works: singl feature wait --run %s", liveFlow, id)
		}
		if len(st.Next.Ready) > 0 {
			return fmt.Sprintf("Ready: %s (singl feature flow --run %s --beads <the next split>)",
				strings.Join(st.Next.Ready, ", "), id)
		}
	}
	return ""
}

func idsOrNone(ids []string) string {
	if len(ids) == 0 {
		return "none"
	}
	return strings.Join(ids, ", ")
}

// runtimeLine is the run's slot, setup and teardown, or "".
func runtimeLine(run service.FeatureRunInfo) string {
	var parts []string
	if run.Slot != nil {
		parts = append(parts, fmt.Sprintf("slot %d", *run.Slot))
	}
	if rt := run.Runtime; rt != nil {
		for _, cmd := range []struct {
			name string
			run  *service.FeatureCommandRun
		}{{"setup", rt.SetupRun}, {"teardown", rt.TeardownRun}} {
			name, c := cmd.name, cmd.run
			switch {
			case c == nil:
			case c.EndedAt == nil:
				parts = append(parts, name+" running")
			case c.Failed():
				parts = append(parts, fmt.Sprintf("%s FAILED (exit %d) %s", name, c.Exit, c.Error))
			default:
				parts = append(parts, name+" done")
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "Runtime: " + strings.Join(parts, " · ")
}

// lineWriter collects the lines of a detail pane, wrapped to its width.
type lineWriter struct {
	width int
	out   []string
}

func (w *lineWriter) add(indent, text string) {
	for _, paragraph := range strings.Split(cleanText(text), "\n") {
		if strings.TrimSpace(paragraph) == "" {
			w.out = append(w.out, "")
			continue
		}
		for _, line := range wordWrap(paragraph, max(w.width-len([]rune(indent)), 10)) {
			w.out = append(w.out, indent+line)
		}
	}
}

// row adds one line cut to the width, for the columns of a table.
func (w *lineWriter) row(text string) { w.out = append(w.out, clipRunes(beadLine(text), w.width)) }

// runDetailLines is the whole detail of the open run, one entry per line.
func (v *BeadsView) runDetailLines() []string {
	st := v.runs.status
	if st == nil {
		return nil
	}
	w := &lineWriter{width: max(v.width-4, 20)}
	run := st.Run
	listed, _ := v.listedRun(run.ID)
	w.add("", fmt.Sprintf("%s · %s · target %s · %d/%d done", run.ID, run.State, run.Target,
		st.Progress.Done, st.Progress.Total))
	w.add("", "branch "+run.Branch+" · "+run.WorkflowDir)
	w.add("", "beads: "+runProgress(st.Progress.Done, st.Progress.Total, &st.Counts))
	for _, line := range []string{runtimeLine(run), labelled("Scope error: ", run.ScopeError),
		labelled("Release error: ", run.ReleaseError), defaultMovedLine(run.DefaultMoved),
		runNext(st, listed.LiveFlow)} {
		if line != "" {
			w.add("", line)
		}
	}
	// The last land first: when it failed, its reason is what to read.
	landLines(w, run.Land)
	v.graphLines(w, st)
	flowLines(w, st.Flows, listed.LiveFlow)
	if len(st.ScopeLog) > 0 {
		w.out = append(w.out, "", "Scope changes since the start")
		for _, c := range st.ScopeLog {
			w.row(fmt.Sprintf("  %s  %s %s", c.At.Local().Format("2006-01-02 15:04"), c.Bead, c.Change))
		}
	}
	return w.out
}

func labelled(label, text string) string {
	if text == "" {
		return ""
	}
	return label + text
}

func defaultMovedLine(moved map[string]int) string {
	var parts []string
	for _, repo := range slices.Sorted(maps.Keys(moved)) {
		if moved[repo] > 0 {
			parts = append(parts, fmt.Sprintf("%s +%d", repo, moved[repo]))
		}
	}
	return labelled("Default branch moved: ", strings.Join(parts, ", "))
}

// graphLines draws the run's graph in layers, as `feature status` does.
func (v *BeadsView) graphLines(w *lineWriter, st *service.FeatureStatus) {
	if st.Run.ScopeError != "" {
		return
	}
	byID := map[string]service.FeatureStatusBead{}
	var carried []string
	for _, b := range st.Beads {
		byID[b.ID] = b
		if b.Note == service.FeatureNoteCarried {
			carried = append(carried, b.ID)
		}
	}
	w.out = append(w.out, "")
	w.add("", fmt.Sprintf("Graph (%d beads, %d layers)", len(st.Beads), len(st.Layers)))
	for layer, ids := range st.Layers {
		for i, id := range ids {
			b := byID[id]
			label := "    "
			if i == 0 {
				label = fmt.Sprintf("L%-3d", layer)
			}
			row := fmt.Sprintf("  %s%s %-10s P%d %-8s %s  · %s", label, beadStateIcon(b.State), b.ID, b.Priority,
				b.Type, b.Title, b.State)
			if needs := openNeeds(b, byID); len(needs) > 0 {
				row += "  ← " + strings.Join(needs, ", ")
			}
			if b.Flow != "" && b.State == service.BeadsGraphInFlow {
				row += "  [" + b.Flow + "]"
			}
			w.row(row)
		}
	}
	if len(carried) > 0 {
		w.add("  ", "Carried (left the scope, lands with the branch): "+strings.Join(carried, ", "))
	}
}

// openNeeds are the needs of b that are not finished.
func openNeeds(b service.FeatureStatusBead, byID map[string]service.FeatureStatusBead) []string {
	var out []string
	for _, id := range b.Needs {
		switch byID[id].State {
		case service.BeadsGraphClosed, service.BeadsGraphLanded, service.BeadsGraphDoneOnBranch:
		default:
			out = append(out, id)
		}
	}
	return out
}

// flowLines lists the flows of the run, the live one marked.
func flowLines(w *lineWriter, flows []service.FeatureFlowInfo, live string) {
	w.out = append(w.out, "")
	w.add("", fmt.Sprintf("Flows (%d)  a: show in Flows  A: its agent", len(flows)))
	if len(flows) == 0 {
		w.out = append(w.out, "  none yet")
	}
	for _, f := range flows {
		mark := " "
		if f.ID == live {
			mark = "▶"
		}
		beadList := strings.Join(f.BeadIDs, ", ")
		if len(f.BeadIDs) == 0 {
			beadList = "update flow"
		}
		row := fmt.Sprintf("%s %-5s %-10s %d round(s)  %s", mark, f.ID, f.State, f.Rounds, beadList)
		if f.CommitTaskID != "" {
			row += fmt.Sprintf("  · commit %s %s", f.CommitTaskID, f.CommitState)
		}
		if !f.Settled {
			row += "  · not settled"
		}
		w.row(" " + row)
	}
}

// landLines is the last land of the run: its outcome and reason, and what
// each repo, the check and the close did.
func landLines(w *lineWriter, l *service.FeatureLand) {
	if l == nil {
		return
	}
	head := fmt.Sprintf("Last land: %s (step %s, attempt %d)", l.Outcome, l.Phase, l.Attempt)
	if l.Auto {
		head += ", started by the daemon (land.auto)"
	}
	w.out = append(w.out, "")
	w.add("", head)
	if l.Error != "" {
		w.add("  ", "Reason: "+l.Error)
	}
	for _, name := range slices.Sorted(maps.Keys(l.Repos)) {
		w.add("  ", landRepoLine(name, l.Repos[name]))
	}
	if c := l.Check; c != nil {
		switch {
		case c.Skipped:
			w.add("  ", "check skipped (--no-check)")
		default:
			w.add("  ", fmt.Sprintf("check `%s`: exit %d, %.0f s", c.Command, c.Exit, c.DurationSecs))
			if c.Exit != 0 || c.TimedOut {
				w.add("    ", lastLines(c.Output, 5))
			}
		}
	}
	if len(l.Closed) > 0 {
		w.add("  ", "closed: "+strings.Join(l.Closed, ", "))
	}
	switch {
	case l.WorkflowRemoved:
		w.add("  ", "workflow removed")
	case l.WorkflowError != "":
		w.add("  ", "workflow kept: "+l.WorkflowError)
	}
}

func landRepoLine(name string, r *service.FeatureLandRepo) string {
	parts := []string{name + ": update " + r.Update}
	if len(r.Conflicts) > 0 {
		parts = append(parts, "conflicts in "+strings.Join(r.Conflicts, ", "))
	}
	for _, h := range r.Hooks {
		switch {
		case h.Planned:
			parts = append(parts, "hook "+h.Name+" would run")
		case len(h.Moved) > 0:
			parts = append(parts, fmt.Sprintf("hook %s FAILED: it moved HEAD in %d worktree(s) (exit %d)",
				h.Name, len(h.Moved), h.Exit))
		case len(h.Changed) > 0:
			parts = append(parts, fmt.Sprintf("hook %s FAILED: it changed %d path(s) (exit %d)",
				h.Name, len(h.Changed), h.Exit))
		case h.TimedOut:
			parts = append(parts, fmt.Sprintf("hook %s FAILED: it timed out", h.Name))
		case h.Failed():
			parts = append(parts, fmt.Sprintf("hook %s FAILED (exit %d)", h.Name, h.Exit))
		default:
			parts = append(parts, "hook "+h.Name+" passed")
		}
	}
	if m := r.Merge; m != nil {
		state := "not merged"
		if m.Merged {
			state = "merged at " + shortHash(m.Commit)
		}
		parts = append(parts, m.Style+" "+state)
	}
	if r.Pushed {
		parts = append(parts, "pushed")
	}
	for _, e := range []string{labelled("push failed: ", r.PushError), labelled("error: ", r.Error)} {
		if e != "" {
			parts = append(parts, e)
		}
	}
	return strings.Join(parts, " · ")
}

func shortHash(h string) string { return h[:min(len(h), 12)] }

// lastLines is the end of a command's output.
func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return strings.Join(lines[max(len(lines)-n, 0):], "\n")
}

// renderRunDetail is the detail pane of the open run.
func (v *BeadsView) renderRunDetail() string {
	th := theme.GetTheme()
	switch {
	case v.runs.statusErr != nil:
		return "\n" + th.DashboardErrorStyle.Render(" "+clipRunes(beadLine(v.runs.runID+": "+v.runs.statusErr.Error()),
			max(v.width-2, 20))) + "\n\n" + th.MutedTextStyle.Render(" r to retry · esc back") + "\n"
	case v.runs.status == nil:
		return "\n" + th.MutedTextStyle.Render(" Loading feature run "+v.runs.runID+"…") + "\n"
	}
	lines := v.runDetailLines()
	start := min(v.runs.scroll, max(len(lines)-1, 0))
	end := min(start+v.detailHeight(), len(lines))
	var s strings.Builder
	for _, line := range lines[start:end] {
		s.WriteString(" " + line + "\n")
	}
	if end < len(lines) {
		s.WriteString(th.MutedTextStyle.Render(fmt.Sprintf(" … %d more lines (j)", len(lines)-end)) + "\n")
	}
	return s.String()
}
