package beads

// The graph of a target bead: the target plus every bead it needs, directly
// or transitively (docs/plans/beads-feature-runs.md, section 2.2). This file
// has the types, the closure and the cycle check; graph_state.go gives each
// bead its state and layer. Both are pure functions over a full listing.

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// The state of a bead in a graph. These are the states bd data alone can
// give.
const (
	GraphClosed        = "closed"
	GraphWaiting       = "waiting"
	GraphReady         = "ready"
	GraphNeedsDecision = "needs_decision"
	GraphBlockedByRun  = "blocked_by_run"
	GraphHeld          = "held"
)

// The states that only a feature run record gives (internal/featurerun).
const (
	GraphInFlow       = "in_flow"
	GraphDoneOnBranch = "done_on_branch"
	GraphFailed       = "failed"
	GraphLanded       = "landed"
)

// How a bead came into the graph.
const (
	ViaTarget     = "target"
	ViaChild      = "child"
	ViaDependency = "dependency"
)

// The codes of GraphWarning.
const (
	WarnDecisionOpen       = "decision_open"
	WarnExternalDependency = "external_dependency"
	WarnMissingDependency  = "missing_dependency"
	WarnParentBlocked      = "parent_blocked"
	WarnStatusNotOpen      = "status_not_open"
	WarnDepthLimit         = "depth_limit"
	WarnGateOpen           = "gate_open"
	WarnWaitsForGate       = "waits_for_gate"
	WarnDeferredUntil      = "deferred_until"
	WarnNotWork            = "not_work"
)

const (
	depParentChild       = "parent-child"
	depBlocks            = "blocks"
	depConditionalBlocks = "conditional-blocks"
	depWaitsFor          = "waits-for"
	typeDecision         = "decision"
	typeGate             = "gate"
	statusOpen           = "open"
	statusInProgress     = "in_progress"
	statusClosed         = "closed"
	externalPrefix       = "external:"
)

// needKinds are the dependency types that make the other bead needed.
// parent-child is followed too, but only from the parent down.
var needKinds = map[string]bool{depBlocks: true, depConditionalBlocks: true, depWaitsFor: true}

// GraphOptions narrows what a graph shows. It never changes a state, a
// layer, a count, a warning about the scope or the cycle check.
type GraphOptions struct {
	// AllStates shows closed beads, which are hidden otherwise.
	AllStates bool `json:"all_states,omitempty"`
	// Depth, when above 0, shows only the beads at most that many edges
	// from the target.
	Depth int `json:"depth,omitempty"`

	// Own and Done are the view of a feature run on its own graph. The
	// daemon sets them; they never travel. Own reports a bead the run
	// holds: its claim is not a hold. Done reports a bead that is finished
	// on the run's branch: nothing waits for it, although bd has it open.
	Own  func(*Issue) bool    `json:"-"`
	Done func(id string) bool `json:"-"`
}

// HeldBy says who stands in the way of a bead. Run or Actor is set. Bead is
// set when the holder holds a bead this one needs, not this one.
type HeldBy struct {
	Run   string `json:"run,omitempty"`
	Actor string `json:"actor,omitempty"`
	Bead  string `json:"bead,omitempty"`
}

// GraphBead is one bead of a graph.
type GraphBead struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Type     string   `json:"type"`
	Priority int      `json:"priority"`
	Status   string   `json:"status"`
	Assignee string   `json:"assignee"`
	Labels   []string `json:"labels"`
	State    string   `json:"state"`
	Layer    int      `json:"layer"`
	Via      string   `json:"via"`
	Needs    []string `json:"needs"`
	NeededBy []string `json:"needed_by"`
	HeldBy   *HeldBy  `json:"held_by"`
}

// GraphEdge says that From needs Needs. For parent-child, From is the parent.
type GraphEdge struct {
	From  string `json:"from"`
	Needs string `json:"needs"`
	Type  string `json:"type"`
}

// GraphOverlap is a bead of the graph that a feature run holds. Branch and
// State are the bead's singl.branch and singl.state metadata.
type GraphOverlap struct {
	Bead   string `json:"bead"`
	Run    string `json:"run"`
	Branch string `json:"branch"`
	State  string `json:"state"`
}

// GraphWarning is something the graph does not show by its states alone.
type GraphWarning struct {
	Code   string `json:"code"`
	Bead   string `json:"bead"`
	Detail string `json:"detail"`
}

// GraphCounts counts the whole scope, hidden beads included.
type GraphCounts struct {
	Total         int `json:"total"`
	Ready         int `json:"ready"`
	Waiting       int `json:"waiting"`
	NeedsDecision int `json:"needs_decision"`
	BlockedByRun  int `json:"blocked_by_run"`
	Held          int `json:"held,omitempty"`
	Closed        int `json:"closed"`
	// The states of a feature run's view.
	InFlow       int `json:"in_flow,omitempty"`
	DoneOnBranch int `json:"done_on_branch,omitempty"`
	Failed       int `json:"failed,omitempty"`
	Landed       int `json:"landed,omitempty"`
}

// Graph is the answer to `singl beads graph`.
type Graph struct {
	Project  string `json:"project"`
	Repo     string `json:"repo,omitempty"`
	BeadsDir string `json:"beads_dir"`
	Target   string `json:"target"`
	// Run is the live feature run that has this target, or null. The states
	// stay those of bd; `feature status` has the run's own.
	Run *string `json:"run"`
	// Beads is ordered by layer, then ID.
	Beads    []GraphBead    `json:"beads"`
	Layers   [][]string     `json:"layers"`
	Edges    []GraphEdge    `json:"edges"`
	Overlaps []GraphOverlap `json:"overlaps"`
	Warnings []GraphWarning `json:"warnings"`
	Counts   GraphCounts    `json:"counts"`
}

