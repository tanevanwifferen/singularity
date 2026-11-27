package beads

// The two readings of "can work on this bead start?", side by side. The
// graph's states follow section 2.2 of the plan. `bd ready` has rules of its
// own, which graph_holds.go copies. They differ on waits-for, and a block or a
// defer on a parent holds a child in bd only.

import "fmt"

// Readings is what each of the two readings holds against one bead.
type Readings struct {
	// PlanWaits are the edges to the beads that the plan's reading still
	// waits for.
	PlanWaits []GraphEdge
	// BDHolds is why bd 1.3.4 would not offer the bead if the run's claim
	// were not on it, apart from the open blocks edges of its own, which
	// PlanWaits has (BDWaitsToo). Each detail is a clause in which "it" is the
	// bead.
	BDHolds []GraphWarning
}

// BDWaitsToo reports whether bd waits for the same bead as the plan's reading
// does for the edge e of PlanWaits. It does for a blocks edge. For waits-for it
// looks at the children of that bead, and it does not hold a parent for its
// open children.
func BDWaitsToo(e GraphEdge) bool { return e.Type == depBlocks || e.Type == depConditionalBlocks }

// ScopeReadings gives the readings of the beads in the scope of target. Only
// opts.Own and opts.Done count: a bead that Done reports is finished for both
// readings. A bead outside the scope has no readings.
func ScopeReadings(issues []Issue, target string, opts GraphOptions) (func(id string) (Readings, bool), error) {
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
	inScope := make(map[string]bool, len(sc.ids))
	for _, id := range sc.ids {
		inScope[id] = true
	}
	return func(id string) (Readings, bool) {
		var r Readings
		if !inScope[id] {
			return r, false
		}
		for _, e := range sc.needs[id] {
			if needed := sc.issues[e.Needs]; needed.Status != statusClosed && !sc.finished(e.Needs) {
				r.PlanWaits = append(r.PlanWaits, e)
			}
		}
		var gates []string
		for _, d := range sc.issues[id].Dependencies {
			if d.Kind() != depWaitsFor {
				continue
			}
			if reason := sc.gateHold(d); reason != "" {
				gates = append(gates, reason)
			}
		}
		for _, h := range sc.bdHolds(sc.bead(id), gates) {
			r.BDHolds = append(r.BDHolds, GraphWarning{Code: h.code, Bead: id, Detail: h.why})
		}
		return r, true
	}, nil
}
