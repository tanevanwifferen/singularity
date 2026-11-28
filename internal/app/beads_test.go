package app

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/app/views"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
	"gitlab.com/tanevanwifferen1/singularity/internal/service/fake"

	tea "github.com/charmbracelet/bubbletea"
)

// twoProjectModel has projects "a" (beads ready) and "b" (as bState says),
// each with one issue titled after it.
func twoProjectModel(t *testing.T, bState service.BeadsState) *Model {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	stub := fake.NewBeadsStub()
	stub.ResolveFn = func(_ context.Context, target service.BeadsTarget) (*service.BeadsResolution, error) {
		key := strings.TrimPrefix(string(target.Project), "proj-")
		res := &service.BeadsResolution{Project: string(target.Project), ProjectName: "Project " + key, State: service.BeadsReady}
		if key == "b" {
			res.State = bState
		}
		if res.State == service.BeadsReady {
			res.Workspaces = []service.BeadsWorkspace{{Prefix: key, BeadsDir: "/" + key + "/.beads"}}
		}
		return res, nil
	}
	list := func(_ context.Context, target service.BeadsTarget, _ service.BeadsListFilter) (*service.BeadsResult, error) {
		key := strings.TrimPrefix(string(target.Project), "proj-")
		return &service.BeadsResult{Issues: []service.BeadsIssue{{ID: key + "-1", Title: "issue of " + key}}}, nil
	}
	stub.ListFn, stub.ReadyFn = list, list
	svcs := fake.New()
	svcs.Beads = stub

	projects := map[string]*service.Project{}
	for _, key := range []string{"a", "b"} {
		p := &service.Project{Name: "Project " + key}
		p.Repos = append(p.Repos, &service.Repo{Name: key, Path: "/src/" + key})
		projects[key] = p
	}
	m := New(svcs)
	m.SetProjects([]string{"a", "b"}, projects,
		map[string]service.ProjectHandle{"a": "proj-a", "b": "proj-b"}, "a")
	return m
}

// messages runs a command, batches included, and returns what it produced.
func messages(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	switch msg := cmd().(type) {
	case nil:
		return nil
	case tea.BatchMsg:
		var out []tea.Msg
		for _, c := range msg {
			out = append(out, messages(c)...)
		}
		return out
	default:
		return []tea.Msg{msg}
	}
}

// deliver feeds messages into the app, following up on what they cause.
func deliver(t *testing.T, m *Model, msgs ...tea.Msg) {
	t.Helper()
	for _, msg := range msgs {
		next, cmd := m.Update(msg)
		*m = next.(Model)
		deliver(t, m, messages(cmd)...)
	}
}

func isTab(m *Model) bool { return slices.Contains(m.router.TopLevelViewNames(), "Beads") }

func TestBeadsBecomesATabWhenReady(t *testing.T) {
	m := twoProjectModel(t, service.BeadsNotInitialized)
	if isTab(m) || !m.router.IsSubmenuView("Beads") {
		t.Fatal("before the probe, Beads lives in the submenu")
	}
	staleProbe := messages(m.beadsProbeCmd())
	deliver(t, m, staleProbe...)
	if !isTab(m) || m.router.ViewKey("Beads") != "f10" {
		t.Fatalf("ready beads: tab=%v key=%q, want a tab on f10", isTab(m), m.router.ViewKey("Beads"))
	}
	assertOwnKeys(t, m)

	// b is not initialised: no tab, reachable under g, i. A late "ready"
	// from a's view must not promote b's.
	deliver(t, m, messages(m.switchToProject(1))...)
	deliver(t, m, staleProbe...)
	if isTab(m) || m.router.ViewKey("Beads") != "" {
		t.Error("a project without beads got a Beads tab")
	}
	deliver(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'g'}})
	deliver(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'i'}})
	if m.router.ActiveName() != "Beads" {
		t.Fatalf("g, i opened %q", m.router.ActiveName())
	}
	if out := m.router.View(); !strings.Contains(out, "Initialise beads") {
		t.Errorf("view of b:\n%s", out)
	}
}

