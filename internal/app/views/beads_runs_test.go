package views

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/service"
	"gitlab.com/tanevanwifferen1/singularity/internal/service/fake"
)

// runsWorld is the feature service behind the Runs section under test.
type runsWorld struct {
	runs      []service.FeatureListEntry
	listErr   error
	statusErr error
	statuses  map[string]*service.FeatureStatus
	calls     []string
	tree      *service.FlowTree
}

// runEntry is a run of the list in state, with progress and counts.
func runEntry(id string, state service.FeatureRunState, live string) service.FeatureListEntry {
	return service.FeatureListEntry{ID: id, Project: "proj-x", Target: "x-e1", State: state,
		Branch: "feat/x-e1-export-reports", LiveFlow: live,
		Counts: &service.BeadsGraphCounts{InFlow: 1, Waiting: 2, NeedsDecision: 1}}
}

func allStatesWorld() *runsWorld {
	w := &runsWorld{statuses: map[string]*service.FeatureStatus{}}
	for i, state := range []service.FeatureRunState{service.FeatureActive, service.FeatureWaiting,
		service.FeatureStopped, service.FeatureReadyToLand, service.FeatureLanding, service.FeatureLandFailed,
		service.FeatureLanded, service.FeatureAbandoned} {
		live := ""
		if state == service.FeatureActive {
			live = "f44"
		}
		r := runEntry("fr"+string(rune('1'+i)), state, live)
		r.Progress.Done, r.Progress.Total = 3, 8
		w.runs = append(w.runs, r)
	}
	return w
}

// runStatus is fr1's status: a graph in three layers, two flows, a scope
// change and a land that failed its check.
func runStatus(state service.FeatureRunState) *service.FeatureStatus {
	bead := func(id, title, state string, layer int, needs ...string) service.FeatureStatusBead {
		b := service.FeatureStatusBead{}
		b.ID, b.Title, b.State, b.Layer, b.Type, b.Priority, b.Needs = id, title, state, layer, "task", 2, needs
		return b
	}
	slot := 1
	ended := time.Now()
	st := &service.FeatureStatus{Project: "proj-x", Target: "x-e1",
		Run: service.FeatureRunInfo{ID: "fr1", Project: "proj-x", Target: "x-e1", State: state,
			Branch: "feat/x-e1-export-reports", WorkflowDir: "/w/x-e1", Slot: &slot,
			Runtime:      &service.FeatureRuntime{SetupRun: &service.FeatureCommandRun{Command: "up", EndedAt: &ended}},
			DefaultMoved: map[string]int{"api": 3},
			Land: &service.FeatureLand{Attempt: 2, Outcome: "check_failed", Phase: "check",
				Error: "the check `make check` exited 2 on the updated branch; nothing was merged",
				Repos: map[string]*service.FeatureLandRepo{"api": {Update: "merged",
					Hooks: []service.FeatureLandHookResult{{Name: "order", Kind: "ordered_prefix"}}}},
				Check: &service.FeatureLandCheck{Command: "make check", Exit: 2, DurationSecs: 12,
					Output: "ok pkg/a\nFAIL pkg/b: want 2, got 3"}}},
		Beads: []service.FeatureStatusBead{
			bead("x-e1.1", "Add reports table migration", service.BeadsGraphDoneOnBranch, 0),
			bead("x-d1", "Decide the CSV delimiter", service.BeadsGraphNeedsDecision, 0),
			bead("x-e1.2", "Report repository layer", service.BeadsGraphInFlow, 1, "x-e1.1"),
			bead("x-e1.3", "CSV writer", service.BeadsGraphWaiting, 1, "x-d1"),
			bead("x-e1", "Export reports", service.BeadsGraphWaiting, 2, "x-e1.2", "x-e1.3"),
		},
		Layers: [][]string{{"x-d1", "x-e1.1"}, {"x-e1.2", "x-e1.3"}, {"x-e1"}},
		Flows: []service.FeatureFlowInfo{
			{ID: "f41", BeadIDs: []string{"x-e1.1"}, State: "accepted", Rounds: 2, CommitTaskID: "t310",
				CommitState: "done", Settled: true},
			{ID: "f44", BeadIDs: []string{"x-e1.2"}, State: "running", Rounds: 1},
		},
		Next:     service.FeatureNext{NeedsDecision: []string{"x-d1"}, Ready: []string{}},
		ScopeLog: []service.FeatureScopeChange{{At: time.Now(), Bead: "x-e1.3", Change: "added"}},
		Progress: service.FeatureProgressCount{Done: 1, Total: 4},
		Counts:   service.BeadsGraphCounts{InFlow: 1, Waiting: 2, NeedsDecision: 1, DoneOnBranch: 1},
	}
	st.Beads[2].Flow = "f44"
	return st
}

