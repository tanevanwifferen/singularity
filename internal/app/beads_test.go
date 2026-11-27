package app

import (
	"context"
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
	if !isTab(m) || m.router.ViewKey("Beads") != "f9" {
		t.Fatalf("ready beads: tab=%v key=%q, want a tab on f9", isTab(m), m.router.ViewKey("Beads"))
	}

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
	if m.router.ViewKey("Beads") != "f8" {
		t.Errorf("repo mode key = %q, want f8", m.router.ViewKey("Beads"))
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
