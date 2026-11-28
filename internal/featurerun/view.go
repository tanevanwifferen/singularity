package featurerun

// A run's view of its graph: the per-bead states of section 2.4, the run
// state of section 2.5, and what follows from them. It is a pure function of
// the record and a full bd listing, so a daemon restart loses nothing.

import (
	"fmt"
	"slices"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
)

const (
	stateInFlow       = beads.GraphInFlow
	stateDoneOnBranch = beads.GraphDoneOnBranch
	stateFailed       = beads.GraphFailed
	stateLanded       = beads.GraphLanded
)

// WarnNotClaimed is on a bead that nothing else holds back but that the run
// does not hold, so no flow of the run can take it.
const WarnNotClaimed = "not_claimed"

const typeEpic = "epic"

// View is what a run looks like now.
type View struct {
	// Graph is the whole graph of the target, closed beads included, with
	// the run's states. Its Beads are repeated, with more, in Beads.
	Graph *beads.Graph
	// Beads are the graph's beads, then the carried ones, which have left
	// the scope and are in no layer.
	Beads    []StatusBead
	Next     Next
	Progress Progress
	State    State
}

// Owns reports whether the run holds an issue: it claimed it, and bd still
// shows that claim.
func (r *Run) Owns(issue *beads.Issue) bool {
	b := r.Beads[issue.ID]
	return b != nil && b.Prior != nil && beads.RunHolding(issue) == r.ID
}

// Derive computes the view of r from every issue of its beads workspace. It
// fails as beads.BuildGraph does: a cycle, or a target that is gone.
func Derive(r *Run, issues []beads.Issue) (*View, error) {
	graph, err := beads.BuildGraph(issues, r.Target, beads.GraphOptions{
		AllStates: true,
		Own:       r.Owns,
		Done:      func(id string) bool { return r.Beads[id].Done() },
	})
	if err != nil {
		return nil, err
	}
	index := make(map[string]*beads.Issue, len(issues))
	for i := range issues {
		index[issues[i].ID] = &issues[i]
	}
	v := &View{Graph: graph}
	inScope := map[string]bool{}
	for i := range graph.Beads {
		b := &graph.Beads[i]
		inScope[b.ID] = true
		r.settle(b, index[b.ID])
	}
	r.settleEpic(graph)

	graph.Counts = beads.GraphCounts{}
	for _, b := range graph.Beads {
		graph.Counts.Add(b.State)
		v.Beads = append(v.Beads, r.statusBead(b))
	}
	// Hold warnings are about a bead somebody could start.
	graph.Warnings = slices.DeleteFunc(graph.Warnings, func(w beads.GraphWarning) bool {
		e := r.Beads[w.Bead]
		return e != nil && e.State != "" && w.Code != beads.WarnDecisionOpen &&
			w.Code != beads.WarnExternalDependency && w.Code != beads.WarnMissingDependency
	})
	graph.Warnings = append(graph.Warnings, r.claimWarnings(graph, index)...)
	for _, id := range r.carried(inScope) {
		v.Beads = append(v.Beads, r.carriedBead(id, index[id]))
	}
	v.Next = next(graph.Beads)
	v.Progress = r.progress(graph, index)
	v.State = r.runState(graph, v.Next)
	return v, nil
}

// Apply records what a view says of the run as a whole: its state, its
// progress and the counts of its beads' states.
func (r *Run) Apply(v *View) {
	counts := v.Graph.Counts
	r.State, r.Progress, r.Counts = v.State, v.Progress, &counts
}

// settle turns a bead's graph state into its state in the run. A stored
// state counts before the graph. While the run lives, nothing is ready for
// it unless it holds the bead.
func (r *Run) settle(b *beads.GraphBead, issue *beads.Issue) {
	var stored string
	if e := r.Beads[b.ID]; e != nil {
		stored = e.State
	}
	switch {
	case stored == stateLanded, stored != "" && b.State != beads.GraphClosed:
		b.State, b.HeldBy = stored, nil
	case b.State == beads.GraphReady && !r.State.Terminal() && !r.Owns(issue):
		b.State = beads.GraphWaiting
	}
}

