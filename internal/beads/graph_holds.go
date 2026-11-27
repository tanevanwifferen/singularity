package beads

// What bd knows against a bead that the graph calls ready. The graph's states
// follow section 2.2 of the plan, which is not the rule of `bd ready`: a
// warning names each case where bd 1.3.4 does not offer such a bead.

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// readyWarnings are the reasons not to start work on a ready bead as it is.
func (sc *scope) readyWarnings(b *GraphBead) []GraphWarning {
	var own []string
	if reason := sc.holdBack(sc.issues[b.ID]); reason != "" {
		own = []string{reason}
	}
	var out []GraphWarning
	for _, h := range sc.bdHolds(b, own) {
		out = append(out, GraphWarning{Code: h.code, Bead: b.ID, Detail: h.warning})
	}
	return out
}

// bdHold is one thing bd 1.3.4 has against a bead. why is a clause in which
// "it" is the bead; warning is the graph's text for a bead that it calls ready.
type bdHold struct{ code, why, warning string }

// bdHolds are the things bd has against a bead. own are the holds of the
// bead's own dependencies, each the rest of a sentence about it.
func (sc *scope) bdHolds(b *GraphBead, own []string) []bdHold {
	var out []bdHold
	hold := func(code, why, warning string) {
		out = append(out, bdHold{code: code, why: why, warning: warning})
	}
	const notOffered = "`bd ready` does not offer it"
	if b.Type == typeGate {
		hold(WarnGateOpen, "it is a bd gate, not work",
			b.ID+" is a bd gate, not work: it is resolved in bd, so do not start a flow on it")
	} else if kind := recordKind(sc.issues[b.ID]); kind != "" {
		why := fmt.Sprintf("it is a bd record (%s), not work", kind)
		hold(WarnNotWork, why, fmt.Sprintf("%s is a bd record (%s), not work: %s, so do not start a flow on it",
			b.ID, kind, notOffered))
	}
	switch {
	case sc.own(sc.issues[b.ID]):
		// in_progress is the viewing run's own claim.
	case b.Status == statusInProgress:
		// With an assignee the bead is held, not ready.
		why := "it is in_progress with no assignee: somebody may be working on it"
		hold(WarnStatusNotOpen, why,
			fmt.Sprintf("%s has nothing to wait for, but %s, and %s", b.ID, why, notOffered))
	case b.Status != statusOpen:
		why := fmt.Sprintf("its status is %q", b.Status)
		hold(WarnStatusNotOpen, why,
			fmt.Sprintf("%s has nothing to wait for, but %s, so %s", b.ID, why, notOffered))
	}
	graphHold := func(code, why string) {
		hold(code, why,
			fmt.Sprintf("%s has nothing to wait for in this graph, but %s, so %s", b.ID, why, notOffered))
	}
	// A ready bead has no open blocker of its own in the graph, but the bead
	// it waits for may be closed and still have open children.
	for _, reason := range own {
		graphHold(WarnWaitsForGate, "it "+reason)
	}
	if parent, reason := sc.blockedAncestor(b.ID); parent != "" {
		graphHold(WarnParentBlocked, fmt.Sprintf("its parent %s %s", parent, reason))
	}
	if holder, until := sc.deferral(b.ID, time.Now()); holder != "" {
		who := "it"
		if holder != b.ID {
			who = "its parent " + holder
		}
		why := fmt.Sprintf("%s is deferred until %s", who, until.UTC().Format(time.RFC3339))
		hold(WarnDeferredUntil, why,
			fmt.Sprintf("%s has nothing to wait for, but %s, so %s", b.ID, why, notOffered))
	}
	return out
}

// holdBack says what makes bd count the issue as blocked, or "". It is the
// rest of a sentence whose subject is the issue.
func (sc *scope) holdBack(issue *Issue) string {
	for _, d := range issue.Dependencies {
		to := d.TargetID()
		switch d.Kind() {
		case depBlocks, depConditionalBlocks:
			if other := sc.issues[to]; other != nil && other.Status != statusClosed && !sc.finished(to) {
				return "is blocked by " + to
			}
		case depWaitsFor:
			if reason := sc.gateHold(d); reason != "" {
				return reason
			}
		}
	}
	return ""
}

// gateHold says what keeps the gate of a waits-for edge closed, or "".
func (sc *scope) gateHold(d Dependency) string {
	open := sc.gateKeptBy(d)
	if len(open) == 0 {
		return ""
	}
	return fmt.Sprintf("waits for the children of %s (waits-for), and bd's gate is closed while %s "+
		"is not closed", d.TargetID(), strings.Join(open, ", "))
}

// gateKeptBy lists the children that keep the gate of a waits-for edge
// closed; none means the gate is open. bd gates on the children of the bead
// waited for, whatever the state of that bead itself: on all of them, or,
// with the any-children gate, until one is closed.
func (sc *scope) gateKeptBy(d Dependency) []string {
	var open []string
	for _, child := range sc.children[d.TargetID()] {
		switch {
		case sc.issues[child].Status != statusClosed && !sc.finished(child):
			open = append(open, child)
		case d.Metadata.anyChildren():
			return nil
		}
	}
	slices.SortFunc(open, CompareIDs)
	return open
}

// blockedAncestor finds a parent, at any height, that bd counts as blocked.
// bd passes such a block down to the children, but nothing passes through a
// closed parent.
func (sc *scope) blockedAncestor(id string) (parent, reason string) {
	seen := map[string]bool{id: true}
	queue := []string{id}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, to := range sc.parents(current) {
			if seen[to] || sc.issues[to].Status == statusClosed {
				continue
			}
			seen[to] = true
			queue = append(queue, to)
			if reason := sc.holdBack(sc.issues[to]); reason != "" {
				return to, reason
			}
		}
	}
	return "", ""
}

// deferral finds what defers the bead past now: its own defer_until, or that
// of a direct parent. It counts whatever the status is, a closed parent's
// too, and does not reach a grandchild.
func (sc *scope) deferral(id string, now time.Time) (string, time.Time) {
	for _, holder := range append([]string{id}, sc.parents(id)...) {
		if until := sc.issues[holder].DeferUntil; until != nil && until.After(now) {
			return holder, *until
		}
	}
	return "", time.Time{}
}

// parents are the parents of a bead that are in the workspace.
func (sc *scope) parents(id string) []string {
	var out []string
	for _, d := range sc.issues[id].Dependencies {
		if d.Kind() == depParentChild && sc.issues[d.TargetID()] != nil {
			out = append(out, d.TargetID())
		}
	}
	return out
}
