package beads

// Installing bd and bv is only ever OFFERED. PlanInstall says what would run
// and nothing in this package runs it unasked: RunInstall is reached from
// `singl beads install --run` and from the TUI's confirmed dialog.
//
// It runs on the CLIENT's host, not through the daemon: package managers
// prompt (sudo included) and need the user's terminal, which a daemon does
// not have. No sudo and no --noconfirm are added; the command runs exactly
// as documented.
//
// Sources (checked 2026-11-27):
//   - bd: https://github.com/steveyegge/beads (now gastownhall/beads),
//     docs/getting-started/installation.md at
//     https://raw.githubusercontent.com/gastownhall/beads/main/docs/getting-started/installation.md
//     Homebrew core `brew install beads`, and the install script below. The
//     page lists the community AUR package beads-git; singularity offers
//     the AUR binary package beads-bin instead, as its owner asked.
//   - bv: https://github.com/Dicklesworthstone/beads_viewer README at
//     https://raw.githubusercontent.com/Dicklesworthstone/beads_viewer/main/README.md
//     Homebrew tap `brew install dicklesworthstone/tap/bv`, and an install
//     script pinned to a reviewed commit. The AUR package
//     beads-viewer-bin is not in the README; it exists in the AUR.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// Tool names accepted by PlanInstall.
const (
	ToolBd = "bd"
	ToolBv = "bv"
)

const (
	bdDocURL = "https://raw.githubusercontent.com/gastownhall/beads/main/docs/getting-started/installation.md"
	bvDocURL = "https://raw.githubusercontent.com/Dicklesworthstone/beads_viewer/main/README.md"

	// These two are the only command lines handed to a shell anywhere in
	// the beads support. They are constant literals, taken from the
	// documents above, with nothing interpolated into them.
	bdScript = "curl -fsSL https://raw.githubusercontent.com/gastownhall/beads/main/scripts/install.sh | bash"
	bvScript = `curl -fsSL "https://raw.githubusercontent.com/Dicklesworthstone/beads_viewer/9f7d0b703d845f2c050e6fdcd68887414e2b1a3f/install.sh" | bash`
)

// ErrNoInstallMethod means this machine has none of the supported ways to
// install the tool.
var ErrNoInstallMethod = errors.New("no supported install method found on this machine")

// InstallPlan is one way to install a tool.
type InstallPlan struct {
	Tool string `json:"tool"`
	// Method is aur-yay, aur-paru, homebrew or script.
	Method string `json:"method"`
	// Argv is exactly what --run executes.
	Argv []string `json:"argv"`
	// Display is Argv as a user would type it.
	Display string `json:"command"`
	// Source is the document the method comes from.
	Source string `json:"source"`
	// NeedsTTY means the command may prompt.
	NeedsTTY bool     `json:"needs_tty"`
	Notes    []string `json:"notes,omitempty"`
}

// PlanInstall picks the install method for tool ("bd" or "bv"), offering
// only what exists on this machine: Arch's AUR through yay or paru, then
// Homebrew, then the documented install script.
func PlanInstall(tool string, lookPath LookPathFunc) (InstallPlan, error) {
	var aurPkg, brewPkg, script, source string
	switch tool {
	case ToolBd:
		aurPkg, brewPkg, script, source = "beads-bin", "beads", bdScript, bdDocURL
	case ToolBv:
		aurPkg, brewPkg, script, source = "beads-viewer-bin", "dicklesworthstone/tap/bv", bvScript, bvDocURL
	default:
		return InstallPlan{}, fmt.Errorf("unknown tool %q: want bd or bv", tool)
	}
	has := func(name string) bool { _, err := lookPath(name); return err == nil }
	plan := InstallPlan{Tool: tool, Source: source}

	switch {
	case has("yay"):
		plan.Method, plan.Argv, plan.NeedsTTY = "aur-yay", []string{"yay", "-S", aurPkg}, true
	case has("paru"):
		plan.Method, plan.Argv, plan.NeedsTTY = "aur-paru", []string{"paru", "-S", aurPkg}, true
	case has("brew"):
		plan.Method, plan.Argv = "homebrew", []string{"brew", "install", brewPkg}
	case has("curl") && has("bash"):
		plan.Method, plan.Argv, plan.NeedsTTY = "script", []string{"bash", "-c", script}, true
		plan.Notes = []string{"This downloads a script and runs it. Read it first: " + source}
		plan.Display = script
	default:
		return InstallPlan{}, fmt.Errorf("%w (need yay, paru, brew, or curl and bash); see %s", ErrNoInstallMethod, source)
	}
	if plan.Display == "" {
		plan.Display = strings.Join(plan.Argv, " ")
	}
	if strings.HasPrefix(plan.Method, "aur-") {
		plan.Notes = append(plan.Notes, "The package manager may ask for confirmation and for your sudo password.")
	}
	return plan, nil
}

// ExecFunc runs a prepared command. Tests replace it to observe the argument
// vector without running anything.
type ExecFunc func(*exec.Cmd) error

// RunInstall executes plan with the given streams. isTTY says whether stdin
// is a terminal: a command that may prompt is not started without one, and
// the error carries the command for the user to run.
func RunInstall(ctx context.Context, plan InstallPlan, stdin io.Reader, stdout, stderr io.Writer, isTTY bool, run ExecFunc) error {
	if len(plan.Argv) == 0 {
		return errors.New("empty install plan")
	}
	if plan.NeedsTTY && !isTTY {
		return fmt.Errorf("installing %s may prompt (for confirmation or a password) and there is no terminal; run this yourself:\n  %s",
			plan.Tool, plan.Display)
	}
	cmd := exec.CommandContext(ctx, plan.Argv[0], plan.Argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	cmd.Env = os.Environ()
	if run == nil {
		run = func(c *exec.Cmd) error { return c.Run() }
	}
	if err := run(cmd); err != nil {
		return fmt.Errorf("%s: %w", plan.Display, err)
	}
	return nil
}

// InitPlan is what initialising beads in a repository would do.
type InitPlan struct {
	// Dir is the main repository root bd init runs in.
	Dir     string   `json:"dir"`
	Argv    []string `json:"argv"`
	Display string   `json:"command"`
	Notes   []string `json:"notes,omitempty"`
}

// PlanInit describes `bd init` in dir.
func PlanInit(dir, prefix string) InitPlan {
	argv := append([]string{ToolBd}, InitArgs(prefix)...)
	return InitPlan{
		Dir: dir, Argv: argv, Display: strings.Join(argv, " "),
		Notes: []string{
			"bd also writes AGENTS.md, CLAUDE.md, .claude/, .codex/, .cursor/ and git hooks.",
			"To skip those, run it yourself with --skip-agents --skip-hooks.",
		},
	}
}