func TestBeadsRepoModeKey(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := New(fake.New())
	m.repoPath = "/src/solo"
	m.initRouter()
	bv := m.getBeadsView()
	if bv == nil || bv.Target() != (service.BeadsTarget{Repo: "/src/solo"}) {
		t.Fatalf("repo mode view = %+v", bv)
	}
	deliver(t, m, views.BeadsReadyMsg{View: bv.ID()})
	if m.router.ViewKey("Beads") != "f9" {
		t.Errorf("repo mode key = %q, want f9", m.router.ViewKey("Beads"))
	}
	assertOwnKeys(t, m)
}

// assertOwnKeys checks that no tab's F-key opens another view: a promoted
// Beads tab must not take the key of a tab that is already there.
func assertOwnKeys(t *testing.T, m *Model) {
	t.Helper()
	for _, name := range m.router.TopLevelViewNames() {
		if key := m.router.ViewKey(name); key != "" && m.router.keyToView[key] != name {
			t.Errorf("%s shows key %s, which opens %s", name, key, m.router.keyToView[key])
		}
	}
}

// A repo rescan can add and remove repos. The Beads view takes the new list
// (it is what an action offers to run in) and asks again whether the beads
// are ready.
func TestBeadsViewFollowsRepoRescan(t *testing.T) {
	m := twoProjectModel(t, service.BeadsReady)
	bv := m.getBeadsView()
	info := &service.ProjectInfo{Repos: []service.RepoSummary{
		{Name: "a", Path: "/src/a"}, {Name: "nested", Path: "/src/a/nested"},
	}}
	if pv := m.getProjectView(); pv == nil {
		m.projectMode = true
		m.loadProject()
		bv = m.getBeadsView()
	}
	deliver(t, m, views.ProjectReposUpdatedMsg{Info: info})
	if got := bv.ProjectRepos(); len(got) != 2 || got[1] != (views.BeadsRepo{Name: "nested", Path: "/src/a/nested"}) {
		t.Errorf("repos after the rescan = %+v", got)
	}
	if !isTab(m) {
		t.Error("the rescan did not ask again whether the beads are ready")
	}
}

// Switching project while looking at beads drops the old project's data at
// once, and a reply from the old project that arrives late is discarded.
func TestBeadsProjectSwitchDiscardsLateReply(t *testing.T) {
	m := twoProjectModel(t, service.BeadsReady)
	if err := m.router.SwitchTo("Beads"); err != nil {
		t.Fatal(err)
	}
	deliver(t, m, messages(m.router.Init())...)
	if out := m.router.View(); !strings.Contains(out, "issue of a") {
		t.Fatalf("a is not shown:\n%s", out)
	}
	// A refresh of a is in flight when the user switches.
	lateA := messages(m.router.ActiveView().Init())

	cmd := m.switchToProject(1)
	if m.router.ActiveName() != "Beads" {
		t.Fatalf("the switch left the Beads view for %q", m.router.ActiveName())
	}
	if target := m.getBeadsView().Target(); target.Project != "proj-b" {
		t.Fatalf("target = %+v", target)
	}
	out := m.router.View()
	if strings.Contains(out, "issue of a") || !strings.Contains(out, "Loading beads for Project b") {
		t.Fatalf("right after the switch:\n%s", out)
	}

	deliver(t, m, lateA...)
	if out := m.router.View(); strings.Contains(out, "issue of a") {
		t.Fatalf("project a's late reply was applied to b:\n%s", out)
	}
	deliver(t, m, messages(cmd)...)
	out = m.router.View()
	if !strings.Contains(out, "issue of b") || !strings.Contains(out, "Project b") || !strings.Contains(out, "prefix b") {
		t.Errorf("b is not shown:\n%s", out)
	}
	// And once more after b has loaded.
	deliver(t, m, lateA...)
	if out := m.router.View(); !strings.Contains(out, "issue of b") || strings.Contains(out, "issue of a") {
		t.Errorf("a late reply replaced b's data:\n%s", out)
	}
}

