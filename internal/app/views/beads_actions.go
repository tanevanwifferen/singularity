package views

// The actions that leave the view: opening bv, and installing or
// initialising beads. Nothing is installed or initialised without a
// confirmation that shows the exact command. Installing runs on this host
// with the terminal handed over, because a package manager may prompt;
// initialising runs in the daemon.

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/service"

	tea "github.com/charmbracelet/bubbletea"
)

// Seams for tests, which must never run a real command.
var (
	beadsLookPath = exec.LookPath
	// beadsExec hands the terminal to cmd. With pause, it waits for Enter
	// afterwards, so the command's output can be read before the screen
	// is taken back.
	beadsExec = func(cmd *exec.Cmd, pause bool, done tea.ExecCallback) tea.Cmd {
		if pause {
			return tea.Exec(&pausedCommand{cmd: cmd}, done)
		}
		return tea.ExecProcess(cmd, done)
	}
	beadsFindViewer = service.FindBeadsViewer
)

// pausedCommand is a tea.ExecCommand that keeps a command's output on
// screen until the user presses Enter.
type pausedCommand struct {
	cmd    *exec.Cmd
	stdin  io.Reader
	stdout io.Writer
}

func (p *pausedCommand) SetStdin(r io.Reader)  { p.stdin, p.cmd.Stdin = r, r }
func (p *pausedCommand) SetStdout(w io.Writer) { p.stdout, p.cmd.Stdout = w, w }
func (p *pausedCommand) SetStderr(w io.Writer) { p.cmd.Stderr = w }

func (p *pausedCommand) Run() error {
	fmt.Fprintf(p.stdout, "\n$ %s\n\n", strings.Join(p.cmd.Args, " "))
	err := p.cmd.Run()
	if err != nil {
		fmt.Fprintf(p.stdout, "\nThe command failed: %v\n", err)
	}
	fmt.Fprint(p.stdout, "\nPress Enter to return to singularity. ")
	_, _ = bufio.NewReader(p.stdin).ReadString('\n')
	return err
}

// BeadsReply is the answer to something a BeadsView started. The router only
// hands messages to the view on screen, so the app passes these to the Beads
// view itself: an answer can take long (bd init), and a view that missed it
// would show the work as running for good.
type BeadsReply interface {
	tea.Msg
	// NeedsScreen says that applying the reply takes over the terminal, so
	// it is dropped when the user is no longer looking at the view.
	NeedsScreen() bool
	beadsReply()
}

func (beadsInitPlanMsg) NeedsScreen() bool    { return false }
func (beadsInitDoneMsg) NeedsScreen() bool    { return false }
func (beadsInstallDoneMsg) NeedsScreen() bool { return false }
func (beadsExportedMsg) NeedsScreen() bool    { return true } // starts bv
func (beadsViewerDoneMsg) NeedsScreen() bool  { return false }

func (beadsInitPlanMsg) beadsReply()    {}
func (beadsInitDoneMsg) beadsReply()    {}
func (beadsInstallDoneMsg) beadsReply() {}
func (beadsExportedMsg) beadsReply()    {}
func (beadsViewerDoneMsg) beadsReply()  {}

type beadsInitPlanMsg struct {
	view   uint64
	target service.BeadsTarget
	result *service.BeadsInitResult
	err    error
}

type beadsInitDoneMsg struct {
	view   uint64
	result *service.BeadsInitResult
	err    error
}

type beadsInstallDoneMsg struct {
	view uint64
	tool string
	err  error
}

type beadsExportedMsg struct {
	view      uint64
	path      string
	workspace service.BeadsWorkspace
	err       error
}

type beadsViewerDoneMsg struct {
	view uint64
	err  error
}

// offerAction is the install key: whatever is missing right now.
func (v *BeadsView) offerAction() tea.Cmd {
	switch {
	case v.busy != "":
		return nil
	case v.phase == beadsNotInstalled:
		v.confirmInstall(service.BeadsToolBd)
	case v.phase == beadsNotInitialized:
		return v.planInit(v.target)
	case v.offerViewer:
		v.confirmInstall(service.BeadsToolBv)
	}
	return nil
}

// dialogLines wraps text to the confirmation dialog, so a long command is
// shown whole.
func (v *BeadsView) dialogLines(lines ...string) string {
	width := modalWidth(v.width) - 6
	var out []string
	for _, line := range lines {
		if line == "" {
			out = append(out, "")
			continue
		}
		out = append(out, wordWrap(line, width)...)
	}
	return strings.Join(out, "\n")
}

func (v *BeadsView) confirmInstall(tool string) {
	plan, err := service.PlanBeadsInstall(tool, beadsLookPath)
	if err != nil {
		v.flash = err.Error()
		return
	}
	title := "Install beads"
	if tool == service.BeadsToolBv {
		title = "Install bv"
	}
	lines := []string{"Run this command on this machine?", "", plan.Display, ""}
	lines = append(lines, plan.Notes...)
	id, argv := v.id, plan.Argv
	v.confirm.Show(title, v.dialogLines(lines...), func() tea.Cmd {
		return beadsExec(exec.Command(argv[0], argv[1:]...), true, func(err error) tea.Msg {
			return beadsInstallDoneMsg{view: id, tool: tool, err: err}
		})
	})
}

func (v *BeadsView) applyInstallDone(msg beadsInstallDoneMsg) tea.Cmd {
	if msg.view != v.id {
		return nil
	}
	if msg.err != nil {
		v.flash = fmt.Sprintf("Installing %s failed: %v", msg.tool, msg.err)
	} else {
		v.flash = fmt.Sprintf("The %s install command finished.", msg.tool)
		if msg.tool == service.BeadsToolBv {
			v.offerViewer = false
		}
	}
	// Probe again whatever happened: a failed command may have done part.
	return v.load(true)
}

