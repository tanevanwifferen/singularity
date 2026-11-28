package views

// The Runs section of the Beads view (plan section 8): the feature runs of
// the view's project, above the issue list, and on enter one run with its
// graph in layers, its flows, its scope log and its last land. It only
// shows. Starting a run, choosing the split, starting flows, landing and
// abandoning are left to the CLI and the orchestrator, on purpose: the
// view shows the next command, and runs none. Rendering is in
// beads_runs_render.go.

import (
	"context"
	"fmt"

	"gitlab.com/tanevanwifferen1/singularity/internal/service"

	tea "github.com/charmbracelet/bubbletea"
)

// OpenFlowMsg asks the app to show the Flows view with a flow selected. The
// Runs section of the Beads view sends it.
type OpenFlowMsg struct {
	FlowID string
}

// beadsRunStatusMsg is the status of the run that the detail shows.
type beadsRunStatusMsg struct {
	gen    uint64
	status *service.FeatureStatus
	err    error
}

// beadsFlashMsg is a line for the flash, from a jump that found nothing.
type beadsFlashMsg struct {
	view uint64
	text string
}

func (beadsRunStatusMsg) NeedsScreen() bool { return false }
func (beadsFlashMsg) NeedsScreen() bool     { return false }
func (beadsRunStatusMsg) beadsReply()       {}
func (beadsFlashMsg) beadsReply()           {}

// beadsRuns is the state of the Runs section. The runs come with each load
// of the issues (beadsLoadedMsg).
type beadsRuns struct {
	err  error
	list []service.FeatureListEntry
	// focus says that the cursor is on a run, not on an issue.
	focus  bool
	cursor int

	// The detail of one run.
	open      bool
	runID     string
	statusGen uint64
	status    *service.FeatureStatus
	statusErr error
	scroll    int
}

func (v *BeadsView) featureService() service.FeatureService {
	if v.services == nil {
		return nil
	}
	return v.services.Feature
}

// listRuns lists the feature runs of a target, every state. It runs no
// bd: the daemon answers from its records. With no feature service there
// are none.
func listRuns(ctx context.Context, svc service.FeatureService, target service.BeadsTarget) (
	[]service.FeatureListEntry, error) {
	if svc == nil {
		return nil, nil
	}
	res, err := svc.List(ctx, target, nil)
	if err != nil {
		return nil, err
	}
	return res.Runs, nil
}

// applyRuns installs the runs of a load, keeping the cursor on its run.
func (v *BeadsView) applyRuns(runs []service.FeatureListEntry, err error) {
	previous, had := v.selectedRun()
	v.runs.err, v.runs.list = err, runs
	shown := v.shownRuns()
	if had {
		for i, r := range shown {
			if r.ID == previous.ID {
				v.runs.cursor = i
			}
		}
	}
	v.runs.cursor = max(min(v.runs.cursor, len(shown)-1), 0)
	if len(shown) == 0 {
		v.runs.focus = false
	}
}

// shownRuns are the runs the section lists: the live ones, and with the
// filter "all" the ended ones too.
func (v *BeadsView) shownRuns() []service.FeatureListEntry {
	var out []service.FeatureListEntry
	for _, r := range v.runs.list {
		if v.filter == beadsFilterAll || !r.State.Terminal() {
			out = append(out, r)
		}
	}
	return out
}

func (v *BeadsView) selectedRun() (service.FeatureListEntry, bool) {
	shown := v.shownRuns()
	if !v.runs.focus || v.runs.cursor < 0 || v.runs.cursor >= len(shown) {
		return service.FeatureListEntry{}, false
	}
	return shown[v.runs.cursor], true
}

// listedRun is the run id of the last load, if it is there.
func (v *BeadsView) listedRun(id string) (service.FeatureListEntry, bool) {
	for _, r := range v.runs.list {
		if r.ID == id {
			return r, true
		}
	}
	return service.FeatureListEntry{}, false
}

