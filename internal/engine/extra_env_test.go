package engine

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// ExtraEnv wins over a value the backend's environment already carries.
func TestAgentEnvExtraWins(t *testing.T) {
	t.Setenv("BEADS_DIR", "/inherited")
	cmd := exec.Command("sh", "-c", "printf %s \"$BEADS_DIR\"")
	cmd.Env = agentEnv(NewClaudeBackend(), []string{"BEADS_DIR=/repo/.beads"})
	out, err := cmd.Output()
	if err != nil || string(out) != "/repo/.beads" {
		t.Errorf("BEADS_DIR = %q, %v", out, err)
	}
}

// An hc terminal gets the hc core's environment, not the driver's, so the
// extra variables have to go through terminal.run's env.
func TestHerdrTerminalEnv(t *testing.T) {
	b := NewHerdrBackend().(*herdrBackend)
	b.SetTerminalEnv([]string{"BEADS_DIR=/repo with space/.beads"})
	args := b.Args("", "", 0, nil)
	flag, sep := slices.Index(args, "--env"), slices.Index(args, "--")
	if flag < 0 || sep < flag || args[flag+1] != "BEADS_DIR=/repo with space/.beads" {
		t.Fatalf("driver args = %q", args)
	}
	if slices.Contains(NewHerdrBackend().Args("", "", 0, nil), "--env") {
		t.Error("an agent without extra variables must get no --env")
	}

	f := newHCFake(t)
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	d.env = []string{"BEADS_DIR=/repo/.beads"}
	if code := d.run(strings.NewReader("")); code != 0 {
		t.Fatalf("run() = %d\n%s", code, out.String())
	}
	runs := f.calls("terminal.run")
	if len(runs) != 1 {
		t.Fatalf("terminal.run called %d times", len(runs))
	}
	env := runs[0].Params["env"].(map[string]any)
	if env["BEADS_DIR"] != "/repo/.beads" {
		t.Errorf("env[BEADS_DIR] = %v", env["BEADS_DIR"])
	}
	// The beads pin adds to the backend's own overrides.
	if env["CLAUDE_NO_ANALYTICS"] != "true" || env["PATH"] != os.Getenv("PATH") {
		t.Errorf("env lost the backend's own overrides: %v", env)
	}
}
