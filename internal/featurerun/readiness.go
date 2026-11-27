package featurerun

// Which beads one flow of a run may take (plan section 3.3).

import (
	"fmt"
	"slices"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
)

// Refusal is why `feature flow` cannot take a set of beads.
type Refusal struct{ Problems []string }

func (r *Refusal) Error() string {
	return "no flow was started: " + strings.Join(r.Problems, "; ")
}

// CheckFlow reports why one flow of the run cannot take the beads ids, as a
// *Refusal that names every bead in the way. view is the run's view of
// issues, the whole listing. Each bead must be ready, or failed, or need only
// beads that are finished or among ids.
func (r *Run) CheckFlow(view *View, issues []beads.Issue, ids []string) error {
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	// The beads of one flow are done together, so none of them waits for
	// another, in either reading.
	readings, err := beads.ScopeReadings(issues, r.Target, beads.GraphOptions{
		Own:  r.Owns,
		Done: func(id string) bool { return set[id] || r.Beads[id].Done() },
	})
	if err != nil {
		return err
	}
	index := make(map[string]*beads.Issue, len(issues))
	for i := range issues {
		index[issues[i].ID] = &issues[i]
	}
	refusal := &Refusal{}
	for _, id := range ids {
		why := r.stateRefusal(view, index[id], id)
		if why == "" {
			reading, inScope := readings(id)
			if !inScope {
				why = fmt.Sprintf("%s is not in the scope of run %s", id, r.ID)
			} else {
				why = flowReadiness(id, reading)
			}
		}
		if why != "" {
			refusal.Problems = append(refusal.Problems, why)
		}
	}
	if len(refusal.Problems) > 0 {
		return refusal
	}
	return nil
}

// stateRefusal is why the bead's state in the run keeps it out of any flow,
// or "".
func (r *Run) stateRefusal(view *View, issue *beads.Issue, id string) string {
	i := slices.IndexFunc(view.Beads, func(b StatusBead) bool { return b.ID == id })
	if i < 0 {
		return fmt.Sprintf("%s is not in the scope of run %s", id, r.ID)
	}
	b := view.Beads[i]
	if id == r.Target && b.Type == typeEpic {
		return fmt.Sprintf("%s is the run's epic target, which has no flow of its own: it is done when all "+
			"its scope is", id)
	}
	switch b.State {
	case beads.GraphClosed, beads.GraphNeedsDecision, beads.GraphHeld, stateInFlow, stateDoneOnBranch, stateLanded:
		return fmt.Sprintf("%s is %s%s", id, b.State, holderText(b.HeldBy))
	case beads.GraphBlockedByRun:
		return fmt.Sprintf("%s is blocked_by_run%s", id, holderText(b.HeldBy))
	}
	if !r.Owns(issue) {
		for _, w := range view.Graph.Warnings {
			if w.Code == WarnNotClaimed && w.Bead == id {
				return w.Detail
			}
		}
		return fmt.Sprintf("run %s does not hold %s", r.ID, id)
	}
	return ""
}

func holderText(h *beads.HeldBy) string {
	switch {
	case h == nil:
		return ""
	case h.Bead != "":
		return fmt.Sprintf(": it needs %s, which run %s holds", h.Bead, h.Run)
	case h.Run != "":
		return ": run " + h.Run + " holds it"
	}
	return ": " + h.Actor + " holds it"
}

// flowReadiness is the readiness rule of `feature flow`, and the only place
// that has it. It returns why bead id cannot start, or "". Whenever one
// reading holds something against the bead that the other does not, the
// answer says that they disagree and names what each side holds.
//
// OPEN POINT for the owner (plan, implementation note 18): for "X waits-for
// Y" the plan reads "Y is needed", while bd 1.3.4 gates X on the children of
// Y. Until the owner chooses, a bead is ready only when both readings allow
// it. A choice for one reading is a change here: ignore the other's holds on
// waits-for.
func flowReadiness(id string, r beads.Readings) string {
	var both, plan, bd, whyBDAllows []string
	for _, e := range r.PlanWaits {
		need := fmt.Sprintf("%s (%s)", e.Needs, e.Type)
		if beads.BDWaitsToo(e) {
			both = append(both, need)
			continue
		}
		plan = append(plan, need)
		why := "bd does not hold a parent for its open children"
		if e.Type == "waits-for" {
			why = "bd's waits-for gate is on the children of the bead waited for and is open"
		}
		if !slices.Contains(whyBDAllows, why) {
			whyBDAllows = append(whyBDAllows, why)
		}
	}
	for _, hold := range r.BDHolds {
		bd = append(bd, hold.Detail)
	}

	var shared string
	if len(both) > 0 {
		shared = fmt.Sprintf("%s needs %s, which is neither done nor in --beads", id, strings.Join(both, ", "))
	}
	if len(plan) == 0 && len(bd) == 0 {
		return shared
	}
	disagree := fmt.Sprintf("the two readings of %s disagree: ", id)
	planNeeds := "the plan's rule (section 2.2) says it needs " + strings.Join(plan, ", ")
	bdSays := strings.Join(bd, "; and ")
	// With a need that both have, neither side allows the bead.
	if shared == "" {
		switch {
		case len(plan) == 0:
			return disagree + "the plan's rule (section 2.2) allows it, but bd does not: " + bdSays
		case len(bd) == 0:
			// With a bd hold on one of the edges, bd would not offer it.
			return disagree + "bd would offer it, because " + strings.Join(whyBDAllows, " and ") + ", but " +
				planNeeds + ": finish that first or put it in --beads, or remove a dependency that is wrong"
		}
	}
	var sides []string
	if len(plan) > 0 {
		sides = append(sides, "only "+planNeeds+", which is neither done nor in --beads")
	}
	if len(bd) > 0 {
		sides = append(sides, "only bd holds it, because "+bdSays)
	}
	out := disagree + strings.Join(sides, "; ")
	if shared != "" {
		out = shared + "; and " + out
	}
	return out
}
