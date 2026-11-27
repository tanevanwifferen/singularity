package beads_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
)

// issue builds one issue of a fixture graph. Each dependency is "id" (blocks)
// or "type:id", as `bd create --deps` writes them.
func issue(id string, deps ...string) beads.Issue {
	i := beads.Issue{ID: id, Title: "Title of " + id, Status: "open", IssueType: "task", Priority: 2}
	for _, d := range deps {
		kind, target, ok := strings.Cut(d, ":")
		if !ok || kind == "external" {
			kind, target = "blocks", d
		}
		i.Dependencies = append(i.Dependencies, beads.Dependency{IssueID: id, DependsOnID: target, Type: kind})
	}
	return i
}

func with(i beads.Issue, change func(*beads.Issue)) beads.Issue {
	change(&i)
	return i
}

func closed(i beads.Issue) beads.Issue {
	return with(i, func(i *beads.Issue) { i.Status = "closed" })
}

func claimed(i beads.Issue, assignee string, meta beads.Metadata) beads.Issue {
	return with(i, func(i *beads.Issue) { i.Status, i.Assignee, i.Metadata = "in_progress", assignee, meta })
}

// epicGraph is an epic with children, one outside dependency, a decision and
// a bead outside that depends on the epic's work.
func epicGraph() []beads.Issue {
	return []beads.Issue{
		with(issue("x-e"), func(i *beads.Issue) { i.IssueType = "epic" }),
		issue("x-e.1", "parent-child:x-e"),
		issue("x-e.2", "parent-child:x-e", "x-e.1"),
		issue("x-e.10", "parent-child:x-e", "x-out", "x-dec"),
		issue("x-out"),
		with(issue("x-dec"), func(i *beads.Issue) { i.IssueType = "decision" }),
		issue("x-dependent", "x-e.2"),
		issue("x-epicwaiter", "x-e"),
		issue("x-unrelated"),
	}
}

func build(t *testing.T, issues []beads.Issue, target string, opts beads.GraphOptions) *beads.Graph {
	t.Helper()
	g, err := beads.BuildGraph(issues, target, opts)
	if err != nil {
		t.Fatalf("BuildGraph(%s): %v", target, err)
	}
	return g
}

func beadOf(t *testing.T, g *beads.Graph, id string) beads.GraphBead {
	t.Helper()
	for _, b := range g.Beads {
		if b.ID == id {
			return b
		}
	}
	t.Fatalf("bead %s is not in the graph %v", id, g.Layers)
	return beads.GraphBead{}
}

// summary is "id state layer via" for every bead, in the graph's order.
func summary(g *beads.Graph) []string {
	var out []string
	for _, b := range g.Beads {
		out = append(out, strings.Join([]string{b.ID, b.State, string(rune('0' + b.Layer)), b.Via}, " "))
	}
	return out
}

func warningsOf(g *beads.Graph, code string) []beads.GraphWarning {
	var out []beads.GraphWarning
	for _, w := range g.Warnings {
		if w.Code == code {
			out = append(out, w)
		}
	}
	return out
}

func equal(t *testing.T, label string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %#v\nwant %#v", label, got, want)
	}
}

func TestGraphOfEpic(t *testing.T) {
	issues := epicGraph()
	g := build(t, issues, "x-e", beads.GraphOptions{})
	equal(t, "beads", summary(g), []string{
		"x-dec needs_decision 0 dependency",
		"x-e.1 ready 0 child",
		"x-out ready 0 dependency",
		"x-e.2 waiting 1 child",
		"x-e.10 waiting 1 child",
		"x-e waiting 2 target",
	})
	equal(t, "layers", g.Layers, [][]string{{"x-dec", "x-e.1", "x-out"}, {"x-e.2", "x-e.10"}, {"x-e"}})
	equal(t, "epic needs", beadOf(t, g, "x-e").Needs, []string{"x-e.1", "x-e.2", "x-e.10"})
	equal(t, "needed_by", beadOf(t, g, "x-e.1").NeededBy, []string{"x-e", "x-e.2"})
	equal(t, "counts", g.Counts, beads.GraphCounts{Total: 6, Ready: 2, Waiting: 3, NeedsDecision: 1})
	if !slices.Contains(g.Edges, beads.GraphEdge{From: "x-e", Needs: "x-e.1", Type: "parent-child"}) ||
		!slices.Contains(g.Edges, beads.GraphEdge{From: "x-e.2", Needs: "x-e.1", Type: "blocks"}) || len(g.Edges) != 6 {
		t.Errorf("edges = %v", g.Edges)
	}
	equal(t, "decision warning", g.Warnings, []beads.GraphWarning{{Code: "decision_open", Bead: "x-dec",
		Detail: "x-e.10 waits for the owner to close decision x-dec"}})

	// The order of bd's listing changes nothing.
	slices.Reverse(issues)
	equal(t, "reversed listing", build(t, issues, "x-e", beads.GraphOptions{}), g)
}