func (w *runsWorld) stub() *fake.FeatureStub {
	stub := fake.NewFeatureStub()
	stub.ListFn = func(_ context.Context, target service.BeadsTarget, states []service.FeatureRunState) (*service.FeatureList, error) {
		w.calls = append(w.calls, "list "+string(target.Project))
		if w.listErr != nil {
			return nil, w.listErr
		}
		return &service.FeatureList{Project: string(target.Project), Runs: w.runs}, nil
	}
	stub.StatusFn = func(_ context.Context, target service.BeadsTarget, id string) (*service.FeatureStatus, error) {
		w.calls = append(w.calls, "status "+id)
		if w.statusErr != nil {
			return nil, w.statusErr
		}
		if st, ok := w.statuses[id]; ok {
			return st, nil
		}
		return nil, service.ErrNotFound
	}
	return stub
}

// runsView is a loaded Beads view of project proj-x with the runs of w.
func runsView(t *testing.T, w *runsWorld, width, height int) *BeadsView {
	t.Helper()
	bw := readyWorld(t, "x")
	beads := bw.stub()
	list := beads.ListFn
	beads.ListFn = func(ctx context.Context, target service.BeadsTarget, f service.BeadsListFilter) (*service.BeadsResult, error) {
		res, err := list(ctx, target, f)
		if err == nil {
			res.Issues[1].Status, res.Issues[1].Assignee = "in_progress", "singularity"
			res.Issues[1].Metadata = map[string]any{"singl.run": "fr1", "singl.state": "done_on_branch"}
		}
		return res, err
	}
	flows := fake.NewFlowStub()
	flows.TreeFn = func(_ context.Context, id string) (*service.FlowTree, error) {
		if w.tree == nil {
			return nil, service.ErrNotFound
		}
		return w.tree, nil
	}
	svcs := fake.New()
	svcs.Beads, svcs.Feature, svcs.Flow = beads, w.stub(), flows
	v := NewBeadsView(service.BeadsTarget{Project: "proj-x"}, "Ex", nil)
	v.SetServices(svcs)
	v.SetSize(width, height)
	drive(t, v, v.Init())
	return v
}

func lineWith(t *testing.T, out, needle string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, needle) {
			return line
		}
	}
	t.Fatalf("no line with %q:\n%s", needle, out)
	return ""
}

// Each run state renders as a row with its target, progress, branch and
// live flow; the ended ones only with the filter "all".
func TestBeadsRunsRowsOfEachState(t *testing.T) {
	v := runsView(t, allStatesWorld(), 160, 40)
	out := v.View()
	wantInView(t, v, "Feature runs (6)", "Issues", "x-1", "First issue")
	row := lineWith(t, out, "fr1 ")
	for _, want := range []string{"active", "x-e1", "3/8 done", "1 in flow", "2 waiting", "1 need a decision",
		"feat/x-e1-export-reports", "▶ f44"} {
		if !strings.Contains(row, want) {
			t.Errorf("row of fr1 lacks %q: %q", want, row)
		}
	}
	for _, state := range []string{"waiting", "stopped", "ready_to_land", "landing", "land_failed"} {
		lineWith(t, out, " "+state+" ")
	}
	for _, ended := range []string{"fr7", "fr8"} {
		if strings.Contains(out, ended) {
			t.Errorf("the ended run %s is listed with the filter open", ended)
		}
	}
	pressBead(t, v, "f") // ready
	pressBead(t, v, "f") // all
	wantInView(t, v, "Feature runs (8)", " landed ", " abandoned ")
	// The issue that a run holds says so.
	if row := lineWith(t, v.View(), "x-2"); !strings.Contains(row, "fr1·on-branch") {
		t.Errorf("issue row = %q", row)
	}
}

