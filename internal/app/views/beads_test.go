package views

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/service"
	"gitlab.com/tanevanwifferen1/singularity/internal/service/fake"

	tea "github.com/charmbracelet/bubbletea"
)

// beadsWorld is the fake daemon behind a BeadsView under test.
type beadsWorld struct {
	state      service.BeadsState
	workspaces []service.BeadsWorkspace
	err        error
	calls      []string
	initErr    error
}

func readyWorld(t *testing.T, prefix string) *beadsWorld {
	t.Helper()
	return &beadsWorld{state: service.BeadsReady, workspaces: []service.BeadsWorkspace{
		{Dir: t.TempDir(), BeadsDir: t.TempDir(), Prefix: prefix},
	}}
}

func (w *beadsWorld) stub() *fake.BeadsStub {
	issues := []service.BeadsIssue{
		{ID: "x-1", Title: "First issue", Status: "open", Priority: 1, IssueType: "task"},
		{ID: "x-2", Title: "Second issue", Status: "open", Priority: 2, IssueType: "bug"},
	}
	stub := fake.NewBeadsStub()
	stub.ResolveFn = func(_ context.Context, target service.BeadsTarget) (*service.BeadsResolution, error) {
		if w.err != nil {
			return nil, w.err
		}
		res := &service.BeadsResolution{Project: string(target.Project), ProjectName: "Ex", State: w.state}
		if w.state == service.BeadsReady {
			res.Workspaces = w.workspaces
		}
		return res, nil
	}
	stub.ReadyFn = func(_ context.Context, _ service.BeadsTarget, f service.BeadsListFilter) (*service.BeadsResult, error) {
		w.calls = append(w.calls, fmt.Sprintf("ready limit=%d", f.Limit))
		return &service.BeadsResult{Issues: issues[:1]}, nil
	}
	stub.ListFn = func(_ context.Context, _ service.BeadsTarget, f service.BeadsListFilter) (*service.BeadsResult, error) {
		w.calls = append(w.calls, fmt.Sprintf("list all=%v limit=%d", f.All, f.Limit))
		return &service.BeadsResult{Issues: issues}, nil
	}
	stub.ShowFn = func(_ context.Context, _ service.BeadsTarget, id string) (*service.BeadsResult, error) {
		return &service.BeadsResult{Issue: &service.BeadsIssue{
			ID: id, Title: "Second issue", Status: "open", IssueType: "bug",
			Description: "It breaks.\x1b[2J", AcceptanceCriteria: "It no longer breaks.",
			Dependencies: []service.BeadsDependency{{ID: "x-1", Title: "First issue", Status: "open", DependencyType: "blocks"}},
			Comments:     []service.BeadsComment{{Author: "ann", Text: "seen it too"}},
		}}, nil
	}
	stub.RefreshFn = func(context.Context, service.BeadsTarget) error {
		w.calls = append(w.calls, "refresh")
		return nil
	}
	stub.InitFn = func(_ context.Context, target service.BeadsTarget, _ string, run bool) (*service.BeadsInitResult, error) {
		w.calls = append(w.calls, fmt.Sprintf("init repo=%s run=%v", target.Repo, run))
		if w.initErr != nil && target.Repo == "" {
			return nil, w.initErr
		}
		out := &service.BeadsInitResult{Plan: service.BeadsInitPlan{
			Dir: "/code/x", Display: "bd init --non-interactive", Notes: []string{"bd also writes AGENTS.md."},
		}, State: w.state}
		if run {
			w.state = service.BeadsReady
			out.Ran, out.State, out.Output = true, service.BeadsReady, "initialised the database"
		}
		return out, nil
	}
	stub.ExportFn = func(_ context.Context, _ service.BeadsTarget, repo string) (*service.BeadsResult, error) {
		w.calls = append(w.calls, "export repo="+repo)
		return &service.BeadsResult{}, nil
	}
	return stub
}

