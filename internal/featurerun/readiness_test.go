package featurerun

import (
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
)

func readyIssue(id, kind string, deps ...string) beads.Issue {
	issue := beads.Issue{ID: id, Title: id, IssueType: kind, Status: "open"}
	for _, d := range deps {
		kind, on, _ := strings.Cut(d, ":")
		issue.Dependencies = append(issue.Dependencies, beads.Dependency{IssueID: id, DependsOnID: on, Type: kind})
	}
	return issue
}

// claimedRun claims every claimable issue of the listing for a run on x-e, as
// a start does.
func claimedRun(issues []beads.Issue) *Run {
	r := &Run{ID: "fr1", Target: "x-e", State: StateActive, Beads: map[string]*Bead{}}
	for i := range issues {
		issue := &issues[i]
		r.Beads[issue.ID] = &Bead{}
		if ok, _ := beads.Claimable(issue); ok {
			r.Beads[issue.ID].Prior = &Prior{Status: issue.Status}
			issue.Status, issue.Assignee = "in_progress", beads.Actor
			issue.Metadata = beads.Metadata{beads.MetaRun: "fr1"}
		}
	}
	return r
}

func check(t *testing.T, r *Run, issues []beads.Issue, ids ...string) string {
	t.Helper()
	view, err := Derive(r, issues)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.CheckFlow(view, issues, ids); err != nil {
		return err.Error()
	}
	return ""
}

// TestFlowReadiness is the readiness rule of `feature flow`: the plan's
// reading and bd's must both allow each bead, with the beads of the flow
// counted as done for one another.
func TestFlowReadiness(t *testing.T) {
	child := "parent-child:x-e"
	build := func() []beads.Issue {
		return []beads.Issue{
			readyIssue("x-e", "epic", "blocks:x-gate"),
			readyIssue("x-gate", "task"),
			readyIssue("x-a", "task", child),
			readyIssue("x-b", "task", child, "blocks:x-a"),
		}
	}
	// bd holds every child of x-e while x-e is blocked; the plan's reading
	// does not follow a child up to its parent.
	issues := build()
	r := claimedRun(issues)
	got := check(t, r, issues, "x-a")
	for _, want := range []string{"the two readings of x-a disagree: the plan's rule (section 2.2) allows it, but bd does not",
		"its parent x-e is blocked by x-gate"} {
		if !strings.Contains(got, want) {
			t.Errorf("parent block lacks %q: %s", want, got)
		}
	}
	// With the blocker in the same flow, or done on the branch, both allow.
	if got := check(t, r, issues, "x-a", "x-gate"); got != "" {
		t.Errorf("blocker in the set: %s", got)
	}
	r.Beads["x-gate"].State = stateDoneOnBranch
	if got := check(t, r, issues, "x-a"); got != "" {
		t.Errorf("blocker done on the branch: %s", got)
	}
	if got := check(t, r, issues, "x-b"); got != "no flow was started: x-b needs x-a (blocks), which is neither done nor in --beads" {
		t.Errorf("a plain wait, where both readings agree: %s", got)
	}
	if got := check(t, r, issues, "x-a", "x-b"); got != "" {
		t.Errorf("a chain in one flow: %s", got)
	}
}

// For "X waits-for Y" the plan needs Y, and bd gates on Y's children: the
// open point of note 18. Each direction of the disagreement is refused.
func TestFlowReadinessWaitsFor(t *testing.T) {
	child := "parent-child:x-e"
	// bd would offer x-w: x-y has no children, so bd's gate is open.
	issues := []beads.Issue{readyIssue("x-e", "epic"), readyIssue("x-y", "task", child),
		readyIssue("x-w", "task", child, "waits-for:x-y")}
	r := claimedRun(issues)
	got := check(t, r, issues, "x-w")
	for _, want := range []string{"the two readings of x-w disagree: bd would offer it", "says it needs x-y (waits-for)"} {
		if !strings.Contains(got, want) {
			t.Errorf("open gate lacks %q: %s", want, got)
		}
	}
	// Both allow it once x-y is done, or with x-y in the flow.
	if got := check(t, r, issues, "x-w", "x-y"); got != "" {
		t.Errorf("x-y in the set: %s", got)
	}

	// The plan allows x-w: x-y is closed. bd does not: a child of it is open.
	closed := readyIssue("x-y", "task")
	closed.Status = "closed"
	issues = []beads.Issue{readyIssue("x-e", "epic", "blocks:x-w"), closed,
		readyIssue("x-y.1", "task", "parent-child:x-y"), readyIssue("x-w", "task", child, "waits-for:x-y")}
	r = claimedRun(issues)
	got = check(t, r, issues, "x-w")
	for _, want := range []string{"the two readings of x-w disagree: the plan's rule (section 2.2) allows it",
		"bd's gate is closed while x-y.1 is not closed"} {
		if !strings.Contains(got, want) {
			t.Errorf("closed gate lacks %q: %s", want, got)
		}
	}
}