func TestGraphOfChildTarget(t *testing.T) {
	g := build(t, epicGraph(), "x-e.2", beads.GraphOptions{})
	// Neither the parent epic nor the siblings it would pull in.
	equal(t, "beads", summary(g), []string{"x-e.1 ready 0 dependency", "x-e.2 waiting 1 target"})
}

func TestGraphFollowsOnlySchedulingEdges(t *testing.T) {
	issues := []beads.Issue{
		issue("x-t", "blocks:x-b", "conditional-blocks:x-c", "waits-for:x-w", "related:x-1", "discovered-from:x-2",
			"tracks:x-3", "caused-by:x-4", "validates:x-5", "supersedes:x-6"),
		issue("x-b"), issue("x-c"), issue("x-w"),
		issue("x-1"), issue("x-2"), issue("x-3"), issue("x-4"), issue("x-5"), issue("x-6"),
		// A parent that is not an epic needs its children too.
		issue("x-b.1", "parent-child:x-b"),
	}
	g := build(t, issues, "x-t", beads.GraphOptions{})
	var ids []string
	for _, b := range g.Beads {
		ids = append(ids, b.ID)
	}
	equal(t, "scope", ids, []string{"x-b.1", "x-c", "x-w", "x-b", "x-t"})
}

func TestGraphCycle(t *testing.T) {
	cases := map[string]struct {
		issues []beads.Issue
		want   string
	}{
		// bd lets a waits-for edge close a loop.
		"waits-for": {[]beads.Issue{issue("x-t", "x-a"), issue("x-a", "waits-for:x-b"), issue("x-b", "x-a")},
			"x-a needs x-b (waits-for), x-b needs x-a (blocks)"},
		// And a loop through a parent: the epic needs its child, the child
		// needs a bead that needs the epic. `bd dep cycles` does not see it.
		"through a parent": {[]beads.Issue{issue("x-t"), issue("x-t.1", "parent-child:x-t", "x-a"), issue("x-a", "x-t")},
			"x-t needs x-t.1 (parent-child), x-t.1 needs x-a (blocks), x-a needs x-t (blocks)"},
		"itself": {[]beads.Issue{issue("x-t", "x-t")}, "x-t needs x-t (blocks)"},
	}
	for name, tc := range cases {
		target := "x-t"
		g, err := beads.BuildGraph(tc.issues, target, beads.GraphOptions{})
		var cycle *beads.CycleError
		if g != nil || !errors.As(err, &cycle) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: graph %v, error %v; want a cycle %q", name, g, err, tc.want)
		}
		// Hiding beads does not hide the cycle.
		if _, err := beads.BuildGraph(tc.issues, target, beads.GraphOptions{Depth: 1}); !errors.As(err, &cycle) {
			t.Errorf("%s with --depth: %v", name, err)
		}
	}

	// A cycle outside the scope is not this graph's business.
	build(t, []beads.Issue{issue("x-t"), issue("x-a", "x-b", "x-t"), issue("x-b", "x-a")}, "x-t", beads.GraphOptions{})
	// A diamond is not a cycle.
	build(t, []beads.Issue{issue("x-t", "x-a", "x-b"), issue("x-a", "x-c"), issue("x-b", "x-c"), issue("x-c")},
		"x-t", beads.GraphOptions{})
}

func TestGraphUnknownTarget(t *testing.T) {
	if _, err := beads.BuildGraph(epicGraph(), "x-nope", beads.GraphOptions{}); !errors.Is(err, beads.ErrIssueNotFound) {
		t.Errorf("err = %v", err)
	}
}

func TestGraphClosedBeadsAndDepth(t *testing.T) {
	issues := []beads.Issue{
		issue("x-t", "x-a"), issue("x-a", "x-done"), closed(issue("x-done", "x-deep")), issue("x-deep"),
	}
	g := build(t, issues, "x-t", beads.GraphOptions{})
	// A closed bead is not waited for. What it needed stays in scope.
	equal(t, "hidden", summary(g), []string{"x-a ready 0 dependency", "x-deep ready 0 dependency", "x-t waiting 1 target"})
	equal(t, "needs of a shown bead", beadOf(t, g, "x-a").Needs, []string{})
	equal(t, "counts", g.Counts, beads.GraphCounts{Total: 4, Ready: 2, Waiting: 1, Closed: 1})

	all := build(t, issues, "x-t", beads.GraphOptions{AllStates: true})
	equal(t, "all states", summary(all), []string{
		"x-a ready 0 dependency", "x-deep ready 0 dependency", "x-done closed 0 dependency", "x-t waiting 1 target"})

	near := build(t, issues, "x-t", beads.GraphOptions{Depth: 1})
	equal(t, "depth", summary(near), []string{"x-a ready 0 dependency", "x-t waiting 1 target"})
	equal(t, "depth counts", near.Counts, g.Counts)
	if w := warningsOf(near, "depth_limit"); len(w) != 1 || w[0].Bead != "x-t" || !strings.Contains(w[0].Detail, "hides 1 of") {
		t.Errorf("depth warning = %v", w)
	}

	done := build(t, []beads.Issue{closed(issue("x-t"))}, "x-t", beads.GraphOptions{})
	data, err := json.Marshal(done)
	if err != nil {
		t.Fatal(err)
	}
	// An empty answer has empty arrays, never null.
	for _, want := range []string{`"beads":[]`, `"layers":[]`, `"edges":[]`, `"overlaps":[]`, `"warnings":[]`, `"run":null`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("JSON lacks %s: %s", want, data)
		}
	}
}