// With no runs the section is not there; a failed list is one line, and the
// issues still show.
func TestBeadsRunsEmptyAndError(t *testing.T) {
	v := runsView(t, &runsWorld{}, 120, 30)
	if out := v.View(); strings.Contains(out, "Feature runs") || strings.Contains(out, " Issues") {
		t.Errorf("an empty Runs section is drawn:\n%s", out)
	}
	wantInView(t, v, "x-1", "x-2")

	v = runsView(t, &runsWorld{listErr: errors.New("the daemon has no feature runs")}, 120, 30)
	wantInView(t, v, "Feature runs: the daemon has no feature runs", "x-1", "x-2")
	for _, key := range []string{"k", "enter", "a", "A", "esc"} {
		pressBead(t, v, key)
	}
	if v.runs.open {
		t.Error("a run opened from a failed list")
	}

	// A status that fails shows the error and how to retry.
	w := allStatesWorld()
	w.statusErr = errors.New("feature run \"fr1\": not found")
	v = runsView(t, w, 120, 30)
	pressBead(t, v, "k")
	pressBead(t, v, "k")
	pressBead(t, v, "k")
	pressBead(t, v, "k")
	pressBead(t, v, "k")
	pressBead(t, v, "k")
	pressBead(t, v, "enter")
	wantInView(t, v, "fr1: feature run", "not found", "r to retry")
}

// j and k move over the runs and the issues as one list; enter on a run
// opens it, esc closes it, r fetches its status again.
func TestBeadsRunsKeys(t *testing.T) {
	w := allStatesWorld()
	w.statuses["fr1"] = runStatus(service.FeatureActive)
	v := runsView(t, w, 120, 40)
	if v.runs.focus || v.cursor != 0 {
		t.Fatal("the cursor does not start on the issues")
	}
	pressBead(t, v, "k")
	if !v.runs.focus || v.runs.cursor != 5 {
		t.Fatalf("k from the first issue: focus=%v cursor=%d", v.runs.focus, v.runs.cursor)
	}
	if row := stripANSI(lineWith(t, v.View(), "fr6")); !strings.HasPrefix(row, "> fr6") {
		t.Errorf("the selected run is not marked: %q", row)
	}
	pressBead(t, v, "j")
	if v.runs.focus || v.cursor != 0 {
		t.Fatal("j from the last run does not go to the first issue")
	}
	for range 10 {
		pressBead(t, v, "k")
	}
	if !v.runs.focus || v.runs.cursor != 0 {
		t.Fatalf("k clamps at the first run: cursor=%d", v.runs.cursor)
	}
	wantInView(t, v, "enter: run details")

	w.calls = nil
	pressBead(t, v, "enter")
	if !v.runs.open || strings.Join(w.calls, ",") != "status fr1" {
		t.Fatalf("enter: open=%v calls=%v", v.runs.open, w.calls)
	}
	wantInView(t, v, "fr1 · active · target x-e1 · 1/4 done", "esc: back")
	w.calls = nil
	pressBead(t, v, "r")
	if strings.Join(w.calls, ",") != "list proj-x,status fr1" {
		t.Errorf("r in the detail: calls=%v", w.calls)
	}
	v.SetSize(120, 12)
	pressBead(t, v, "j")
	if v.runs.scroll != 1 {
		t.Errorf("j does not scroll the detail: %d", v.runs.scroll)
	}
	pressBead(t, v, "esc")
	if v.runs.open || !v.runs.focus {
		t.Error("esc does not go back to the list, on the run")
	}
}