func TestRouterPromoteToTab(t *testing.T) {
	router := NewRouter(NewStubView1("/r"), "one")
	router.Register("two", NewStubView2("/r"))
	router.submenuViews["two"] = true
	router.PromoteToTab("two") // no pending key: stays
	if !router.IsSubmenuView("two") {
		t.Fatal("promoted without a key")
	}
	router.pendingTabs["two"] = "f9"
	router.PromoteToTab("two")
	router.PromoteToTab("two") // idempotent
	if router.IsSubmenuView("two") || router.ViewKey("two") != "f9" {
		t.Errorf("submenu=%v key=%q", router.IsSubmenuView("two"), router.ViewKey("two"))
	}
	router.Update(tea.KeyMsg{Type: tea.KeyF9})
	if router.ActiveName() != "two" {
		t.Errorf("f9 opened %q", router.ActiveName())
	}
}

func press(t *testing.T, m *Model, key string) tea.Cmd {
	t.Helper()
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
	*m = next.(Model)
	return cmd
}

// initInFlight confirms "Initialise beads" for project b and returns the
// command that runs it, not yet executed.
func initInFlight(t *testing.T, m *Model) tea.Cmd {
	t.Helper()
	deliver(t, m, messages(m.switchToProject(1))...)
	if err := m.router.SwitchTo("Beads"); err != nil {
		t.Fatal(err)
	}
	deliver(t, m, messages(m.router.ActiveView().Init())...)
	deliver(t, m, messages(press(t, m, "i"))...)
	run := press(t, m, "y")
	if run == nil || !strings.Contains(m.router.View(), "Running bd init") {
		t.Fatalf("bd init is not running:\n%s", m.router.View())
	}
	return run
}

// bd init takes a while and its dialog is already closed, so its answer can
// arrive with another view on screen or under the quit dialog. It must
// still reach the Beads view.
func TestBeadsActionReplyArrivesWhileElsewhere(t *testing.T) {
	cases := map[string]struct{ leave, back func(t *testing.T, m *Model) }{
		"another view": {
			leave: func(t *testing.T, m *Model) {
				if err := m.router.SwitchTo(m.router.TopLevelViewNames()[0]); err != nil {
					t.Fatal(err)
				}
			},
			back: func(t *testing.T, m *Model) {
				if err := m.router.SwitchTo("Beads"); err != nil {
					t.Fatal(err)
				}
				deliver(t, m, messages(m.router.ActiveView().Init())...)
			},
		},
		"quit dialog": {
			leave: func(t *testing.T, m *Model) {
				next, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
				*m = next.(Model)
				if !m.showQuitConfirm {
					t.Fatal("no quit dialog")
				}
			},
			back: func(_ *testing.T, m *Model) { m.showQuitConfirm = false },
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			m := twoProjectModel(t, service.BeadsNotInitialized)
			stub := m.services.Beads.(*fake.BeadsStub)
			plans := 0
			stub.InitFn = func(_ context.Context, _ service.BeadsTarget, _ string, run bool) (*service.BeadsInitResult, error) {
				res := &service.BeadsInitResult{State: service.BeadsNotInitialized}
				res.Plan.Dir, res.Plan.Display = "/src/b", "bd init --non-interactive"
				if run {
					return nil, errors.New("disk is full")
				}
				plans++
				return res, nil
			}
			run := initInFlight(t, m)
			c.leave(t, m)
			deliver(t, m, messages(run)...)
			c.back(t, m)

			out := m.router.View()
			if strings.Contains(out, "Running bd init") {
				t.Fatalf("the view is stuck:\n%s", out)
			}
			if !strings.Contains(out, "disk is full") {
				t.Errorf("the init error was lost:\n%s", out)
			}
			before := plans
			deliver(t, m, messages(press(t, m, "i"))...)
			if plans != before+1 {
				t.Error("the install/initialise key is dead")
			}
		})
	}
}

