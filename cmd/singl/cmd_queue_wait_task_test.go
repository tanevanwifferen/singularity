package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// scriptedTaskDaemon answers /api/queue/get with one state per poll, the last
// one for good. Any other route fails the test: waiting for a task must not
// look at the queue.
func scriptedTaskDaemon(t *testing.T, states ...api.TaskState) (polls func() int) {
	t.Helper()
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/queue/get" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		if r.URL.Query().Get("task_id") != "t7" {
			_ = json.NewEncoder(w).Encode(api.APIResponse{Code: api.ErrCodeNotFound, Error: "task not found"})
			return
		}
		mu.Lock()
		state := states[min(n, len(states)-1)]
		n++
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(api.APIResponse{Success: true,
			Data: api.Task{ID: "t7", State: state, Question: "which one?", Error: "why it ended"}})
	}))
	t.Cleanup(srv.Close)
	t.Setenv("SINGULARITY_TOKEN", "test")
	old := globals
	t.Cleanup(func() { globals = old })
	globals.server, globals.json = srv.URL, true
	return func() int { mu.Lock(); defer mu.Unlock(); return n }
}

func queueWait(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	return capture(t, func() int { return cmdQueue(context.Background(), "wait", args) })
}

func TestQueueWaitForOneTask(t *testing.T) {
	for _, tc := range []struct {
		name    string
		states  []api.TaskState
		args    []string
		code    int
		outcome string
		polls   int
	}{
		{"done after polling", []api.TaskState{service.TaskBlocked, service.TaskRunning, service.TaskDone},
			[]string{"--interval", "1"}, 0, "done", 3},
		{"failed", []api.TaskState{service.TaskFailed}, nil, 1, "failed", 1},
		{"cancelled", []api.TaskState{service.TaskCancelled}, nil, 1, "failed", 1},
		{"skipped", []api.TaskState{service.TaskSkipped}, nil, 1, "failed", 1},
		{"question", []api.TaskState{service.TaskWaitingHuman}, nil, 1, "waiting_human", 1},
		{"timeout", []api.TaskState{service.TaskRunning}, []string{"--timeout", "1", "--interval", "30"}, 1, "timeout", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			polls := scriptedTaskDaemon(t, tc.states...)
			code, out, errOut := queueWait(t, append([]string{"--id", "t7"}, tc.args...)...)
			if code != tc.code {
				t.Errorf("exit %d, want %d (%s)", code, tc.code, errOut)
			}
			var got struct {
				TaskID   string   `json:"task_id"`
				Outcome  string   `json:"outcome"`
				TimedOut bool     `json:"timed_out"`
				Task     api.Task `json:"task"`
			}
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatalf("not JSON: %v\n%s", err, out)
			}
			if got.TaskID != "t7" || got.Outcome != tc.outcome || got.TimedOut != (tc.outcome == "timeout") ||
				got.Task.State != tc.states[len(tc.states)-1] {
				t.Errorf("report = %+v", got)
			}
			if polls() != tc.polls {
				t.Errorf("polled %d times, want %d", polls(), tc.polls)
			}
		})
	}
}

func TestQueueWaitForOneTaskUsageAndErrors(t *testing.T) {
	polls := scriptedTaskDaemon(t, service.TaskDone)
	for _, args := range [][]string{
		{"--id", ""}, // an unset $TASK must not wait for every queue
		{"--id", "t7", "--queue", "q"},
		{"--id", "t7", "--interval", "0"},
	} {
		if code, _, errOut := queueWait(t, args...); code != 2 {
			t.Errorf("%q: exit %d, want 2 (%s)", args, code, errOut)
		}
	}
	if polls() != 0 {
		t.Errorf("a usage error polled %d times", polls())
	}
	if code, _, errOut := queueWait(t, "--id", "nope"); code != 1 || !strings.Contains(errOut, "task not found") {
		t.Errorf("unknown task: exit %d, %s", code, errOut)
	}
	globals.json = false
	if code, out, errOut := queueWait(t, "--id", "t7"); code != 0 || !strings.Contains(out, "t7") {
		t.Errorf("text report: exit %d, %q %q", code, out, errOut)
	}
}

func TestQueueWaitByTaskIsDocumented(t *testing.T) {
	for name, text := range map[string]string{
		"primer":                  primeGuide,
		"singl help queue":        nounUsage["queue"],
		"singl queue wait --help": queueWaitUsage,
	} {
		if !strings.Contains(text, "--id <task") || !strings.Contains(text, "wait") {
			t.Errorf("%s does not document queue wait --id", name)
		}
	}
	if !strings.Contains(primeGuide, "queue wait --id <task-id>") {
		t.Error("primer lacks queue wait --id")
	}
}

// `agents output` takes --tail; --last belongs to `agents get`. The command
// table listed both for the noun without saying which verb takes which.
func TestAgentsOutputTailAndLastAreToldApart(t *testing.T) {
	for _, want := range []string{"`--tail` (`output`)", "`--last` (`get` only)", "`output` has no `--last`"} {
		if !strings.Contains(primeGuide, want) {
			t.Errorf("primer lacks %q", want)
		}
	}
	if strings.Contains(primeGuide, "output --last") {
		t.Error("primer promises `output --last`")
	}
	for _, line := range strings.Split(nounUsage["agents"], "\n") {
		if strings.HasPrefix(line, "  output ") && (!strings.Contains(line, "--tail N") || strings.Contains(line, "--last")) {
			t.Errorf("agents help for output: %q", line)
		}
	}
	scriptedTaskDaemon(t, service.TaskDone)
	code, _, errOut := capture(t, func() int { return cmdAgents(context.Background(), "output", []string{"--last", "1"}) })
	if code != 2 || !strings.Contains(errOut, "-tail") {
		t.Errorf("output --last: exit %d, usage %q should name --tail", code, errOut)
	}
}
