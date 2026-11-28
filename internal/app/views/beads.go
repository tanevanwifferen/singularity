package views

// BeadsView lists the beads issues of the selected project. This file is
// the model and its messages; keys are in beads_keys.go, rendering in
// beads_render.go, and bv / install / init in beads_actions.go.

import (
	"fmt"
	"path/filepath"
	"sync/atomic"

	"gitlab.com/tanevanwifferen1/singularity/internal/app/components"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"

	tea "github.com/charmbracelet/bubbletea"
)

// beadsGen numbers every view and every load. It is process-wide because
// the router is rebuilt on a project switch: a reply to the previous
// project's view is delivered to the new one, and must match nothing there.
var beadsGen atomic.Uint64

type beadsPhase int

const (
	beadsLoading beadsPhase = iota
	beadsReady
	beadsNotInstalled
	beadsNotInitialized
	beadsFailed
)

type beadsFilter int

const (
	beadsFilterOpen beadsFilter = iota
	beadsFilterReady
	beadsFilterAll
	beadsFilterCount
)

func (f beadsFilter) String() string {
	switch f {
	case beadsFilterReady:
		return "ready"
	case beadsFilterAll:
		return "all"
	}
	return "open"
}

// BeadsRepo is a repo of the view's project, offered when beads has to be
// initialised and the project has no single place for it.
type BeadsRepo struct {
	Name string
	Path string
}

// BeadsReadyMsg says that the beads of a view's target are ready, so the
// app can give the view its place in the tab bar. View identifies the view
// that asked: a message from a previous project's view matches none.
type BeadsReadyMsg struct {
	View uint64
}

// beadsLoadedMsg is one load: the state and, when ready, the issues.
type beadsLoadedMsg struct {
	gen    uint64
	res    *service.BeadsResolution
	issues []service.BeadsIssue
	ready  map[string]bool
	err    error
	// runs are the target's feature runs, or why they could not be listed.
	runs    []service.FeatureListEntry
	runsErr error
}

type beadsDetailMsg struct {
	gen   uint64
	issue *service.BeadsIssue
	err   error
}

// A load or a detail that arrives while another view is on screen is applied
// too.
func (beadsLoadedMsg) NeedsScreen() bool { return false }
func (beadsDetailMsg) NeedsScreen() bool { return false }
func (beadsLoadedMsg) beadsReply()       {}
func (beadsDetailMsg) beadsReply()       {}

// beadsPicker asks which repo an action is about.
type beadsPicker struct {
	title   string
	labels  []string
	cursor  int
	choose  func(i int) tea.Cmd
	visible bool
}

// BeadsView is the beads issues view.
type BeadsView struct {
	viewBase

	// id tags the replies of actions, which outlive reloads.
	id     uint64
	target service.BeadsTarget
	name   string
	repos  []BeadsRepo

	// gen is the load whose reply is wanted; detailGen likewise.
	gen       uint64
	detailGen uint64

	phase   beadsPhase
	loading bool
	res     *service.BeadsResolution
	issues  []service.BeadsIssue
	ready   map[string]bool
	filter  beadsFilter
	cursor  int
	err     error

	showDetail   bool
	detail       *service.BeadsIssue
	detailErr    error
	detailScroll int

	// runs is the Runs section: the project's feature runs (beads_runs.go).
	runs beadsRuns

	confirm components.ConfirmPrompt
	picker  beadsPicker
	// offerViewer makes the install key mean bv, after the open-in-bv key
	// found it missing.
	offerViewer bool
	// busy names an init that is running.
	busy      string
	flash     string
	output    string
	announced bool
}

// NewBeadsView creates the view for one target: a project in project mode,
// else a repository. name is what the header calls it.
func NewBeadsView(target service.BeadsTarget, name string, repos []BeadsRepo) *BeadsView {
	return &BeadsView{
		viewBase: viewBase{repoPath: target.Repo, width: 80, height: 24},
		id:       beadsGen.Add(1),
		target:   target,
		name:     name,
		repos:    repos,
		loading:  true,
	}
}