// A project found from a path has no daemon handle, so the Beads view is
// about the selected repository and follows '[' and ']'.
func TestBeadsFollowsRepoSwitchWithoutHandle(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	stub := fake.NewBeadsStub()
	stub.ResolveFn = func(_ context.Context, target service.BeadsTarget) (*service.BeadsResolution, error) {
		return &service.BeadsResolution{State: service.BeadsReady,
			Workspaces: []service.BeadsWorkspace{{Prefix: "p", BeadsDir: target.Repo + "/.beads"}}}, nil
	}
	list := func(_ context.Context, target service.BeadsTarget, _ service.BeadsListFilter) (*service.BeadsResult, error) {
		name := filepath.Base(target.Repo)
		return &service.BeadsResult{Issues: []service.BeadsIssue{{ID: name + "-1", Title: "issue of " + name}}}, nil
	}
	stub.ListFn, stub.ReadyFn = list, list
	svcs := fake.New()
	svcs.Beads = stub
	p := &service.Project{Name: "found"}
	p.Repos = append(p.Repos, &service.Repo{Name: "one", Path: "/src/one"}, &service.Repo{Name: "two", Path: "/src/two"})
	m := New(svcs)
	m.SetProject(p)
	if err := m.router.SwitchTo("Beads"); err != nil {
		t.Fatal(err)
	}
	deliver(t, m, messages(m.router.ActiveView().Init())...)
	if out := m.router.View(); !strings.Contains(out, "issue of one") {
		t.Fatalf("first repo:\n%s", out)
	}
	late := messages(m.router.ActiveView().Init())

	cmd := press(t, m, "]")
	if target := m.getBeadsView().Target(); target != (service.BeadsTarget{Repo: "/src/two"}) {
		t.Fatalf("target after ']' = %+v", target)
	}
	if out := m.router.View(); strings.Contains(out, "issue of one") {
		t.Fatalf("right after the switch:\n%s", out)
	}
	deliver(t, m, late...)
	deliver(t, m, messages(cmd)...)
	out := m.router.View()
	if !strings.Contains(out, "issue of two") || strings.Contains(out, "issue of one") {
		t.Errorf("second repo:\n%s", out)
	}
}

// The Runs section's 'a' key sends OpenFlowMsg: the app shows the Flows
// view, whatever view is on screen, with that flow selected and its tree
// loaded (not the first flow of the list).
func TestOpenFlowMsgShowsTheFlowsView(t *testing.T) {
	m := twoProjectModel(t, service.BeadsReady)
	flows := fake.NewFlowStub()
	var trees []string
	flows.ListFn = func(context.Context, []service.FlowState) ([]service.Flow, error) {
		return []service.Flow{{ID: "f6", Title: "first flow", State: service.FlowRunning},
			{ID: "f7", Title: "the run's flow", State: service.FlowRunning}}, nil
	}
	flows.TreeFn = func(_ context.Context, id string) (*service.FlowTree, error) {
		trees = append(trees, id)
		return &service.FlowTree{FlowID: id, Nodes: []service.FlowTreeNode{
			{ID: id, Kind: service.FlowNodeFlow, Label: "T" + id, State: "running"}}}, nil
	}
	m.services.Flow = flows
	deliver(t, m, messages(m.beadsProbeCmd())...)
	deliver(t, m, tea.KeyMsg{Type: tea.KeyF10})
	if m.router.ActiveName() != "Beads" {
		t.Fatalf("F10 opened %q", m.router.ActiveName())
	}
	deliver(t, m, views.OpenFlowMsg{FlowID: "f7"})
	if m.router.ActiveName() != "Flows" {
		t.Fatalf("after the jump: %q, want Flows", m.router.ActiveName())
	}
	if !slices.Contains(trees, "f7") || slices.Contains(trees, "f6") {
		t.Errorf("trees loaded: %v, want f7's only", trees)
	}
	if out := m.router.View(); !strings.Contains(out, "Tf7") || strings.Contains(out, "Tf6") || !strings.Contains(out, ">f7") {
		t.Errorf("the Flows view does not show f7's tree:\n%s", out)
	}
}