// CycleError is a dependency cycle inside a graph's scope.
type CycleError struct {
	Target string
	// Steps is the cycle: each step's Needs is the next one's From, and the
	// last one's Needs is the first one's From.
	Steps []GraphEdge
}

func (e *CycleError) Error() string {
	parts := make([]string, len(e.Steps))
	for i, s := range e.Steps {
		parts[i] = fmt.Sprintf("%s needs %s (%s)", s.From, s.Needs, s.Type)
	}
	return fmt.Sprintf("dependency cycle in the graph of %s: %s. Break it with `singl beads dep remove` "+
		"(for parent-child, --id is the child and --on the parent)", e.Target, strings.Join(parts, ", "))
}

// scope is the closure of a target.
type scope struct {
	target string
	// own and finished are GraphOptions.Own and .Done, never nil.
	own      func(*Issue) bool
	finished func(string) bool
	issues   map[string]*Issue // every issue of the workspace
	// children holds every issue's children, in the scope or not.
	children map[string][]string
	// ids is the scope in CompareIDs order.
	ids []string
	// needs holds each scope bead's edges, ordered by the needed ID.
	needs    map[string][]GraphEdge
	via      map[string]string
	distance map[string]int // edges from the target
	warnings []GraphWarning
}

// closure walks the needed edges breadth first from target, which must be in
// issues.
func closure(issues map[string]*Issue, target string) *scope {
	children := map[string][]string{}
	for id, issue := range issues {
		for _, d := range issue.Dependencies {
			if d.Kind() == depParentChild {
				children[d.TargetID()] = append(children[d.TargetID()], id)
			}
		}
	}
	sc := &scope{
		target: target, issues: issues, children: children, needs: map[string][]GraphEdge{},
		own: func(*Issue) bool { return false }, finished: func(string) bool { return false },
		via: map[string]string{target: ViaTarget}, distance: map[string]int{target: 0},
	}
	queue := []string{target}
	follow := func(from, to, kind string) {
		sc.needs[from] = append(sc.needs[from], GraphEdge{From: from, Needs: to, Type: kind})
		if _, seen := sc.distance[to]; !seen {
			sc.distance[to] = sc.distance[from] + 1
			sc.via[to] = ViaDependency
			queue = append(queue, to)
		}
		// A bead reached both ways counts as a child.
		if kind == depParentChild && to != target {
			sc.via[to] = ViaChild
		}
	}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		sc.ids = append(sc.ids, id)
		for _, d := range issues[id].Dependencies {
			to, kind := d.TargetID(), d.Kind()
			switch {
			case !needKinds[kind]:
			case strings.HasPrefix(to, externalPrefix):
				sc.warnings = append(sc.warnings, GraphWarning{Code: WarnExternalDependency, Bead: id,
					Detail: fmt.Sprintf("%s depends on %s (%s), outside this beads workspace: not followed, "+
						"and its state does not count", id, to, kind)})
			case issues[to] == nil:
				sc.warnings = append(sc.warnings, GraphWarning{Code: WarnMissingDependency, Bead: id,
					Detail: fmt.Sprintf("%s depends on %s (%s), which is not in this beads workspace: not followed, "+
						"and its state does not count", id, to, kind)})
			default:
				follow(id, to, kind)
			}
		}
		slices.SortFunc(children[id], CompareIDs)
		for _, child := range children[id] {
			follow(id, child, depParentChild)
		}
	}
	slices.SortFunc(sc.ids, CompareIDs)
	for _, edges := range sc.needs {
		slices.SortFunc(edges, func(a, b GraphEdge) int {
			if c := CompareIDs(a.Needs, b.Needs); c != 0 {
				return c
			}
			return strings.Compare(a.Type, b.Type)
		})
	}
	slices.SortStableFunc(sc.warnings, func(a, b GraphWarning) int {
		if c := CompareIDs(a.Bead, b.Bead); c != 0 {
			return c
		}
		return strings.Compare(a.Detail, b.Detail)
	})
	return sc
}

// cycle returns one cycle of the scope, or nil. The answer does not depend
// on the order of the listing.
func (sc *scope) cycle() []GraphEdge {
	const onPath, done = 1, 2
	mark := map[string]int{}
	var path, found []GraphEdge
	var walk func(id string) bool
	walk = func(id string) bool {
		mark[id] = onPath
		for _, e := range sc.needs[id] {
			switch mark[e.Needs] {
			case onPath:
				start := len(path)
				for i, step := range path {
					if step.From == e.Needs {
						start = i
						break
					}
				}
				found = append(append([]GraphEdge{}, path[start:]...), e)
				return true
			case 0:
				path = append(path, e)
				if walk(e.Needs) {
					return true
				}
				path = path[:len(path)-1]
			}
		}
		mark[id] = done
		return false
	}
	// Every bead of the scope is reachable from the target.
	walk(sc.target)
	return found
}

// CompareIDs orders issue IDs the way a person reads them: the dotted parts
// are compared one by one, numbers as numbers, so x-e1.2 comes before
// x-e1.10.
func CompareIDs(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		an, aerr := strconv.Atoi(as[i])
		bn, berr := strconv.Atoi(bs[i])
		if aerr == nil && berr == nil && an != bn {
			return an - bn
		}
		if c := strings.Compare(as[i], bs[i]); c != 0 {
			return c
		}
	}
	return len(as) - len(bs)
}