func newBeadsTestView(t *testing.T, w *beadsWorld, repos ...BeadsRepo) *BeadsView {
	t.Helper()
	svcs := fake.New()
	svcs.Beads = w.stub()
	v := NewBeadsView(service.BeadsTarget{Project: "proj-x"}, "Ex", repos)
	v.SetServices(svcs)
	v.SetSize(120, 30)
	return v
}

// drive runs a command and feeds what it produces back into the view,
// returning the messages the view did not consume itself (BeadsReadyMsg,
// and the jumps to the Flows and Agents views).
func drive(t *testing.T, v *BeadsView, cmd tea.Cmd) []tea.Msg {
	t.Helper()
	if cmd == nil {
		return nil
	}
	switch msg := cmd().(type) {
	case nil:
		return nil
	case tea.BatchMsg:
		var out []tea.Msg
		for _, c := range msg {
			out = append(out, drive(t, v, c)...)
		}
		return out
	case BeadsReadyMsg, OpenFlowMsg, OpenAgentMsg:
		return []tea.Msg{msg}
	default:
		_, next := v.Update(msg)
		return drive(t, v, next)
	}
}

func loadedBeadsView(t *testing.T, w *beadsWorld, repos ...BeadsRepo) *BeadsView {
	t.Helper()
	v := newBeadsTestView(t, w, repos...)
	drive(t, v, v.Init())
	return v
}

func pressBead(t *testing.T, v *BeadsView, key string) []tea.Msg {
	t.Helper()
	_, cmd := v.Update(beadsKey(key))
	return drive(t, v, cmd)
}

func beadsKey(key string) tea.KeyMsg {
	switch key {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
}

func wantInView(t *testing.T, v *BeadsView, wants ...string) {
	t.Helper()
	out := v.View()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("view lacks %q:\n%s", want, out)
		}
	}
}

func TestBeadsViewList(t *testing.T) {
	v := newBeadsTestView(t, readyWorld(t, "x"))
	cmd := v.Init()
	wantInView(t, v, "Loading beads for Ex")
	got := drive(t, v, cmd)
	wantInView(t, v, "Beads — Ex", "prefix x", "filter: open (2)", "x-1", "P1", "task", "First issue", "x-2", "bug")
	for _, line := range strings.Split(v.View(), "\n") {
		if strings.Contains(line, "x-1") && !strings.Contains(line, "★") {
			t.Errorf("the ready issue is not marked: %q", line)
		}
		if strings.Contains(line, "x-2") && strings.Contains(line, "★") {
			t.Errorf("a blocked issue is marked ready: %q", line)
		}
	}
	// Loading ready beads asks for a place in the tab bar, once.
	if len(got) != 1 || got[0] != (BeadsReadyMsg{View: v.ID()}) {
		t.Errorf("messages = %#v", got)
	}
	if again := drive(t, v, v.Init()); len(again) != 0 {
		t.Errorf("announced again: %#v", again)
	}
}

func TestBeadsViewDetail(t *testing.T) {
	v := loadedBeadsView(t, readyWorld(t, "x"))
	pressBead(t, v, "j")
	pressBead(t, v, "j") // clamps at the end
	if issue, _ := v.selected(); issue.ID != "x-2" {
		t.Fatalf("cursor on %s", issue.ID)
	}
	pressBead(t, v, "k")
	pressBead(t, v, "j")
	pressBead(t, v, "enter")
	wantInView(t, v, "x-2 — Second issue", "Description", "It breaks.", "Acceptance criteria", "Dependencies",
		"x-1 (blocks) open — First issue", "Comments (1)", "ann:", "seen it too")
	if strings.Contains(v.View(), "\x1b[2J") {
		t.Error("an escape sequence in issue text reached the terminal")
	}
	// j scrolls the detail pane rather than moving the list cursor.
	v.SetSize(120, 12)
	pressBead(t, v, "j")
	if v.detailScroll != 1 || v.cursor != 1 {
		t.Errorf("scroll=%d cursor=%d", v.detailScroll, v.cursor)
	}
	pressBead(t, v, "esc")
	if v.showDetail {
		t.Error("esc did not close the details")
	}
}

