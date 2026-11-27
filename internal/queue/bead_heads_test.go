package queue

import (
	"fmt"
	"testing"
)

// The starting commits recorded for a --bead task belong to the first
// dispatch that got an agent: a refused spawn forgets them, retries keep
// them.
func TestBeadHeads(t *testing.T) {
	runner := newFakeRunner(1)
	m := newTestManager(runner)
	record := func(hash string) func(Task) {
		return func(task Task) {
			if err := m.SetBeadHeads(task.ID, map[string]string{".": hash}); err != nil {
				t.Error(err)
			}
		}
	}
	tasks, err := m.Add([]TaskSpec{{Prompt: "p", WorkDir: t.TempDir(), BeadID: "t-1"}})
	if err != nil {
		t.Fatal(err)
	}
	id := tasks[0].ID
	heads := func() string {
		task, err := m.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		return task.BeadHeads["."]
	}

	runner.beforeStart = record("refused")
	runner.startErr = fmt.Errorf("%w: full", ErrNoCapacity)
	m.tick()
	if got := heads(); got != "" {
		t.Errorf("after a refused spawn: %q", got)
	}

	runner.beforeStart, runner.startErr = record("first"), nil
	m.tick()
	if got := heads(); got != "first" {
		t.Fatalf("after the first spawn: %q", got)
	}
	if err := m.Cancel(id); err != nil {
		t.Fatal(err)
	}
	if err := m.Retry(id); err != nil {
		t.Fatal(err)
	}
	runner.beforeStart = record("retry")
	m.tick()
	if got := heads(); got != "first" {
		t.Errorf("after a retry: %q", got)
	}

	if err := m.SetBeadHeads("t999", map[string]string{".": "x"}); err == nil {
		t.Error("an unknown task must be an error")
	}
}