// The detail has the run, its graph in layers, its flows, its scope log and
// its last land with the reason, and the next command for its state.
func TestBeadsRunDetail(t *testing.T) {
	w := allStatesWorld()
	w.statuses["fr1"] = runStatus(service.FeatureActive)
	v := runsView(t, w, 140, 80)
	v.runs.focus = true
	pressBead(t, v, "enter")
	wantInView(t, v,
		"fr1 · active · target x-e1 · 1/4 done",
		"branch feat/x-e1-export-reports · /w/x-e1",
		"beads: 1/4 done · 1 in flow · 2 waiting · 1 need a decision",
		"Runtime: slot 1 · setup done",
		"Default branch moved: api +3",
		"Flow f44 works: singl feature wait --run fr1",
		"Graph (5 beads, 3 layers)",
		"L0  ◆ x-d1", "● x-e1.1", "L1  ▶ x-e1.2", "[f44]", "· x-e1.3", "waiting  ← x-d1",
		"L2  · x-e1 ", "← x-e1.2, x-e1.3",
		"Flows (2)", "f41   accepted", "commit t310 done", "▶ f44", "not settled",
		"Scope changes since the start", "x-e1.3 added",
		"Last land: check_failed (step check, attempt 2)",
		"Reason: the check `make check` exited 2",
		"api: update merged · hook order passed",
		"check `make check`: exit 2", "FAIL pkg/b: want 2, got 3",
	)

	for state, want := range map[service.FeatureRunState]string{
		service.FeatureReadyToLand: "Ready to land: singl feature land --run fr1 --dry-run, then singl feature land --run fr1",
		service.FeatureLandFailed:  "The land failed: do what its reason says, then singl feature land --run fr1",
		service.FeatureWaiting:     "Waiting: nothing can run now; it waits for x-d1",
		service.FeatureStopped:     "Stopped:",
		service.FeatureLanding:     "A land runs now.",
	} {
		w.statuses["fr1"] = runStatus(state)
		pressBead(t, v, "r")
		wantInView(t, v, want)
	}
}

// a jumps to the run's live flow in the Flows view, A to the newest agent
// of that flow; a run with no live flow says so, or takes its last flow in
// the detail.
func TestBeadsRunJumps(t *testing.T) {
	w := allStatesWorld()
	w.statuses["fr2"] = runStatus(service.FeatureWaiting)
	w.statuses["fr2"].Run.ID = "fr2"
	w.tree = &service.FlowTree{FlowID: "f44", Nodes: []service.FlowTreeNode{
		{ID: "f44", Kind: service.FlowNodeFlow},
		{ID: "f44/r1/implement", Kind: service.FlowNodeStep, AgentID: "agent-1"},
		{ID: "f44/r1/review", Kind: service.FlowNodeStep, AgentID: "agent-2"},
		{ID: "f44/r2", Kind: service.FlowNodeRound},
	}}
	v := runsView(t, w, 120, 40)
	if got := pressBead(t, v, "a"); len(got) != 0 {
		t.Errorf("a on an issue: %v", got)
	}
	v.runs.focus, v.runs.cursor = true, 0
	if got := pressBead(t, v, "a"); len(got) != 1 || got[0] != (OpenFlowMsg{FlowID: "f44"}) {
		t.Errorf("a on fr1: %v", got)
	}
	if got := pressBead(t, v, "A"); len(got) != 1 || got[0] != (OpenAgentMsg{AgentID: "agent-2"}) {
		t.Errorf("A on fr1: %v", got)
	}

	v.runs.cursor = 1 // fr2: no live flow
	if got := pressBead(t, v, "a"); len(got) != 0 {
		t.Errorf("a on a run with no live flow: %v", got)
	}
	wantInView(t, v, "fr2 has no live flow (enter shows its flows)")
	pressBead(t, v, "enter")
	if got := pressBead(t, v, "a"); len(got) != 1 || got[0] != (OpenFlowMsg{FlowID: "f44"}) {
		t.Errorf("a in the detail of fr2: %v", got)
	}
	wantInView(t, v, "fr2 has no live flow; showing its last flow, f44")

	w.tree = &service.FlowTree{FlowID: "f44", Nodes: []service.FlowTreeNode{{ID: "f44", Kind: service.FlowNodeFlow}}}
	if got := pressBead(t, v, "A"); len(got) != 0 {
		t.Errorf("A with no agent: %v", got)
	}
	wantInView(t, v, "flow f44 has no agent yet")
}

// A narrow terminal keeps each run row inside the width, with the id and
// the state first; a wide one has the whole row.
func TestBeadsRunsNarrowAndWide(t *testing.T) {
	w := allStatesWorld()
	w.statuses["fr1"] = runStatus(service.FeatureLandFailed)
	for _, width := range []int{40, 60, 200} {
		v := runsView(t, w, width, 24)
		out := v.View()
		row := lineWith(t, out, "fr1 ")
		if n := len([]rune(stripANSI(row))); n > max(width, 23) {
			t.Errorf("width %d: run row has %d columns: %q", width, n, row)
		}
		for _, want := range []string{"fr1", "active"} {
			if !strings.Contains(row, want) {
				t.Errorf("width %d: row lacks %q: %q", width, want, row)
			}
		}
		if width >= 200 && !strings.Contains(row, "feat/x-e1-export-reports") {
			t.Errorf("a wide row is cut: %q", row)
		}
		v.runs.focus, v.runs.cursor = true, 0
		pressBead(t, v, "enter")
		for _, line := range v.runDetailLines() {
			if n := len([]rune(line)); n > max(width-4, 20) {
				t.Errorf("width %d: a detail line has %d columns: %q", width, n, line)
			}
		}
		if lines := strings.Join(v.runDetailLines(), "\n"); !strings.Contains(lines, "Reason: the check") {
			t.Errorf("width %d: the detail lacks the land's reason", width)
		}
	}
}