func TestBeadsViewFilterAndRefresh(t *testing.T) {
	w := readyWorld(t, "x")
	v := loadedBeadsView(t, w)
	step := func(key, filter string, wantCalls ...string) {
		t.Helper()
		w.calls = nil
		pressBead(t, v, key)
		if v.filter.String() != filter || !reflect.DeepEqual(w.calls, wantCalls) {
			t.Errorf("%s: filter=%s calls=%q, want %s %q", key, v.filter, w.calls, filter, wantCalls)
		}
	}
	step("f", "ready", "ready limit=-1")
	step("f", "all", "ready limit=-1", "list all=true limit=-1")
	step("f", "open", "ready limit=-1", "list all=false limit=-1")
	step("r", "open", "refresh", "ready limit=-1", "list all=false limit=-1")
}

func TestBeadsViewNotReadyAndErrorStates(t *testing.T) {
	cases := []struct {
		name  string
		world *beadsWorld
		wants []string
	}{
		{"not installed", &beadsWorld{state: service.BeadsNotInstalled}, []string{"beads is not installed", "[i] Install beads"}},
		{"not initialised", &beadsWorld{state: service.BeadsNotInitialized}, []string{"no beads database", "[i] Initialise beads in this repo"}},
		{"error", &beadsWorld{err: errors.New("bd list failed: the database is locked")}, []string{"the database is locked", "r to retry"}},
	}
	for _, c := range cases {
		v := loadedBeadsView(t, c.world)
		wantInView(t, v, c.wants...)
		// Every key must be harmless with no data.
		for _, key := range []string{"j", "k", "enter", "esc", "v"} {
			pressBead(t, v, key)
			_ = v.View()
		}
	}

	// A view with no services at all renders too.
	v := NewBeadsView(service.BeadsTarget{Repo: "/r"}, "r", nil)
	drive(t, v, v.Init())
	for _, key := range []string{"j", "enter", "r", "f", "v", "i"} {
		pressBead(t, v, key)
	}
	wantInView(t, v, "Beads — r", "r to retry")
}

// execRecorder replaces the terminal hand-over; nothing is ever run.
type execRecorder struct {
	argv  [][]string
	dirs  []string
	pause []bool
	done  tea.ExecCallback
}

func recordExec(t *testing.T, have ...string) *execRecorder {
	t.Helper()
	r := &execRecorder{}
	oldExec, oldLook, oldFind := beadsExec, beadsLookPath, beadsFindViewer
	t.Cleanup(func() { beadsExec, beadsLookPath, beadsFindViewer = oldExec, oldLook, oldFind })
	beadsExec = func(cmd *exec.Cmd, pause bool, done tea.ExecCallback) tea.Cmd {
		r.argv, r.dirs, r.pause, r.done = append(r.argv, cmd.Args), append(r.dirs, cmd.Dir), append(r.pause, pause), done
		return func() tea.Msg { return nil }
	}
	beadsLookPath = func(name string) (string, error) {
		for _, h := range have {
			if h == name {
				return "/fake/" + name, nil
			}
		}
		return "", os.ErrNotExist
	}
	beadsFindViewer = func(lookPath func(string) (string, error)) (string, bool) {
		path, err := lookPath("bv")
		return path, err == nil
	}
	return r
}

