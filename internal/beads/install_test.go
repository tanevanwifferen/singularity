package beads_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
)

// fakeMachine makes PATH hold only the named fake executables. Each one
// writes its arguments to <name>.args, so nothing real can ever run.
func fakeMachine(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range names {
		script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > '" + filepath.Join(dir, name+".args") + "'\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	t.Cleanup(beads.SetFallbackDirs())
	return dir
}

func TestPlanInstallPerMethod(t *testing.T) {
	cases := []struct {
		have     []string
		tool     string
		method   string
		argv     []string
		needsTTY bool
	}{
		{[]string{"yay", "paru", "brew", "curl", "bash"}, "bd", "aur-yay", []string{"yay", "-S", "beads-bin"}, true},
		{[]string{"yay"}, "bv", "aur-yay", []string{"yay", "-S", "beads-viewer-bin"}, true},
		{[]string{"paru", "brew"}, "bd", "aur-paru", []string{"paru", "-S", "beads-bin"}, true},
		{[]string{"paru"}, "bv", "aur-paru", []string{"paru", "-S", "beads-viewer-bin"}, true},
		{[]string{"brew", "curl", "bash"}, "bd", "homebrew", []string{"brew", "install", "beads"}, false},
		{[]string{"brew"}, "bv", "homebrew", []string{"brew", "install", "dicklesworthstone/tap/bv"}, false},
		{[]string{"curl", "bash"}, "bd", "script", []string{"bash", "-c", "curl -fsSL https://raw.githubusercontent.com/gastownhall/beads/main/scripts/install.sh | bash"}, true},
		{[]string{"curl", "bash"}, "bv", "script", []string{"bash", "-c", `curl -fsSL "https://raw.githubusercontent.com/Dicklesworthstone/beads_viewer/9f7d0b703d845f2c050e6fdcd68887414e2b1a3f/install.sh" | bash`}, true},
	}
	for _, c := range cases {
		fakeMachine(t, c.have...)
		plan, err := beads.PlanInstall(c.tool, exec.LookPath)
		if err != nil {
			t.Fatalf("%v %s: %v", c.have, c.tool, err)
		}
		if plan.Method != c.method || !reflect.DeepEqual(plan.Argv, c.argv) || plan.NeedsTTY != c.needsTTY {
			t.Errorf("%v %s: method=%s argv=%q tty=%v", c.have, c.tool, plan.Method, plan.Argv, plan.NeedsTTY)
		}
		if plan.Source == "" || plan.Display == "" {
			t.Errorf("%v %s: plan lacks source or command: %+v", c.have, c.tool, plan)
		}
		for _, arg := range plan.Argv {
			if arg == "sudo" || arg == "--noconfirm" {
				t.Errorf("%v %s: the plan must not add %s", c.have, c.tool, arg)
			}
		}
	}
}

func TestPlanInstallNoMethod(t *testing.T) {
	fakeMachine(t, "curl") // curl without bash is not enough
	_, err := beads.PlanInstall("bd", exec.LookPath)
	if !errors.Is(err, beads.ErrNoInstallMethod) || !strings.Contains(err.Error(), "https://") {
		t.Errorf("err = %v", err)
	}
	if _, err := beads.PlanInstall("rm", exec.LookPath); err == nil {
		t.Error("unknown tool accepted")
	}
}

// --run executes exactly the planned argument vector.
func TestRunInstallRunsThePlan(t *testing.T) {
	dir := fakeMachine(t, "yay")
	plan, err := beads.PlanInstall("bd", exec.LookPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var out bytes.Buffer

	var ran []string
	if err := beads.RunInstall(ctx, plan, nil, &out, &out, true, func(c *exec.Cmd) error {
		ran = c.Args
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ran, plan.Argv) {
		t.Errorf("argv = %q, want %q", ran, plan.Argv)
	}

	// And for real, against the fake yay.
	if err := beads.RunInstall(ctx, plan, nil, &out, &out, true, nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "yay.args"))
	if err != nil || string(got) != "-S\nbeads-bin\n" {
		t.Errorf("yay args = %q, %v", got, err)
	}
}

func TestRunInstallWithoutTTY(t *testing.T) {
	fakeMachine(t, "yay")
	plan, _ := beads.PlanInstall("bd", exec.LookPath)
	err := beads.RunInstall(context.Background(), plan, nil, nil, nil, false, func(*exec.Cmd) error {
		t.Fatal("a prompting command ran without a terminal")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "yay -S beads-bin") {
		t.Errorf("err = %v, want the command for the user to run", err)
	}
}

func TestPlanInit(t *testing.T) {
	plan := beads.PlanInit("/code/x", "x")
	if want := []string{"bd", "init", "--non-interactive", "--prefix=x"}; !reflect.DeepEqual(plan.Argv, want) {
		t.Errorf("argv = %q", plan.Argv)
	}
	if !strings.Contains(strings.Join(plan.Notes, " "), "AGENTS.md") {
		t.Error("the plan must say what else bd init writes")
	}
}