// On an 80-column terminal a run row shows its live flow: it comes before
// the long progress text, which the width cuts.
func TestBeadsRunsRowShowsLiveFlowAt80(t *testing.T) {
	v := runsView(t, allStatesWorld(), 80, 24)
	row := stripANSI(lineWith(t, v.View(), "fr1 "))
	if !strings.Contains(row, "▶ f44") || strings.Index(row, "▶ f44") > strings.Index(row, "3/8 done") {
		t.Errorf("the live flow is not before the progress: %q", row)
	}
	if n := len([]rune(row)); n > 80 {
		t.Errorf("row has %d columns: %q", n, row)
	}
	// A row with no live flow keeps the column, so the progress lines up.
	other := stripANSI(lineWith(t, v.View(), "fr2 "))
	col := func(s string) int { return len([]rune(s[:strings.Index(s, "3/8 done")])) }
	if col(other) != col(row) {
		t.Errorf("progress columns differ:\n%q\n%q", row, other)
	}
}

// The progress counts held beads too.
func TestRunProgressHeld(t *testing.T) {
	got := runProgress(1, 5, &service.BeadsGraphCounts{Held: 2, BlockedByRun: 1})
	if got != "1/5 done · 2 held · 1 held by another run" {
		t.Errorf("progress: %q", got)
	}
}

// A hook that moved HEAD or changed files says so, as the CLI does; it
// does not read as a plain "FAILED (exit 0)".
func TestLandRepoLineSaysWhyAHookFailed(t *testing.T) {
	r := &service.FeatureLandRepo{Update: "none", Hooks: []service.FeatureLandHookResult{
		{Name: "fixer", Moved: []service.FeatureLandHeadMove{{Repo: "api"}}},
		{Name: "fmt", Changed: []string{" M a.go", " M b.go"}},
		{Name: "slow", TimedOut: true, Exit: -1},
		{Name: "lint", Exit: 3}}}
	got := landRepoLine("api", r)
	for _, want := range []string{"hook fixer FAILED: it moved HEAD in 1 worktree(s) (exit 0)",
		"hook fmt FAILED: it changed 2 path(s) (exit 0)", "hook slow FAILED: it timed out",
		"hook lint FAILED (exit 3)"} {
		if !strings.Contains(got, want) {
			t.Errorf("line lacks %q: %q", want, got)
		}
	}
}

// stripANSI drops the escape sequences of styles.
func stripANSI(s string) string {
	var out strings.Builder
	in := false
	for _, r := range s {
		switch {
		case r == '\x1b':
			in = true
		case in && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'):
			in = false
		case !in:
			out.WriteRune(r)
		}
	}
	return out.String()
}

// The Flows view selects the flow that a jump names, and keeps it through
// the next refresh.
func TestFlowsViewSelectFlow(t *testing.T) {
	v, stub := loadedFlowsView(t)
	second := testFlow()
	second.ID = "f2"
	stub.ListFn = func(context.Context, []service.FlowState) ([]service.Flow, error) {
		return []service.Flow{testFlow(), second}, nil
	}
	stub.TreeFn = func(_ context.Context, id string) (*service.FlowTree, error) {
		tree := testTree()
		tree.FlowID = id
		return tree, nil
	}
	v.SelectFlow("f2")
	if v.selectedID != "f2" {
		t.Fatalf("selected %q", v.selectedID)
	}
	v.Update(v.Init()())
	if item, _ := v.filter.SelectedItem(); item.ID != "f2" || v.selectedID != "f2" {
		t.Errorf("after the refresh: cursor on %q, selected %q", item.ID, v.selectedID)
	}
}