func TestBeadsViewInstallConfirmAndDecline(t *testing.T) {
	rec := recordExec(t, "yay")
	w := &beadsWorld{state: service.BeadsNotInstalled}
	v := loadedBeadsView(t, w)

	pressBead(t, v, "i")
	wantInView(t, v, "Install beads", "yay -S beads-bin", "y: Confirm")
	if !v.CapturesInput() {
		t.Error("the dialog must capture input")
	}
	w.calls = nil
	_, cmd := v.Update(beadsKey("n"))
	if cmd != nil || v.confirm.Visible || len(rec.argv) != 0 || len(w.calls) != 0 || v.phase != beadsNotInstalled {
		t.Errorf("declining changed something: cmd=%v argv=%v calls=%v phase=%v", cmd != nil, rec.argv, w.calls, v.phase)
	}

	pressBead(t, v, "i")
	pressBead(t, v, "y")
	if len(rec.argv) != 1 || !reflect.DeepEqual(rec.argv[0], []string{"yay", "-S", "beads-bin"}) || !rec.pause[0] {
		t.Fatalf("exec = %q pause=%v", rec.argv, rec.pause)
	}
	// When the command returns, beads are probed again.
	w.state, w.calls = service.BeadsNotInitialized, nil
	_, cmd = v.Update(rec.done(nil))
	drive(t, v, cmd)
	if len(w.calls) != 1 || w.calls[0] != "refresh" || v.phase != beadsNotInitialized {
		t.Errorf("after install: calls=%q phase=%v", w.calls, v.phase)
	}
}

func TestBeadsViewInitConfirmAndDecline(t *testing.T) {
	recordExec(t)
	w := &beadsWorld{state: service.BeadsNotInitialized, workspaces: []service.BeadsWorkspace{{Prefix: "x"}}}
	v := loadedBeadsView(t, w)

	w.calls = nil
	pressBead(t, v, "i")
	wantInView(t, v, "Initialise beads", "bd init --non-interactive", "/code/x", "AGENTS.md")
	pressBead(t, v, "n")
	if !reflect.DeepEqual(w.calls, []string{"init repo= run=false"}) || v.phase != beadsNotInitialized {
		t.Errorf("declining: calls=%q phase=%v", w.calls, v.phase)
	}

	pressBead(t, v, "i")
	w.calls = nil
	got := pressBead(t, v, "y")
	if len(w.calls) == 0 || w.calls[0] != "init repo= run=true" {
		t.Fatalf("confirm: calls=%q", w.calls)
	}
	wantInView(t, v, "initialised the database", "bd init finished: ready")
	if v.phase != beadsReady || len(got) != 1 {
		t.Errorf("after init: phase=%v messages=%v", v.phase, got)
	}
	pressBead(t, v, "esc")
	wantInView(t, v, "First issue")
}

// A project of several repos with no git root is asked where.
func TestBeadsViewInitAsksWhichRepo(t *testing.T) {
	w := &beadsWorld{state: service.BeadsNotInitialized,
		initErr: fmt.Errorf("%w: pick one with --repo", service.ErrInvalidRequest)}
	v := loadedBeadsView(t, w, BeadsRepo{Name: "api", Path: "/x/api"}, BeadsRepo{Name: "web", Path: "/x/web"})
	pressBead(t, v, "i")
	wantInView(t, v, "Initialise beads in which repo?", "api", "web")
	w.calls = nil
	pressBead(t, v, "j")
	pressBead(t, v, "enter")
	if !reflect.DeepEqual(w.calls, []string{"init repo=/x/web run=false"}) || !v.confirm.Visible {
		t.Errorf("calls=%q confirm=%v", w.calls, v.confirm.Visible)
	}
}

func TestBeadsViewViewerMissing(t *testing.T) {
	rec := recordExec(t, "yay")
	v := loadedBeadsView(t, readyWorld(t, "x"))

	// Without the hint, 'i' does nothing on a ready view.
	pressBead(t, v, "i")
	if v.confirm.Visible {
		t.Fatal("'i' offered an install unasked")
	}
	pressBead(t, v, "v")
	wantInView(t, v, "bv is not installed", "press i to install bv", "yay -S beads-viewer-bin")
	pressBead(t, v, "i")
	wantInView(t, v, "Install bv", "yay -S beads-viewer-bin")
	pressBead(t, v, "esc")
	if len(rec.argv) != 0 {
		t.Errorf("declined, yet ran %q", rec.argv)
	}
}