func TestGraphHolders(t *testing.T) {
	run := func(state string) beads.Metadata {
		return beads.Metadata{"singl.run": "fr1", "singl.branch": "feat/other", "singl.state": state}
	}
	issues := []beads.Issue{
		with(issue("x-t"), func(i *beads.Issue) { i.IssueType = "epic" }),
		claimed(issue("x-run", "parent-child:x-t"), "singularity", run("queued")),
		issue("x-needsrun", "parent-child:x-t", "x-open", "x-run"),
		issue("x-far", "parent-child:x-t", "x-needsrun"),
		issue("x-open", "parent-child:x-t"),
		claimed(issue("x-alice", "parent-child:x-t"), "alice", nil),
		issue("x-needsalice", "parent-child:x-t", "x-alice"),
		// A plain `flow start --bead` is working on it.
		claimed(issue("x-flow", "parent-child:x-t"), "singularity", nil),
		// What an abandoned run left behind does not hold anything.
		with(issue("x-released", "parent-child:x-t"), func(i *beads.Issue) { i.Metadata = run("queued") }),
		claimed(issue("x-abandoned", "parent-child:x-t"), "singularity", run("abandoned")),
		// Somebody took the bead over from the run.
		claimed(issue("x-taken", "parent-child:x-t"), "bob", run("queued")),
		closed(with(issue("x-landed", "parent-child:x-t"), func(i *beads.Issue) { i.Metadata = run("landed") })),
		claimed(issue("x-nobody", "parent-child:x-t"), "", nil),
	}
	g := build(t, issues, "x-t", beads.GraphOptions{AllStates: true})
	want := map[string]struct {
		state string
		by    *beads.HeldBy
	}{
		"x-run":        {"blocked_by_run", &beads.HeldBy{Run: "fr1"}},
		"x-needsrun":   {"blocked_by_run", &beads.HeldBy{Run: "fr1", Bead: "x-run"}},
		"x-far":        {"waiting", nil},
		"x-t":          {"blocked_by_run", &beads.HeldBy{Run: "fr1", Bead: "x-run"}},
		"x-alice":      {"held", &beads.HeldBy{Actor: "alice"}},
		"x-needsalice": {"waiting", nil},
		"x-flow":       {"held", &beads.HeldBy{Actor: "singularity"}},
		"x-released":   {"ready", nil},
		"x-abandoned":  {"held", &beads.HeldBy{Actor: "singularity"}},
		"x-taken":      {"held", &beads.HeldBy{Actor: "bob"}},
		"x-landed":     {"closed", nil},
		"x-nobody":     {"ready", nil},
	}
	for id, w := range want {
		b := beadOf(t, g, id)
		if b.State != w.state || !reflect.DeepEqual(b.HeldBy, w.by) {
			t.Errorf("%s = %s %+v, want %s %+v", id, b.State, b.HeldBy, w.state, w.by)
		}
	}
	equal(t, "overlaps", g.Overlaps, []beads.GraphOverlap{{Bead: "x-run", Run: "fr1", Branch: "feat/other", State: "queued"}})
	// Hiding beads does not hide the overlap.
	equal(t, "overlaps at depth 0 hidden", len(build(t, issues, "x-t", beads.GraphOptions{}).Overlaps), 1)
}