// A sub-epic needs its open children in the plan's reading, and bd offers it
// all the same: that disagreement is named too.
func TestFlowReadinessSubEpic(t *testing.T) {
	issues := []beads.Issue{readyIssue("x-e", "epic"), readyIssue("x-s", "epic", "parent-child:x-e"),
		readyIssue("x-s.1", "task", "parent-child:x-s")}
	r := claimedRun(issues)
	want := "no flow was started: the two readings of x-s disagree: bd would offer it, because bd does not hold " +
		"a parent for its open children, but the plan's rule (section 2.2) says it needs x-s.1 (parent-child): " +
		"finish that first or put it in --beads, or remove a dependency that is wrong"
	if got := check(t, r, issues, "x-s"); got != want {
		t.Errorf("sub-epic:\n got %s\nwant %s", got, want)
	}
	if got := check(t, r, issues, "x-s", "x-s.1"); got != "" {
		t.Errorf("with its child: %s", got)
	}
}

// With each reading holding something of its own, the answer names both, so
// that no hold shows up only at the next try.
func TestFlowReadinessNamesEveryHold(t *testing.T) {
	child := "parent-child:x-e"
	build := func(deps ...string) ([]beads.Issue, *Run) {
		deferred := time.Now().Add(48 * time.Hour)
		issues := []beads.Issue{readyIssue("x-e", "epic", "blocks:x-gate"), readyIssue("x-gate", "task"),
			readyIssue("x-y", "task"), readyIssue("x-z", "task", child),
			readyIssue("x-w", "task", append([]string{child}, deps...)...)}
		issues[4].DeferUntil = &deferred
		return issues, claimedRun(issues)
	}
	// A disputed waits-for, a blocked parent and a defer.
	issues, r := build("waits-for:x-y")
	got := check(t, r, issues, "x-w")
	for _, want := range []string{"the two readings of x-w disagree: ",
		"only the plan's rule (section 2.2) says it needs x-y (waits-for), which is neither done nor in --beads",
		"only bd holds it, because its parent x-e is blocked by x-gate", "; and it is deferred until "} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q: %s", want, got)
		}
	}
	if strings.Contains(got, "nothing to wait for") || strings.Contains(got, "would offer") {
		t.Errorf("says that one side allows it: %s", got)
	}
	// A need that both have, besides what only one has. A closed waits-for
	// gate is named although a blocks edge comes before it.
	issues, r = build("blocks:x-z", "waits-for:x-y")
	issues = append(issues, readyIssue("x-y.1", "task", "parent-child:x-y"))
	got = check(t, r, issues, "x-w")
	for _, want := range []string{"x-w needs x-z (blocks), which is neither done nor in --beads; and the two " +
		"readings of x-w disagree: only the plan's rule (section 2.2) says it needs x-y (waits-for)",
		"only bd holds it, because it waits for the children of x-y (waits-for)", "its parent x-e is blocked by x-gate"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q: %s", want, got)
		}
	}
	if strings.Contains(got, "is blocked by x-z") {
		t.Errorf("the shared need is named twice: %s", got)
	}
}

func TestFlowReadinessRefusesByState(t *testing.T) {
	child := "parent-child:x-e"
	held := readyIssue("x-held", "task", child)
	held.Status, held.Assignee = "in_progress", "alice"
	other := readyIssue("x-other", "task", child)
	other.Status, other.Assignee = "in_progress", beads.Actor
	other.Metadata = beads.Metadata{beads.MetaRun: "fr9"}
	shut := readyIssue("x-shut", "task", child)
	shut.Status = "closed"
	deferred := readyIssue("x-deferred", "task", child)
	deferred.Status = "deferred"
	issues := []beads.Issue{readyIssue("x-e", "epic"), held, other, shut, deferred,
		readyIssue("x-dec", "decision", child), readyIssue("x-msg", "message", child),
		readyIssue("x-flow", "task", child), readyIssue("x-done", "task", child),
		readyIssue("x-failed", "task", child), readyIssue("x-late", "task", child, "blocks:x-other"),
		readyIssue("x-asks", "task", child, "blocks:x-dec"), readyIssue("x-outside", "task")}
	r := claimedRun(issues)
	delete(r.Beads, "x-outside")
	r.Beads["x-flow"].State = stateInFlow
	r.Beads["x-done"].State = stateDoneOnBranch
	r.Beads["x-failed"].State = stateFailed
	for id, want := range map[string]string{
		"x-e":        "x-e is the run's epic target, which has no flow of its own",
		"x-held":     "x-held is held: alice holds it",
		"x-other":    "x-other is blocked_by_run: run fr9 holds it",
		"x-late":     "x-late is blocked_by_run: it needs x-other, which run fr9 holds",
		"x-shut":     "x-shut is closed",
		"x-dec":      "x-dec is needs_decision",
		"x-asks":     "x-asks needs x-dec (blocks)",
		"x-msg":      "run fr1 does not hold x-msg: type message",
		"x-deferred": "run fr1 does not hold x-deferred: status deferred",
		"x-flow":     "x-flow is in_flow",
		"x-done":     "x-done is done_on_branch",
		"x-outside":  "x-outside is not in the scope of run fr1",
	} {
		if got := check(t, r, issues, id); !strings.Contains(got, want) {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}
	// A failed bead may go into a new flow, and every bead in the way is named.
	if got := check(t, r, issues, "x-failed"); got != "" {
		t.Errorf("a failed bead: %s", got)
	}
	if got := check(t, r, issues, "x-shut", "x-failed", "x-done"); !strings.Contains(got, "x-shut is closed; x-done is done_on_branch") {
		t.Errorf("several: %s", got)
	}
	// A decision in the set does not count as done.
	if got := check(t, r, issues, "x-asks", "x-dec"); !strings.Contains(got, "x-dec is needs_decision") {
		t.Errorf("a decision in the set: %s", got)
	}
}
