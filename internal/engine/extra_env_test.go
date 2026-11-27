package engine

import (
	"os/exec"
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