// SetRepoPath follows the app's repository switch. A view of a daemon
// project keeps showing that project. One that is about a repository (a
// project without a daemon handle) starts over on the new one, so nothing of
// the old repository stays and its late replies match nothing.
func (v *BeadsView) SetRepoPath(path string) {
	v.viewBase.SetRepoPath(path)
	if v.target.Project != "" || v.target.Repo == path {
		return
	}
	base := v.viewBase
	*v = *NewBeadsView(service.BeadsTarget{Repo: path}, filepath.Base(path), v.repos)
	v.viewBase = base
}

// ProjectRepos is the repos of the view's project.
func (v *BeadsView) ProjectRepos() []BeadsRepo { return v.repos }

// SetProjectRepos replaces the repos of the view's project after a rescan.
func (v *BeadsView) SetProjectRepos(repos []BeadsRepo) { v.repos = repos }

// ID identifies this view in a BeadsReadyMsg.
func (v *BeadsView) ID() uint64 { return v.id }

// Target is whose beads the view shows.
func (v *BeadsView) Target() service.BeadsTarget { return v.target }

func (v *BeadsView) beadsService() service.BeadsService {
	if v.services == nil {
		return nil
	}
	return v.services.Beads
}

// ProbeCmd asks, without loading anything, whether the target's beads are
// ready, and says so when they are.
func (v *BeadsView) ProbeCmd() tea.Cmd {
	svc := v.beadsService()
	if svc == nil {
		return nil
	}
	id, target, ctx := v.id, v.target, v.ctx()
	return func() tea.Msg {
		res, err := svc.Resolve(ctx, target)
		if err != nil || res == nil || res.State != service.BeadsReady {
			return nil
		}
		return BeadsReadyMsg{View: id}
	}
}

// Init loads the target's beads and feature runs. The router calls it every
// time the view is switched to.
func (v *BeadsView) Init() tea.Cmd {
	if v.runs.open {
		return tea.Batch(v.load(false), v.openRun(v.runs.runID))
	}
	return v.load(false)
}

// load fetches the state and the issues. refresh drops the daemon's cached
// probe first. Only the newest load's reply is applied.
func (v *BeadsView) load(refresh bool) tea.Cmd {
	svc := v.beadsService()
	if svc == nil {
		v.loading, v.phase, v.err = false, beadsFailed, service.ErrUnavailable
		return nil
	}
	v.gen = beadsGen.Add(1)
	v.loading = true
	gen, target, filter, ctx := v.gen, v.target, v.filter, v.ctx()
	features := v.featureService()
	return func() tea.Msg {
		if refresh {
			// Best effort: the load below reports a daemon that is gone.
			_ = svc.Refresh(ctx, target)
		}
		res, err := svc.Resolve(ctx, target)
		if err != nil || res == nil || res.State != service.BeadsReady {
			if err == nil && res == nil {
				err = service.ErrUnavailable
			}
			return beadsLoadedMsg{gen: gen, res: res, err: err}
		}
		unlimited := service.BeadsListFilter{Limit: -1}
		readyList, err := svc.Ready(ctx, target, unlimited)
		if err != nil {
			return beadsLoadedMsg{gen: gen, res: res, err: err}
		}
		ready := make(map[string]bool, len(readyList.Issues))
		for _, issue := range readyList.Issues {
			ready[beadKey(issue)] = true
		}
		list := readyList
		if filter != beadsFilterReady {
			unlimited.All = filter == beadsFilterAll
			if list, err = svc.List(ctx, target, unlimited); err != nil {
				return beadsLoadedMsg{gen: gen, res: res, err: err}
			}
		}
		out := beadsLoadedMsg{gen: gen, res: res, issues: list.Issues, ready: ready}
		out.runs, out.runsErr = listRuns(ctx, features, target)
		return out
	}
}

// beadKey identifies an issue; two workspaces never share an entry.
func beadKey(issue service.BeadsIssue) string { return issue.Repo + "\x00" + issue.ID }

func (v *BeadsView) selected() (service.BeadsIssue, bool) {
	if v.cursor < 0 || v.cursor >= len(v.issues) {
		return service.BeadsIssue{}, false
	}
	return v.issues[v.cursor], true
}

