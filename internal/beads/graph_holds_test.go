package beads_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
)

// holds is "code" for every warning on a bead of the graph of target.
func holds(t *testing.T, issues []beads.Issue, target, id string) []string {
	t.Helper()
	g := build(t, issues, target, beads.GraphOptions{AllStates: true})
	if state := beadOf(t, g, id).State; state != "ready" {
		t.Fatalf("%s is %s, want ready", id, state)
	}
	out := []string{}
	for _, w := range g.Warnings {
		if w.Bead == id {
			out = append(out, w.Code)
		}
	}
	return out
}

// gated is a parent q that waits for s, which has the child s.1; q.1 is the
// child of q.
func gated(change ...func(s, child, waiter *beads.Issue)) []beads.Issue {
	s, child, q := issue("x-s"), issue("x-s.1", "parent-child:x-s"), issue("x-q", "waits-for:x-s")
	for _, c := range change {
		c(&s, &child, &q)
	}
	return []beads.Issue{s, child, q, issue("x-q.1", "parent-child:x-q")}
}

func TestGraphParentWaitsForGate(t *testing.T) {
	anyChildren := func(_, _, q *beads.Issue) { q.Dependencies[0].Metadata = `{"gate": "any-children"}` }
	closedChild := func(_, child, _ *beads.Issue) { child.Status = "closed" }
	cases := map[string]struct {
		issues []beads.Issue
		held   bool
	}{
		"open child":                {gated(), true},
		"closed target, open child": {gated(func(s, _, _ *beads.Issue) { s.Status = "closed" }), true},
		"all children closed":       {gated(closedChild), false},
		"childless target":          {[]beads.Issue{issue("x-s"), issue("x-q", "waits-for:x-s"), issue("x-q.1", "parent-child:x-q")}, false},
		"any-children, none closed": {gated(anyChildren), true},
		"any-children, one closed": {append(gated(anyChildren, closedChild),
			issue("x-s.2", "parent-child:x-s")), false},
		"all-children, one closed": {append(gated(closedChild), issue("x-s.2", "parent-child:x-s")), true},
	}
	for name, tc := range cases {
		want := []string{}
		if tc.held {
			want = []string{"parent_blocked"}
		}
		if got := holds(t, tc.issues, "x-q.1", "x-q.1"); !slices.Equal(got, want) {
			t.Errorf("%s: warnings %v, want %v", name, got, want)
		}
	}
	g := build(t, gated(), "x-q.1", beads.GraphOptions{})
	for _, part := range []string{"its parent x-q waits for the children of x-s (waits-for)", "x-s.1 is not closed"} {
		if w := warningsOf(g, "parent_blocked"); len(w) != 1 || !strings.Contains(w[0].Detail, part) {
			t.Errorf("detail = %v, want %q", w, part)
		}
	}
}

// The bead waited for is closed, so the graph has nothing to wait for, and
// its child is not in the bead's needs.
func TestGraphOwnWaitsForGate(t *testing.T) {
	issues := []beads.Issue{closed(issue("x-s")), issue("x-s.1", "parent-child:x-s"), issue("x-t", "waits-for:x-s")}
	if got := holds(t, issues, "x-t", "x-t"); !slices.Equal(got, []string{"waits_for_gate"}) {
		t.Errorf("warnings = %v", got)
	}
	issues[1] = closed(issues[1])
	if got := holds(t, issues, "x-t", "x-t"); len(got) != 0 {
		t.Errorf("open gate: warnings = %v", got)
	}
}

func TestGraphParentBlockReach(t *testing.T) {
	chain := func(dep string) []beads.Issue {
		return []beads.Issue{issue("x-g", dep), issue("x-b"), issue("x-p", "parent-child:x-g"), issue("x-c", "parent-child:x-p")}
	}
	for _, dep := range []string{"blocks:x-b", "conditional-blocks:x-b"} {
		if got := holds(t, chain(dep), "x-c", "x-c"); !slices.Equal(got, []string{"parent_blocked"}) {
			t.Errorf("grandparent %s: warnings = %v", dep, got)
		}
	}
	// bd passes nothing through a closed parent.
	issues := chain("blocks:x-b")
	issues[2] = closed(issues[2])
	if got := holds(t, issues, "x-c", "x-c"); len(got) != 0 {
		t.Errorf("closed parent in between: warnings = %v", got)
	}
}

func TestGraphInProgressWithNoAssignee(t *testing.T) {
	g := build(t, []beads.Issue{claimed(issue("x-t"), "", nil)}, "x-t", beads.GraphOptions{})
	if w := warningsOf(g, "status_not_open"); len(w) != 1 || !strings.Contains(w[0].Detail, "in_progress with no assignee") {
		t.Errorf("warnings = %v", g.Warnings)
	}
}

func TestGraphDeferredUntil(t *testing.T) {
	future, past := time.Date(2999, 1, 2, 3, 4, 5, 0, time.UTC), time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	// g is the parent of p, p of c. at defers one of the three.
	family := func(at int, when time.Time) []beads.Issue {
		issues := []beads.Issue{issue("x-g"), issue("x-p", "parent-child:x-g"), issue("x-c", "parent-child:x-p")}
		issues[at].DeferUntil = &when
		return issues
	}
	closedParent := family(1, future)
	closedParent[1] = closed(closedParent[1])
	for name, tc := range map[string]struct {
		issues []beads.Issue
		held   bool
	}{
		"itself":        {family(2, future), true},
		"parent":        {family(1, future), true},
		"closed parent": {closedParent, true},
		"grandparent":   {family(0, future), false},
		"in the past":   {family(2, past), false},
	} {
		want := []string{}
		if tc.held {
			want = []string{"deferred_until"}
		}
		if got := holds(t, tc.issues, "x-c", "x-c"); !slices.Equal(got, want) {
			t.Errorf("%s: warnings %v, want %v", name, got, want)
		}
	}
	g := build(t, family(1, future), "x-c", beads.GraphOptions{})
	equal(t, "detail", warningsOf(g, "deferred_until")[0].Detail,
		"x-c has nothing to wait for, but its parent x-p is deferred until 2999-01-02T03:04:05Z, so `bd ready` does not offer it")
}

func TestDependencyEdgeMetadataOfAnyShape(t *testing.T) {
	var deps []beads.Dependency
	// bd writes a string. The embedded shape of `bd show` can carry the
	// other issue's metadata object, which is not the edge's.
	data := `[{"depends_on_id":"a","type":"waits-for","metadata":"{\"gate\": \"any-children\"}"},
		{"id":"b","dependency_type":"blocks","metadata":{"k":1}}]`
	if err := json.Unmarshal([]byte(data), &deps); err != nil {
		t.Fatal(err)
	}
	if deps[0].Metadata != `{"gate": "any-children"}` || deps[1].Metadata != "" {
		t.Errorf("metadata = %q, %q", deps[0].Metadata, deps[1].Metadata)
	}
}
