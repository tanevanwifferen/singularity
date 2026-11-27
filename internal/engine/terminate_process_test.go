package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestTerminateProcessSignalsBeforeKilling(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SIGTERM handling is not portable to windows")
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "cleaned")
	ready := filepath.Join(dir, "ready")
	// Stands in for the driver: it has work to finish on the way out (there,
	// ending the hc terminal) and only gets to do it if it is signalled
	// rather than SIGKILLed.
	cmd := exec.Command("sh", "-c", `trap 'printf done > `+marker+`; exit 0' TERM
printf ready > `+ready+`
while :; do sleep 0.05; done`)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	// Signalling before the trap is installed would just terminate it, which
	// would prove nothing.
	for i := 0; ; i++ {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if i > 200 {
			t.Fatal("helper process never installed its signal handler")
		}
		time.Sleep(10 * time.Millisecond)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()

	start := time.Now()
	if err := terminateProcess(cmd.Process, done, 5*time.Second); err != nil {
		t.Fatalf("terminateProcess: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Errorf("took %s — it waited out the grace period instead of noticing the clean exit", elapsed)
	}
	if _, err := os.ReadFile(marker); err != nil {
		t.Errorf("the process never ran its cleanup handler: %v", err)
	}
}

func TestTerminateProcessKillsWithoutGrace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signal handling is not portable to windows")
	}
	// Zero grace is what every backend that does not implement
	// GracefulBackend gets: straight to SIGKILL, unchanged behaviour.
	cmd := exec.Command("sh", "-c", `trap '' TERM; while :; do sleep 0.05; done`)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	if err := terminateProcess(cmd.Process, done, 0); err != nil {
		t.Fatalf("terminateProcess: %v", err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("process ignoring SIGTERM was not killed")
	}
}
