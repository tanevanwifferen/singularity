package app

// How the Beads view sits in the app. It is always registered, under the
// Git submenu ('g', 'i') so that installing and initialising stay
// reachable. When the selected project's beads turn out to be ready it is
// given an F-key and a tab like any other view. The probe runs in the
// background so building the router never waits for it.

import (
	"path/filepath"

	"gitlab.com/tanevanwifferen1/singularity/internal/app/views"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"

	tea "github.com/charmbracelet/bubbletea"
)

const beadsViewName = "Beads"

// registerBeadsView registers the view for what the router is about: the
// selected project in project mode, else the repository. tabKey is the
// F-key it gets once its beads are ready.
func (m *Model) registerBeadsView(router *Router, repoPath, tabKey string) {
	target := service.BeadsTarget{Repo: repoPath}
	name := filepath.Base(repoPath)
	var repos []views.BeadsRepo
	if m.projectMode && m.proj != nil {
		if handle := m.activeHandle(); handle != "" {
			target = service.BeadsTarget{Project: handle}
			name = m.proj.Name
			repos = m.beadsRepos()
		}
	}
	router.Register(beadsViewName, views.NewBeadsView(target, name, repos))
	router.submenuViews[beadsViewName] = true
	router.pendingTabs[beadsViewName] = tabKey
}

func (m *Model) getBeadsView() *views.BeadsView {
	if m.router == nil {
		return nil
	}
	bv, _ := m.router.GetView(beadsViewName).(*views.BeadsView)
	return bv
}

// beadsProbeCmd asks whether the current router's beads are ready.
func (m *Model) beadsProbeCmd() tea.Cmd {
	if bv := m.getBeadsView(); bv != nil {
		return bv.ProbeCmd()
	}
	return nil
}

// beadsRepos is the selected project's repos as the Beads view takes them.
func (m *Model) beadsRepos() []views.BeadsRepo {
	var repos []views.BeadsRepo
	if m.proj != nil {
		for _, r := range m.proj.Repos {
			repos = append(repos, views.BeadsRepo{Name: r.Name, Path: r.Path})
		}
	}
	return repos
}

// beadsReposChangedCmd follows a repo rescan: the view takes the new repo
// list, and asks again, because where the beads are may have changed with it.
func (m *Model) beadsReposChangedCmd() tea.Cmd {
	bv := m.getBeadsView()
	if bv == nil || bv.Target().Project == "" {
		return nil
	}
	bv.SetProjectRepos(m.beadsRepos())
	return m.beadsProbeCmd()
}

// handleBeadsMsg routes the messages of the Beads view. handled is false for
// every other message.
func (m Model) handleBeadsMsg(msg tea.Msg) (next tea.Model, cmd tea.Cmd, handled bool) {
	switch msg := msg.(type) {
	case views.BeadsReply:
		next, cmd = m.handleBeadsReply(msg)
	case views.BeadsReadyMsg:
		next, cmd = m.handleBeadsReadyMsg(msg)
	case views.OpenFlowMsg:
		next, cmd = m.handleOpenFlowMsg(msg)
	default:
		return m, nil, false
	}
	return next, cmd, true
}

// handleBeadsReply hands the answer to something the Beads view started back
// to it. The view itself discards what belongs to an earlier project.
func (m Model) handleBeadsReply(reply views.BeadsReply) (tea.Model, tea.Cmd) {
	bv := m.getBeadsView()
	if bv == nil {
		return m, nil
	}
	if reply.NeedsScreen() && (m.showQuitConfirm || m.router.ActiveName() != beadsViewName) {
		return m, nil
	}
	_, cmd := bv.Update(reply)
	return m, cmd
}

// handleBeadsReadyMsg makes the Beads view a first-class view. A message
// from the view of a previously selected project changes nothing.
func (m Model) handleBeadsReadyMsg(msg views.BeadsReadyMsg) (tea.Model, tea.Cmd) {
	if bv := m.getBeadsView(); bv != nil && bv.ID() == msg.View {
		m.router.PromoteToTab(beadsViewName)
	}
	return m, nil
}

// handleOpenFlowMsg switches to the Flows view with a flow selected: the
// Runs section's 'a' key, which jumps from a feature run to its live flow.
func (m Model) handleOpenFlowMsg(msg views.OpenFlowMsg) (tea.Model, tea.Cmd) {
	fv := m.getFlowsView()
	if fv == nil || m.router.SwitchTo("Flows") != nil {
		return m, nil
	}
	fv.SelectFlow(msg.FlowID)
	return m, fv.Init()
}
