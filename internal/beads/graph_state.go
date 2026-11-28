package beads

// States (plan section 2.4), layers, overlaps (section 2.7) and warnings of
// a graph. Without a run record every state comes from bd.

import (
	"fmt"
	"slices"
	"strings"
)

// BuildGraph computes the graph of target from every issue of one workspace.
// It answers ErrIssueNotFound for an unknown target and *CycleError for a
// cycle in the scope. The caller fills in Project, Repo and BeadsDir.
func BuildGraph(issues []Issue, target string, opts GraphOptions) (*Graph, error) {
	index := make(map[string]*Issue, len(issues))
	for i := range issues {
		index[issues[i].ID] = &issues[i]
	}
	if index[target] == nil {
		return nil, fmt.Errorf("%w: %s", ErrIssueNotFound, target)
	}
	sc := closure(index, target)
	if opts.Own != nil {
		sc.own = opts.Own
	}
	if opts.Done != nil {
		sc.finished = opts.Done
	}
	if steps := sc.cycle(); steps != nil {
		return nil, &CycleError{Target: target, Steps: steps}
	}
	g := &Graph{
		Target: target, Beads: []GraphBead{}, Layers: [][]string{}, Edges: []GraphEdge{},
		Overlaps: []GraphOverlap{}, Warnings: append([]GraphWarning{}, sc.warnings...),
	}

	beads := make(map[string]*GraphBead, len(sc.ids))
	for _, id := range sc.ids {
		beads[id] = sc.bead(id)
		if run := holdingRun(index[id]); run != "" && !sc.own(index[id]) {
			g.Overlaps = append(g.Overlaps, GraphOverlap{Bead: id, Run: run,
				Branch: index[id].Metadata.String(MetaBranch), State: index[id].Metadata.String(MetaState)})
		}
	}
	sc.layer(beads)
	for _, id := range sc.ids {
		g.Counts.Add(beads[id].State)
		for _, e := range sc.needs[id] {
			beads[id].Needs = appendNew(beads[id].Needs, e.Needs)
			beads[e.Needs].NeededBy = appendNew(beads[e.Needs].NeededBy, id)
		}
	}
	for _, id := range sc.ids {
		g.Warnings = append(g.Warnings, sc.beadWarnings(beads[id])...)
	}
	sc.show(g, beads, opts)
	return g, nil
}

func appendNew(list []string, id string) []string {
	if slices.Contains(list, id) {
		return list
	}
	return append(list, id)
}

// holdingRun is the feature run that holds an issue, or "". A claim leaves
// the issue in_progress, assigned to singularity, with singl.run; a release
// or a landing may leave the metadata behind.
func holdingRun(issue *Issue) string {
	if issue.Status != statusInProgress || (issue.Assignee != Actor && issue.Assignee != "") {
		return ""
	}
	switch issue.Metadata.String(MetaState) {
	case metaStateAbandoned, metaStateLanded:
		return ""
	}
	return issue.Metadata.String(MetaRun)
}

// bead is one scope member with its state.
func (sc *scope) bead(id string) *GraphBead {
	issue := sc.issues[id]
	b := &GraphBead{
		ID: id, Title: issue.Title, Type: issue.IssueType, Priority: issue.Priority,
		Status: issue.Status, Assignee: issue.Assignee, Labels: append([]string{}, issue.Labels...),
		Via: sc.via[id], Needs: []string{}, NeededBy: []string{},
	}
	b.State, b.HeldBy = sc.state(id)
	return b
}

// state applies the first rule that fits. Holding the bead itself comes
// before anything about the beads it needs.
func (sc *scope) state(id string) (string, *HeldBy) {
	issue := sc.issues[id]
	switch {
	case issue.Status == statusClosed:
		return GraphClosed, nil
	case issue.IssueType == typeDecision:
		return GraphNeedsDecision, nil
	}
	if !sc.own(issue) {
		if run := holdingRun(issue); run != "" {
			return GraphBlockedByRun, &HeldBy{Run: run}
		}
		// singularity counts as a holder too: outside the viewing run, its
		// claim means a flow or task is on the bead.
		if issue.Status == statusInProgress && issue.Assignee != "" {
			return GraphHeld, &HeldBy{Actor: issue.Assignee}
		}
	}
	unfinished := false
	for _, e := range sc.needs[id] {
		needed := sc.issues[e.Needs]
		if needed.Status == statusClosed || sc.finished(e.Needs) {
			continue
		}
		unfinished = true
		if run := holdingRun(needed); run != "" && needed.IssueType != typeDecision && !sc.own(needed) {
			return GraphBlockedByRun, &HeldBy{Run: run, Bead: needed.ID}
		}
	}
	if unfinished {
		return GraphWaiting, nil
	}
	return GraphReady, nil
}

