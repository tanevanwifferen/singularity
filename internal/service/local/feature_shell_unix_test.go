//go:build unix

package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A stop of the daemon kills a project command and its children (its whole
// process group), says so in the result, and starts no command after.
func TestShellGroupsStopKillsTheGroup(t *testing.T) {
	var shells shellGroups
	dir := t.TempDir()
	done := make(chan shellResult, 1)
	go func() {
		done <- shells.run(context.Background(), dir, `sleep 300 & echo $! > child; wait`, nil, time.Minute)
	}()
	var child int
	deadline := time.Now().Add(10 * time.Second)
	for child == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the command did not start its child")
		}
		if raw, err := os.ReadFile(filepath.Join(dir, "child")); err == nil {
			child, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		}
		time.Sleep(10 * time.Millisecond)
	}

	shells.stopAll()
	select {
	case res := <-done:
		if !res.Stopped || res.Exit != -1 {
			t.Errorf("result of a killed command = %+v", res)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the command still runs after the stop")
	}
	// The child of sh is in its group, so it is gone too (init reaps it).
	for deadline = time.Now().Add(5 * time.Second); ; {
		if err := syscall.Kill(child, 0); errors.Is(err, syscall.ESRCH) {
			break
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(child, syscall.SIGKILL)
			t.Fatalf("the child %d of the command lives on after the stop", child)
		}
		time.Sleep(10 * time.Millisecond)
	}

	res := shells.run(context.Background(), dir, `touch started`, nil, time.Minute)
	if !res.Stopped {
		t.Errorf("a command ran while the daemon stops: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
		t.Error("a command started while the daemon stops")
	}
	if len(shells.live) != 0 {
		t.Errorf("commands are still recorded: %d", len(shells.live))
	}
}