// openRun shows the detail of run id and fetches its status. The status
// is `feature status`: the daemon brings the run up to date with bd first,
// as its sweep does every 30 seconds.
func (v *BeadsView) openRun(id string) tea.Cmd {
	svc := v.featureService()
	if svc == nil {
		return nil
	}
	if !v.runs.open || v.runs.runID != id {
		v.runs.status, v.runs.scroll = nil, 0
	}
	v.runs.open, v.runs.runID, v.runs.statusErr = true, id, nil
	v.runs.statusGen = beadsGen.Add(1)
	gen, target, ctx := v.runs.statusGen, v.target, v.ctx()
	return func() tea.Msg {
		res, err := svc.Status(ctx, target, id)
		return beadsRunStatusMsg{gen: gen, status: res, err: err}
	}
}

func (v *BeadsView) applyRunStatus(msg beadsRunStatusMsg) {
	if msg.gen != v.runs.statusGen || !v.runs.open {
		return
	}
	v.runs.statusErr = msg.err
	if msg.err == nil {
		v.runs.status = msg.status
	}
	last := max(len(v.runDetailLines())-v.detailHeight(), 0)
	v.runs.scroll = min(v.runs.scroll, last)
}

// closeRun leaves the detail of a run.
func (v *BeadsView) closeRun() {
	v.runs.open, v.runs.runID, v.runs.status, v.runs.statusErr, v.runs.scroll = false, "", nil, nil, 0
}

// jumpRun is the run that a or A is about: the open one, else the one under
// the cursor.
func (v *BeadsView) jumpRun() (string, bool) {
	if v.runs.open {
		return v.runs.runID, true
	}
	if r, ok := v.selectedRun(); ok {
		return r.ID, true
	}
	return "", false
}

// runFlow is the flow of run id that a jump goes to: the live one, else the
// last one; why says which, or why there is none.
func (v *BeadsView) runFlow(id string) (flowID, why string) {
	if r, ok := v.listedRun(id); ok && r.LiveFlow != "" {
		return r.LiveFlow, ""
	}
	if s := v.runs.status; v.runs.open && s != nil && s.Run.ID == id && len(s.Flows) > 0 {
		last := s.Flows[len(s.Flows)-1].ID
		return last, fmt.Sprintf("%s has no live flow; showing its last flow, %s", id, last)
	}
	if v.runs.open {
		return "", id + " has no flow yet"
	}
	return "", id + " has no live flow (enter shows its flows)"
}

// jumpToFlow is the a key: the run's live flow in the Flows view.
func (v *BeadsView) jumpToFlow() tea.Cmd {
	id, ok := v.jumpRun()
	if !ok {
		return nil
	}
	flowID, why := v.runFlow(id)
	v.flash = why
	if flowID == "" {
		return nil
	}
	return func() tea.Msg { return OpenFlowMsg{FlowID: flowID} }
}

// jumpToAgent is the A key: the newest agent of the run's live flow (else
// its last flow) in the Agents view.
func (v *BeadsView) jumpToAgent() tea.Cmd {
	id, ok := v.jumpRun()
	if !ok || v.services == nil {
		return nil
	}
	flowID, why := v.runFlow(id)
	if flowID == "" {
		v.flash = why
		return nil
	}
	flows, view, ctx := v.services.Flow, v.id, v.ctx()
	return func() tea.Msg {
		tree, err := flows.Tree(ctx, flowID)
		if err != nil {
			return beadsFlashMsg{view: view, text: fmt.Sprintf("flow %s: %v", flowID, err)}
		}
		for i := len(tree.Nodes) - 1; i >= 0; i-- {
			if n := tree.Nodes[i]; n.Kind == service.FlowNodeStep && n.AgentID != "" {
				return OpenAgentMsg{AgentID: n.AgentID}
			}
		}
		return beadsFlashMsg{view: view, text: "flow " + flowID + " has no agent yet"}
	}
}

// moveInList moves the cursor over the runs and then the issues, as one
// list.
func (v *BeadsView) moveInList(delta int) {
	runs := len(v.shownRuns())
	if runs > 0 && len(v.issues) == 0 {
		v.runs.focus = true
	}
	if v.runs.focus {
		next := v.runs.cursor + delta
		if next >= runs && len(v.issues) > 0 {
			v.runs.focus, v.cursor = false, 0
			return
		}
		v.runs.cursor = max(min(next, runs-1), 0)
		return
	}
	if delta < 0 && v.cursor == 0 && runs > 0 {
		v.runs.focus, v.runs.cursor = true, runs-1
		return
	}
	v.cursor = max(min(v.cursor+delta, len(v.issues)-1), 0)
}