func TestGraphDecisions(t *testing.T) {
	decision := func(i beads.Issue) beads.Issue {
		return with(i, func(i *beads.Issue) { i.IssueType = "decision" })
	}
	issues := []beads.Issue{
		issue("x-t", "x-a", "x-b"),
		issue("x-a", "x-d"), issue("x-b", "x-d"),
		// Whoever has it, only closing it decides it.
		claimed(decision(issue("x-d")), "owner", nil),
	}
	g := build(t, issues, "x-t", beads.GraphOptions{})
	if b := beadOf(t, g, "x-d"); b.State != "needs_decision" || b.HeldBy != nil {
		t.Errorf("decision = %+v", b)
	}
	equal(t, "dependents", []string{beadOf(t, g, "x-a").State, beadOf(t, g, "x-b").State}, []string{"waiting", "waiting"})
	equal(t, "warning", warningsOf(g, "decision_open")[0].Detail, "x-a, x-b wait for the owner to close decision x-d")

	alone := build(t, []beads.Issue{decision(issue("x-d"))}, "x-d", beads.GraphOptions{})
	equal(t, "decision target", warningsOf(alone, "decision_open")[0].Detail, "the owner must close decision x-d")

	issues[3] = closed(issues[3])
	g = build(t, issues, "x-t", beads.GraphOptions{})
	equal(t, "decided", []string{beadOf(t, g, "x-a").State, beadOf(t, g, "x-b").State}, []string{"ready", "ready"})
	equal(t, "no warnings", g.Warnings, []beads.GraphWarning{})
}

func TestGraphWarnings(t *testing.T) {
	issues := []beads.Issue{
		issue("x-t", "external:other:cap", "x-gone", "x-t.1", "x-gate", "related:external:other:note"),
		with(issue("x-gate"), func(i *beads.Issue) { i.IssueType = "gate" }),
		with(issue("x-t.1", "parent-child:x-epic"), func(i *beads.Issue) { i.Status = "deferred" }),
		// The parent is outside the scope and blocked: bd passes the block
		// down, the graph of the child does not follow it.
		issue("x-epic", "x-blocker"), issue("x-blocker"),
	}
	g := build(t, issues, "x-t", beads.GraphOptions{})
	want := map[string]string{
		"external_dependency": "x-t depends on external:other:cap (blocks)",
		"missing_dependency":  "x-t depends on x-gone (blocks)",
		"parent_blocked":      "its parent x-epic is blocked by x-blocker",
		"status_not_open":     `its status is "deferred"`,
		"gate_open":           "x-gate is a bd gate",
	}
	for code, detail := range want {
		if w := warningsOf(g, code); len(w) != 1 || !strings.Contains(w[0].Detail, detail) {
			t.Errorf("%s = %v, want %q", code, w, detail)
		}
	}
	if len(g.Warnings) != len(want) {
		t.Errorf("warnings = %v", g.Warnings)
	}
}

// The graph of section 3.1 of the plan, from real `bd list` output.
func TestGraphFromCapturedListing(t *testing.T) {
	var issues []beads.Issue
	if err := json.Unmarshal([]byte(beadstest.Fixture("list_graph.json")), &issues); err != nil {
		t.Fatal(err)
	}
	g := build(t, issues, "px-e1", beads.GraphOptions{})
	equal(t, "layers", g.Layers, [][]string{
		{"px-a4", "px-c9", "px-d1", "px-e1.1"}, {"px-e1.2", "px-e1.3"}, {"px-e1.4"},
		{"px-e1.5", "px-e1.6"}, {"px-e1"},
	})
	// px-z1 depends on the epic's work and stays out.
	equal(t, "counts", g.Counts, beads.GraphCounts{Total: 10, Ready: 2, Waiting: 5, NeedsDecision: 1, BlockedByRun: 2})
	equal(t, "overlaps", g.Overlaps, []beads.GraphOverlap{{Bead: "px-a4", Run: "fr1", Branch: "feat/roles", State: "in_flow"}})
	equal(t, "held_by", beadOf(t, g, "px-e1.5").HeldBy, &beads.HeldBy{Run: "fr1", Bead: "px-a4"})
	equal(t, "via", []string{beadOf(t, g, "px-c9").Via, beadOf(t, g, "px-e1.1").Via}, []string{"dependency", "child"})
}

func TestMetadataOfAnyShape(t *testing.T) {
	var issues []beads.Issue
	data := `[{"id":"a","metadata":{"singl.run":7,"n":{"deep":true},"singl.branch":"b"}},{"id":"b","metadata":"text"},{"id":"c","metadata":[1]}]`
	if err := json.Unmarshal([]byte(data), &issues); err != nil {
		t.Fatal(err)
	}
	if m := issues[0].Metadata; m.String(beads.MetaRun) != "" || m.String(beads.MetaBranch) != "b" {
		t.Errorf("metadata = %v", m)
	}
	if issues[1].Metadata != nil || issues[2].Metadata != nil {
		t.Errorf("metadata that is no object: %v %v", issues[1].Metadata, issues[2].Metadata)
	}
}

func TestCompareIDs(t *testing.T) {
	ids := []string{"x-e1.10", "x-e1.2", "x-e2", "x-e1", "x-e1.2.1", "x-c9"}
	slices.SortFunc(ids, beads.CompareIDs)
	equal(t, "order", ids, []string{"x-c9", "x-e1", "x-e1.2", "x-e1.2.1", "x-e1.10", "x-e2"})
}