// planInit asks the daemon what initialising would run.
func (v *BeadsView) planInit(target service.BeadsTarget) tea.Cmd {
	svc := v.beadsService()
	if svc == nil {
		return nil
	}
	id, ctx := v.id, v.ctx()
	return func() tea.Msg {
		result, err := svc.Init(ctx, target, "", false)
		return beadsInitPlanMsg{view: id, target: target, result: result, err: err}
	}
}

func (v *BeadsView) applyInitPlan(msg beadsInitPlanMsg) tea.Cmd {
	if msg.view != v.id {
		return nil
	}
	if msg.err != nil {
		// A project of several repos without a git root has no single
		// place for beads: ask which repo.
		if errors.Is(msg.err, service.ErrInvalidRequest) && msg.target.Repo == "" && len(v.repos) > 1 {
			labels := make([]string, len(v.repos))
			for i, r := range v.repos {
				labels[i] = r.Name + "  " + r.Path
			}
			v.openPicker("Initialise beads in which repo?", labels, func(i int) tea.Cmd {
				target := v.target
				target.Repo = v.repos[i].Path
				return v.planInit(target)
			})
			return nil
		}
		v.flash = msg.err.Error()
		return nil
	}
	plan := msg.result.Plan
	lines := []string{"Run this in " + plan.Dir + "?", "", plan.Display, ""}
	lines = append(lines, plan.Notes...)
	target := msg.target
	v.confirm.Show("Initialise beads", v.dialogLines(lines...), func() tea.Cmd {
		return v.runInit(target)
	})
	return nil
}

func (v *BeadsView) runInit(target service.BeadsTarget) tea.Cmd {
	svc := v.beadsService()
	if svc == nil {
		return nil
	}
	v.busy = "Running bd init…"
	id, ctx := v.id, v.ctx()
	return func() tea.Msg {
		result, err := svc.Init(ctx, target, "", true)
		return beadsInitDoneMsg{view: id, result: result, err: err}
	}
}

func (v *BeadsView) applyInitDone(msg beadsInitDoneMsg) tea.Cmd {
	if msg.view != v.id {
		return nil
	}
	v.busy = ""
	if msg.err != nil {
		v.flash = "bd init failed: " + msg.err.Error()
		return v.load(true)
	}
	v.output = msg.result.Output
	v.flash = fmt.Sprintf("bd init finished: %s (esc hides its output)", msg.result.State)
	return v.load(true)
}

// openViewer is the open-in-bv key.
func (v *BeadsView) openViewer() tea.Cmd {
	if v.phase != beadsReady || v.res == nil || len(v.res.Workspaces) == 0 {
		v.flash = "bv needs beads that are ready."
		return nil
	}
	path, ok := beadsFindViewer(beadsLookPath)
	if !ok {
		hint := "bv is not installed"
		if plan, err := service.PlanBeadsInstall(service.BeadsToolBv, beadsLookPath); err == nil {
			v.offerViewer = true
			hint += " — press i to install bv (" + plan.Display + ")"
		} else {
			hint += " — " + err.Error()
		}
		v.flash = hint
		return nil
	}
	workspaces := v.res.Workspaces
	if len(workspaces) == 1 {
		return v.exportFor(path, workspaces[0])
	}
	labels := make([]string, len(workspaces))
	for i, w := range workspaces {
		labels[i] = fmt.Sprintf("%s  (prefix %s)", w.Repo, w.Prefix)
	}
	v.openPicker("Open bv for which repo?", labels, func(i int) tea.Cmd {
		return v.exportFor(path, workspaces[i])
	})
	return nil
}

// exportFor brings .beads/issues.jsonl, which bv reads, up to date before
// bv starts.
func (v *BeadsView) exportFor(path string, ws service.BeadsWorkspace) tea.Cmd {
	svc := v.beadsService()
	if svc == nil {
		return nil
	}
	id, target, ctx := v.id, v.target, v.ctx()
	return func() tea.Msg {
		_, err := svc.Export(ctx, target, ws.Repo)
		return beadsExportedMsg{view: id, path: path, workspace: ws, err: err}
	}
}

func (v *BeadsView) applyExported(msg beadsExportedMsg) tea.Cmd {
	if msg.view != v.id {
		return nil
	}
	ws := msg.workspace
	if info, err := os.Stat(ws.BeadsDir); err != nil || !info.IsDir() {
		v.flash = "bv runs on this machine, and " + ws.BeadsDir + " is not here (is the daemon remote?)"
		return nil
	}
	// A failed export is not fatal: bv refreshes the file itself.
	warning := ""
	if msg.err != nil {
		warning = fmt.Sprintf("export before bv failed: %v", msg.err)
	}
	v.flash = warning
	cmd := exec.Command(msg.path, "--db", ws.BeadsDir)
	cmd.Dir = ws.Dir
	cmd.Env = append(os.Environ(), "BEADS_DIR="+ws.BeadsDir)
	id := v.id
	return beadsExec(cmd, false, func(err error) tea.Msg {
		return beadsViewerDoneMsg{view: id, err: err}
	})
}

func (v *BeadsView) applyViewerDone(msg beadsViewerDoneMsg) tea.Cmd {
	if msg.view != v.id {
		return nil
	}
	if msg.err != nil {
		v.flash = "bv exited with an error: " + msg.err.Error()
	}
	// Issues may have changed while bv had the terminal.
	return v.load(true)
}