// layer puts a bead one above the highest unfinished bead it needs. A closed
// bead is in layer 0 and raises nothing. The scope has no cycle.
func (sc *scope) layer(beads map[string]*GraphBead) {
	done := map[string]bool{}
	var depth func(id string) int
	depth = func(id string) int {
		b := beads[id]
		if done[id] || b.State == GraphClosed {
			return b.Layer
		}
		for _, e := range sc.needs[id] {
			if beads[e.Needs].State != GraphClosed {
				b.Layer = max(b.Layer, depth(e.Needs)+1)
			}
		}
		done[id] = true
		return b.Layer
	}
	for _, id := range sc.ids {
		depth(id)
	}
}

// Add counts one bead in the given state.
func (c *GraphCounts) Add(state string) {
	c.Total++
	switch state {
	case GraphReady:
		c.Ready++
	case GraphWaiting:
		c.Waiting++
	case GraphNeedsDecision:
		c.NeedsDecision++
	case GraphBlockedByRun:
		c.BlockedByRun++
	case GraphHeld:
		c.Held++
	case GraphClosed:
		c.Closed++
	case GraphInFlow:
		c.InFlow++
	case GraphDoneOnBranch:
		c.DoneOnBranch++
	case GraphFailed:
		c.Failed++
	case GraphLanded:
		c.Landed++
	}
}

func (sc *scope) beadWarnings(b *GraphBead) []GraphWarning {
	switch b.State {
	case GraphNeedsDecision:
		var waiting []string
		for _, id := range b.NeededBy {
			if sc.issues[id].Status != statusClosed {
				waiting = append(waiting, id)
			}
		}
		detail := "the owner must close decision " + b.ID
		switch {
		case len(waiting) == 1:
			detail = fmt.Sprintf("%s waits for the owner to close decision %s", waiting[0], b.ID)
		case len(waiting) > 1:
			detail = fmt.Sprintf("%s wait for the owner to close decision %s", strings.Join(waiting, ", "), b.ID)
		}
		return []GraphWarning{{Code: WarnDecisionOpen, Bead: b.ID, Detail: detail}}
	case GraphReady:
		return sc.readyWarnings(b)
	}
	return nil
}

// show fills the graph with the beads opts asks for. Needs, needed_by, edges
// and layers name only shown beads, so the answer is consistent in itself.
// Layer numbers stay those of the whole scope.
func (sc *scope) show(g *Graph, beads map[string]*GraphBead, opts GraphOptions) {
	shown := map[string]bool{}
	tooDeep := 0
	for _, id := range sc.ids {
		switch {
		case !opts.AllStates && beads[id].State == GraphClosed:
		case opts.Depth > 0 && sc.distance[id] > opts.Depth:
			tooDeep++
		default:
			shown[id] = true
		}
	}
	if tooDeep > 0 {
		g.Warnings = append(g.Warnings, GraphWarning{Code: WarnDepthLimit, Bead: sc.target,
			Detail: fmt.Sprintf("--depth %d hides %d of the beads, which are farther than that from %s",
				opts.Depth, tooDeep, sc.target)})
	}
	hidden := func(id string) bool { return !shown[id] }
	for _, id := range sc.ids {
		if !shown[id] {
			continue
		}
		b := *beads[id]
		b.Needs = slices.DeleteFunc(b.Needs, hidden)
		b.NeededBy = slices.DeleteFunc(b.NeededBy, hidden)
		g.Beads = append(g.Beads, b)
		for _, e := range sc.needs[id] {
			if shown[e.Needs] {
				g.Edges = append(g.Edges, e)
			}
		}
	}
	// sc.ids is in ID order, so a stable sort gives layer, then ID.
	slices.SortStableFunc(g.Beads, func(a, b GraphBead) int { return a.Layer - b.Layer })
	for _, b := range g.Beads {
		for len(g.Layers) <= b.Layer {
			g.Layers = append(g.Layers, []string{})
		}
		g.Layers[b.Layer] = append(g.Layers[b.Layer], b.ID)
	}
}