// claimWarnings says why a waiting bead that the run does not hold cannot
// become ready by itself.
func (r *Run) claimWarnings(graph *beads.Graph, index map[string]*beads.Issue) []beads.GraphWarning {
	var out []beads.GraphWarning
	if r.State.Terminal() {
		return nil
	}
	for _, b := range graph.Beads {
		issue := index[b.ID]
		if b.State != beads.GraphWaiting && b.State != beads.GraphBlockedByRun || r.Owns(issue) {
			continue
		}
		ok, why := beads.Claimable(issue)
		if ok {
			why = "not claimed yet"
			if e := r.Beads[b.ID]; e != nil && e.ClaimError != "" {
				why = "the claim failed: " + e.ClaimError
			}
		}
		out = append(out, beads.GraphWarning{Code: WarnNotClaimed, Bead: b.ID,
			Detail: fmt.Sprintf("run %s does not hold %s: %s", r.ID, b.ID, why)})
	}
	return out
}

// settleEpic gives an epic target, which has no flow of its own, the state
// done_on_branch once all the rest of its scope is finished. It is derived
// each time, so a bead that joins takes it back.
func (r *Run) settleEpic(graph *beads.Graph) {
	var target *beads.GraphBead
	for i := range graph.Beads {
		b := &graph.Beads[i]
		switch {
		case b.ID == graph.Target:
			target = b
		case b.State != beads.GraphClosed && b.State != stateDoneOnBranch && b.State != stateLanded:
			return
		}
	}
	if !r.State.Terminal() && target != nil && target.Type == typeEpic && target.State == beads.GraphReady {
		target.State = stateDoneOnBranch
		graph.Warnings = slices.DeleteFunc(graph.Warnings, func(w beads.GraphWarning) bool {
			return w.Bead == target.ID
		})
	}
}

func (r *Run) statusBead(b beads.GraphBead) StatusBead {
	out := StatusBead{GraphBead: b}
	if e := r.Beads[b.ID]; e != nil {
		out.Flow, out.Commits, out.AddedBy, out.Note = e.Flow, e.Commits, e.AddedBy, e.Note
	}
	return out
}

// carried are the beads that stay in the run although they left its scope.
func (r *Run) carried(inScope map[string]bool) []string {
	var out []string
	for id, e := range r.Beads {
		if !inScope[id] && e.Note == NoteCarried {
			out = append(out, id)
		}
	}
	slices.SortFunc(out, beads.CompareIDs)
	return out
}

func (r *Run) carriedBead(id string, issue *beads.Issue) StatusBead {
	b := beads.GraphBead{ID: id, State: r.Beads[id].State, Labels: []string{}, Needs: []string{}, NeededBy: []string{}}
	if issue != nil {
		b.Title, b.Type, b.Priority = issue.Title, issue.IssueType, issue.Priority
		b.Status, b.Assignee = issue.Status, issue.Assignee
		b.Labels = append(b.Labels, issue.Labels...)
	}
	return r.statusBead(b)
}

func next(list []beads.GraphBead) Next {
	n := Next{Ready: []string{}, NeedsDecision: []string{}, BlockedByRun: []string{}, Failed: []string{}}
	for _, b := range list {
		switch b.State {
		case beads.GraphReady:
			n.Ready = append(n.Ready, b.ID)
		case beads.GraphNeedsDecision:
			n.NeedsDecision = append(n.NeedsDecision, b.ID)
		case beads.GraphBlockedByRun:
			n.BlockedByRun = append(n.BlockedByRun, b.ID)
		case stateFailed:
			n.Failed = append(n.Failed, b.ID)
		}
	}
	return n
}

// progress counts the run's own work: every bead it claimed or has a state
// for. Done are those finished on the branch or closed.
func (r *Run) progress(graph *beads.Graph, index map[string]*beads.Issue) Progress {
	// An epic target is done by derivation, which only the graph knows.
	derived := map[string]bool{}
	for _, b := range graph.Beads {
		derived[b.ID] = b.State == stateDoneOnBranch
	}
	var p Progress
	for id, e := range r.Beads {
		if e.Prior == nil && e.State == "" {
			continue
		}
		p.Total++
		if e.Done() || derived[id] || (index[id] != nil && index[id].Status == "closed") {
			p.Done++
		}
	}
	return p
}

// runState applies section 2.5. The states of a land, and the end states,
// are set by the verb that causes them and stay.
func (r *Run) runState(graph *beads.Graph, n Next) State {
	if r.State.Terminal() || r.State == StateLanding || r.State == StateLandFailed {
		return r.State
	}
	for _, b := range graph.Beads {
		if b.ID == graph.Target && (b.State == stateDoneOnBranch || b.State == stateLanded || b.State == beads.GraphClosed) {
			return StateReadyToLand
		}
	}
	switch {
	case len(n.Ready) > 0 || graph.Counts.InFlow > 0:
		return StateActive
	case len(n.Failed) > 0:
		return StateStopped
	}
	return StateWaiting
}
