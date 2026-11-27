package engine

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/config"
)

// TestHerdrDriverHCIntegration runs the built driver against the real hc and
// a real interactive claude (one tiny prompt on the cheapest model). The
// stub-based tests prove the protocol and the ordering; only this proves that
// hc takes the requests as written and that a real completion comes back.
//
// It creates one terminal, labelled singl-test=<random>, and looks at no
// others. Run with SINGL_HC_INTEGRATION=1.
func TestHerdrDriverHCIntegration(t *testing.T) {
	if os.Getenv("SINGL_HC_INTEGRATION") == "" {
		t.Skip("set SINGL_HC_INTEGRATION=1 to run against the real hc (costs one tiny claude turn)")
	}
	hcBin, err := resolveHCBinary(configuredHCBinary())
	if err != nil {
		t.Skipf("hc not available: %v", err)
	}
	if err := herdrPreflight(); err != nil {
		t.Skipf("hc not usable: %v", err)
	}

	// The driver is a subcommand of the singularity binary, so build it.
	bin := filepath.Join(t.TempDir(), "singularity")
	build := exec.Command("go", "build", "-o", bin, "gitlab.com/tanevanwifferen1/singularity/cmd/singularity")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build singularity: %v: %s", err, out)
	}

	SetModels(config.DefaultModelsConfig())
	t.Cleanup(func() { SetModels(nil) })

	mark := randomHex(4)
	b := &herdrBackend{name: "singl-it-" + mark, sessionID: newSessionUUID()}
	b.SetLabels(map[string]string{"singl-test": mark})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, b.Args("haiku", "", 0, nil)...)
	cmd.Dir = t.TempDir()
	cmd.Env = b.Env()
	// SIGTERM, not the default SIGKILL, so a failed test still cleans up.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = herdrTerminationGrace
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	waited := false
	t.Cleanup(func() {
		if !waited {
			cancel()
			_ = cmd.Wait()
		}
	})

	task, err := b.InitialInput("reply with the word ok", "")
	if err != nil {
		t.Fatalf("InitialInput: %v", err)
	}
	// The driver reads stdin once claude is up; the pipe buffers until then.
	if _, err := stdin.Write(task); err != nil {
		t.Fatalf("write task: %v", err)
	}

	var terminal string
	var text []string
	var result *BackendEvent
	lines := bufio.NewReader(stdout)
	var readErr error
	for result == nil && readErr == nil {
		var line []byte
		line, readErr = lines.ReadBytes('\n')
		events, _ := b.ParseEvent(bytes.TrimRight(line, "\n"))
		for _, ev := range events {
			switch ev.Kind {
			case BackendSessionInit:
				terminal = ev.Terminal
			case BackendText:
				text = append(text, ev.Content)
			case BackendError:
				t.Logf("driver error event: %s", ev.Content)
			case BackendResult:
				result = ev
			}
		}
	}
	if result == nil {
		t.Fatalf("the driver ended without a result (read error: %v)", readErr)
	}
	if result.IsResultError {
		t.Fatalf("turn result = %+v, want success", result)
	}
	// Text must precede the result: consumers read it on that signal.
	if reply := strings.ToLower(strings.Join(text, "\n")); !strings.Contains(reply, "ok") {
		t.Errorf("text before the result = %q, want the reply (ok)", reply)
	}

	if err := stdin.Close(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}
	waited = true
	if err := cmd.Wait(); err != nil {
		t.Errorf("driver exit: %v, want a clean exit after stdin EOF", err)
	}
	if terminal == "" {
		t.Fatal("no terminal address was reported")
	}
	if _, err := (hcClient{bin: hcBin}).get(ctx, terminal); hcKind(err) != hcKindNotFound {
		t.Errorf("terminal %s is still there after the driver exited (err %v)", terminal, err)
	}
}