// applyLoaded installs a load's reply, keeping the cursor on its issue.
func (v *BeadsView) applyLoaded(msg beadsLoadedMsg) tea.Cmd {
	if msg.gen != v.gen {
		return nil // a reply to an older load, or to another project
	}
	previous, hadPrevious := v.selected()
	v.loading, v.err, v.res = false, msg.err, msg.res
	v.issues, v.ready = msg.issues, msg.ready
	v.applyRuns(msg.runs, msg.runsErr)

	switch {
	case msg.err != nil:
		v.phase = beadsFailed
	case msg.res.State == service.BeadsNotInstalled:
		v.phase = beadsNotInstalled
	case msg.res.State == service.BeadsNotInitialized:
		v.phase = beadsNotInitialized
	default:
		v.phase = beadsReady
	}
	if v.phase != beadsReady {
		v.showDetail, v.detail = false, nil
		v.closeRun()
	}

	if hadPrevious {
		for i, issue := range v.issues {
			if beadKey(issue) == beadKey(previous) {
				v.cursor = i
				break
			}
		}
	}
	v.cursor = max(min(v.cursor, len(v.issues)-1), 0)

	if v.phase == beadsReady && !v.announced {
		v.announced = true
		id := v.id
		return func() tea.Msg { return BeadsReadyMsg{View: id} }
	}
	return nil
}

// openDetail fetches the selected issue with its dependencies and comments.
func (v *BeadsView) openDetail() tea.Cmd {
	issue, ok := v.selected()
	svc := v.beadsService()
	if !ok || svc == nil {
		return nil
	}
	v.showDetail, v.detail, v.detailErr, v.detailScroll = true, nil, nil, 0
	v.detailGen = beadsGen.Add(1)
	gen, target, id, ctx := v.detailGen, v.target, issue.ID, v.ctx()
	// With several workspaces, the issue's repo settles which one is meant
	// even if two share a prefix.
	if issue.Repo != "" {
		for _, r := range v.repos {
			if r.Name == issue.Repo {
				target.Repo = r.Path
			}
		}
	}
	return func() tea.Msg {
		res, err := svc.Show(ctx, target, id)
		if err != nil {
			return beadsDetailMsg{gen: gen, err: err}
		}
		if res.Issue == nil {
			return beadsDetailMsg{gen: gen, err: fmt.Errorf("no issue %s", id)}
		}
		return beadsDetailMsg{gen: gen, issue: res.Issue}
	}
}

// Update handles messages for the beads view.
func (v *BeadsView) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		return v, v.handleKey(msg)
	case beadsLoadedMsg:
		return v, v.applyLoaded(msg)
	case beadsDetailMsg:
		if msg.gen == v.detailGen && v.showDetail {
			v.detail, v.detailErr = msg.issue, msg.err
		}
	case beadsInitPlanMsg:
		return v, v.applyInitPlan(msg)
	case beadsInitDoneMsg:
		return v, v.applyInitDone(msg)
	case beadsInstallDoneMsg:
		return v, v.applyInstallDone(msg)
	case beadsExportedMsg:
		return v, v.applyExported(msg)
	case beadsViewerDoneMsg:
		return v, v.applyViewerDone(msg)
	case beadsRunStatusMsg:
		v.applyRunStatus(msg)
	case beadsFlashMsg:
		if msg.view == v.id {
			v.flash = msg.text
		}
	case tea.WindowSizeMsg:
		v.SetSize(msg.Width, msg.Height)
	}
	return v, nil
}

// CapturesInput keeps the app's global keys away from the dialogs.
func (v *BeadsView) CapturesInput() bool { return v.confirm.Visible || v.picker.visible }

// KeyBindings lists the view's keys for the help overlay.
func (v *BeadsView) KeyBindings() []components.KeyBinding {
	return []components.KeyBinding{
		{Key: "j/k", Description: "Move over the feature runs and the issues"},
		{Key: "enter", Description: "Run details (graph, flows, last land) / issue details"},
		{Key: "esc", Description: "Close details"},
		{Key: "a", Description: "Run: its live flow in the Flows view"},
		{Key: "A", Description: "Run: the agent of its live flow"},
		{Key: "f", Description: "Filter: open, ready, all (all shows ended runs too)"},
		{Key: "r", Description: "Refresh"},
		{Key: "v", Description: "Open in bv"},
		{Key: "i", Description: "Install beads / initialise / install bv"},
	}
}