func TestBeadsViewOpenViewer(t *testing.T) {
	rec := recordExec(t, "bv")
	w := readyWorld(t, "x")
	v := loadedBeadsView(t, w)
	w.calls = nil
	pressBead(t, v, "v")
	ws := w.workspaces[0]
	if !reflect.DeepEqual(w.calls, []string{"export repo="}) {
		t.Errorf("calls before bv = %q", w.calls)
	}
	if len(rec.argv) != 1 || !reflect.DeepEqual(rec.argv[0], []string{"/fake/bv", "--db", ws.BeadsDir}) || rec.dirs[0] != ws.Dir || rec.pause[0] {
		t.Fatalf("exec = %q in %q pause=%v", rec.argv, rec.dirs, rec.pause)
	}
	// Back from bv, the issues are loaded again.
	w.calls = nil
	_, cmd := v.Update(rec.done(nil))
	drive(t, v, cmd)
	if len(w.calls) == 0 || w.calls[0] != "refresh" {
		t.Errorf("after bv: calls=%q", w.calls)
	}

	// Several workspaces: ask which repo.
	w.workspaces = []service.BeadsWorkspace{
		{Repo: "api", Dir: t.TempDir(), BeadsDir: t.TempDir(), Prefix: "api"},
		{Repo: "web", Dir: t.TempDir(), BeadsDir: t.TempDir(), Prefix: "web"},
	}
	drive(t, v, v.Init())
	wantInView(t, v, "api[api] web[web]")
	pressBead(t, v, "v")
	wantInView(t, v, "Open bv for which repo?")
	pressBead(t, v, "j")
	pressBead(t, v, "enter")
	if got := rec.argv[len(rec.argv)-1]; got[2] != w.workspaces[1].BeadsDir || rec.dirs[len(rec.dirs)-1] != w.workspaces[1].Dir {
		t.Errorf("bv opened for %q", got)
	}
}

// Only the newest load is applied: a slower, older reply is dropped.
func TestBeadsViewStaleReply(t *testing.T) {
	w := readyWorld(t, "x")
	v := newBeadsTestView(t, w)
	older := v.Init()()
	newer := v.Init()()
	v.Update(older)
	if len(v.issues) != 0 || !v.loading {
		t.Fatalf("a stale reply was applied: %d issues, loading=%v", len(v.issues), v.loading)
	}
	v.Update(newer)
	if len(v.issues) != 2 || v.loading {
		t.Fatalf("the current reply was not applied: %d issues", len(v.issues))
	}

	// A reply for another view instance matches nothing, whichever order
	// the two were created in.
	other := newBeadsTestView(t, readyWorld(t, "y"))
	pending := other.Init()
	other.Update(newer)
	if len(other.issues) != 0 || !other.loading {
		t.Error("another view's reply was applied")
	}
	drive(t, other, pending)
	if len(other.issues) != 2 {
		t.Error("its own reply was not applied")
	}
}

// The app delivers action replies to the view even when another one is on
// screen. Only the reply that starts bv may take the terminal over, so it is
// the only one dropped then.
func TestBeadsRepliesThatNeedTheScreen(t *testing.T) {
	for _, reply := range []BeadsReply{
		beadsLoadedMsg{}, beadsDetailMsg{}, beadsInitPlanMsg{}, beadsInitDoneMsg{},
		beadsInstallDoneMsg{}, beadsExportedMsg{}, beadsViewerDoneMsg{},
	} {
		_, starts := reply.(beadsExportedMsg)
		if reply.NeedsScreen() != starts {
			t.Errorf("%T.NeedsScreen() = %v", reply, reply.NeedsScreen())
		}
	}
}
