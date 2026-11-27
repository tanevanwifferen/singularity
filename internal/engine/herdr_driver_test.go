package engine

// The driver's start, its ways out, and what it cleans up. Turns are in
// herdr_turn_test.go.

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestHerdrDriverStart(t *testing.T) {
	f := newHCFake(t)
	t.Setenv("HC_TERMINAL_ID", "t99")
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("CLAUDE_CONFIG_DIR", "/tmp/claude-config")
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	d.labels = map[string]string{herdrLabelAgent: "agent-7", "singl-test": "abc"}

	if code := d.run(strings.NewReader("")); code != 0 {
		t.Fatalf("run() = %d, want 0\n%s", code, out.String())
	}
	if got := payloadsOf(t, out.String(), herdrMarkerInit); len(got) != 1 || got[0] != "t1k" {
		t.Errorf("init payloads = %q, want the terminal address t1k", got)
	}

	runs := f.calls("terminal.run")
	if len(runs) != 1 {
		t.Fatalf("terminal.run called %d times", len(runs))
	}
	p := runs[0].Params
	// Absolute: an hc terminal does not get the daemon's PATH lookup.
	wantArgv := []any{f.claude, "--session-id", "singltest-session"}
	if !reflect.DeepEqual(p["argv"], wantArgv) {
		t.Errorf("argv = %v, want %v", p["argv"], wantArgv)
	}
	cwd, _ := os.Getwd()
	host, _ := os.Hostname()
	if p["name"] != "singltest" || p["cwd"] != cwd || p["no_parent"] != true || p["no_notify"] != true {
		t.Errorf("run params = %v", p)
	}
	if _, set := p["on"]; set {
		t.Errorf("on = %v, want it left out", p["on"])
	}
	labels := p["labels"].(map[string]any)
	for k, want := range map[string]string{
		"singl": "1", "singl.agent": "agent-7", "singl.host": host, "singl.workdir": cwd,
		"singl.driver": strconv.Itoa(os.Getpid()), "singl-test": "abc",
	} {
		if labels[k] != want {
			t.Errorf("label %s = %v, want %q", k, labels[k], want)
		}
	}
	if where, _ := labels["where"].(string); !strings.HasPrefix(where, "singl agent-7 · ") {
		t.Errorf("where = %q, want a readable `hc ls` column", where)
	}
	env := p["env"].(map[string]any)
	for _, k := range herdrChildEnvVars {
		if v, set := env[k]; !set || v != "" {
			t.Errorf("env[%s] = %v (set %v), want blanked", k, v, set)
		}
	}
	if env["CLAUDE_NO_ANALYTICS"] != "true" || env["CLAUDE_CONFIG_DIR"] != "/tmp/claude-config" || env["PATH"] != os.Getenv("PATH") {
		t.Errorf("env = %v", env)
	}

	// hc starts its core from the first caller's environment.
	connectEnv, err := os.ReadFile(f.dir + "/env")
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range strings.Split(string(connectEnv), "\n") {
		if strings.HasPrefix(kv, "HC_TERMINAL_ID=") || strings.HasPrefix(kv, "CLAUDECODE=") {
			t.Errorf("hc connect inherited %q", kv)
		}
	}
	f.assertDestroyed("t1k")
}

// pressed lists the keys sent to the terminal, in order.
func pressed(f *hcFake) string {
	var keys []string
	for _, c := range f.calls("terminal.keys") {
		for _, k := range c.Params["keys"].([]any) {
			keys = append(keys, k.(string))
		}
	}
	return strings.Join(keys, " ")
}

func TestHerdrDriverAnswersTrustDialog(t *testing.T) {
	f := newHCFake(t)
	// As on the real claude: the first "down" is dropped, so the screen
	// still shows "No, exit" selected on the second look. After "enter" the
	// status is gone for a moment, and then claude is idle.
	for n := 1; n <= 3; n++ {
		f.reply("terminal.get", n, "get.blocked_trust")
	}
	f.reply("terminal.read", 1, "read.trust_no")
	f.reply("terminal.read", 2, "read.trust_no")
	f.reply("terminal.read", 3, "read.trust_yes")
	f.reply("terminal.get", 4, "get.plain_live")
	f.reply("terminal.wait", 1, "wait.startup_blocked")
	f.reply("terminal.wait", 5, "wait.startup_idle")
	var out syncBuffer
	d := newTestDriver(t, f, &out)

	if code := d.run(strings.NewReader("")); code != 0 {
		t.Fatalf("run() = %d, want 0\n%s", code, out.String())
	}
	if got := pressed(f); got != "down down enter" {
		t.Errorf("keys = %q, want enter only once \"Yes\" is selected", got)
	}
}

// With "No, exit" selected, enter would end claude.
func TestHerdrDriverNeverConfirmsNo(t *testing.T) {
	f := newHCFake(t)
	f.reply("terminal.get", 0, "get.blocked_trust")
	f.reply("terminal.read", 0, "read.trust_no")
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	d.timing.start = 500 * time.Millisecond
	err := d.start()
	d.cleanup()
	if err == nil || !strings.Contains(err.Error(), "permission: trust this folder") || !strings.Contains(err.Error(), "No, exit") {
		t.Fatalf("start() = %v, want a blocked error showing the screen", err)
	}
	if got := pressed(f); !strings.HasPrefix(got, "down") || strings.Contains(got, "enter") {
		t.Errorf("keys = %q", got)
	}
}

func TestHerdrDriverStartFailures(t *testing.T) {
	for _, tc := range []struct {
		name    string
		arrange func(f *hcFake)
		want    []string
		created bool
	}{
		{"blocked on something else", func(f *hcFake) {
			f.replyRaw("terminal.get", 0, fixtureWith(f.t, "get.blocked_trust", map[string]any{
				"status": map[string]any{"state": "blocked", "kind": "auth", "msg": "log in"}}))
		}, []string{"blocked at startup", "auth: log in"}, true},
		{"claude exits", func(f *hcFake) {
			f.reply("terminal.get", 0, "get.exited")
		}, []string{"exited during startup", "exit code 3", "hello-fixture"}, true},
		{"claude never reports", func(f *hcFake) {
			f.reply("terminal.get", 0, "get.plain_live")
		}, []string{"was not ready within"}, true},
		{"program cannot start", func(f *hcFake) {
			f.reply("terminal.run", 0, "error.spawn_failed")
		}, []string{"spawn_failed"}, false},
		{"server down", func(f *hcFake) { f.down() },
			[]string{"not reachable", "cannot start core", "server start`"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHCFake(t)
			tc.arrange(f)
			var out syncBuffer
			d := newTestDriver(t, f, &out)
			d.timing.start = 800 * time.Millisecond

			err := d.start()
			if err == nil {
				t.Fatal("start() = nil, want an error")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q lacks %q", err, want)
				}
			}
			d.cleanup()
			if tc.created {
				f.assertDestroyed("t1k")
			} else if n := len(f.calls("terminal.kill")); n != 0 {
				t.Errorf("killed %d terminals although none was created", n)
			}
		})
	}
}

func TestHerdrDriverRunExitsNonZeroAndCleansUpWhenStartFails(t *testing.T) {
	f := newHCFake(t)
	f.reply("terminal.get", 0, "get.exited")
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	if code := d.run(strings.NewReader("")); code != 1 {
		t.Fatalf("run() = %d, want 1", code)
	}
	f.assertDestroyed("t1k")
}

func TestHerdrDriverRetriesWithoutNameWhenTaken(t *testing.T) {
	f := newHCFake(t)
	f.reply("terminal.run", 1, "error.name_taken")
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	if code := d.run(strings.NewReader("")); code != 0 {
		t.Fatalf("run() = %d, want 0", code)
	}
	runs := f.calls("terminal.run")
	if len(runs) != 2 || runs[1].Params["name"] != nil {
		t.Errorf("run calls = %+v, want a second one without a name", runs)
	}
}

func TestHerdrDriverReapsOrphansAtStart(t *testing.T) {
	f := newHCFake(t)
	f.replyRaw("terminal.list", 0, reapList(t, testHost(t)))
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	if code := d.run(strings.NewReader("")); code != 0 {
		t.Fatalf("run() = %d, want 0", code)
	}
	f.assertDestroyed("t-orphan")
}

func TestHerdrDriverExitsWhenTerminalGoesAway(t *testing.T) {
	for name, arrange := range map[string]func(f *hcFake){
		"removed": func(f *hcFake) {
			f.reply("terminal.get", 0, "error.not_found")
			f.reply("terminal.get", 1, "get.idle")
			f.reply("terminal.kill", 0, "error.not_found")
		},
		"finished": func(f *hcFake) {
			f.reply("terminal.get", 0, "get.exited")
			f.reply("terminal.get", 1, "get.idle")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newHCFake(t)
			arrange(f)
			var out syncBuffer
			d := newTestDriver(t, f, &out)
			d.timing.watch = 20 * time.Millisecond

			// relay blocks on this pipe for ever: the liveness check, not
			// stdin EOF, must end the driver.
			pr, pw := io.Pipe()
			t.Cleanup(func() { _ = pw.Close() })
			done := make(chan int, 1)
			go func() { done <- d.run(pr) }()

			select {
			case code := <-done:
				if code == 0 {
					t.Error("run() = 0, want non-zero")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("driver did not notice that its terminal is gone")
			}
			if errs := payloadsOf(t, out.String(), herdrMarkerErr); len(errs) != 1 || !strings.Contains(errs[0], "is gone") {
				t.Errorf("errors = %q", errs)
			}
			if len(f.calls("terminal.kill")) == 0 {
				t.Error("no cleanup")
			}
		})
	}
}

func TestHerdrDriverToleratesTransientLivenessErrors(t *testing.T) {
	f := newHCFake(t)
	f.replyRaw("terminal.get", 0, "not json")
	f.reply("terminal.get", 1, "get.idle")
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	d.timing.watch = 10 * time.Millisecond
	pr, pw := io.Pipe()
	done := make(chan int, 1)
	go func() { done <- d.run(pr) }()
	waitUntil(t, "several liveness checks", func() bool { return len(f.calls("terminal.get")) >= 4 })
	_ = pw.Close()
	if code := <-done; code != 0 {
		t.Fatalf("run() = %d, want 0", code)
	}
}

// A terminal.run without a reply may have created the terminal: cleanup finds
// it by this driver's pid, and touches no other.
func TestHerdrDriverRemovesTerminalWhenRunGetsNoReply(t *testing.T) {
	f := newHCFake(t)
	f.replyRaw("terminal.run", 0, "")
	f.replyRaw("terminal.list", 2, ownList(t))
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	if code := d.run(strings.NewReader("")); code != 1 {
		t.Fatalf("run() = %d, want 1", code)
	}
	f.assertDestroyed("t-mine")
	assertOnlyTouched(t, f, "t-mine")
}

// A SIGTERM during a hanging terminal.run must leave time to clean up before
// the SIGKILL.
func TestHerdrDriverCleanupDuringCreate(t *testing.T) {
	if herdrCreateGrace+herdrCleanupTimeout >= herdrTerminationGrace {
		t.Fatal("cleanup can take longer than the termination grace")
	}
	f := newHCFake(t)
	f.hook("terminal.run", 1, "exec sleep 60")
	f.replyRaw("terminal.list", 2, ownList(t))
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	done := make(chan int, 1)
	go func() { done <- d.run(strings.NewReader("")) }()
	waitUntil(t, "terminal.run", func() bool { return len(f.calls("terminal.run")) > 0 })

	start := time.Now()
	d.cleanup()
	if took := time.Since(start); took >= herdrTerminationGrace {
		t.Errorf("cleanup took %s, longer than the grace period", took)
	}
	<-done
	f.assertDestroyed("t-mine")
}

// ownList holds this process's terminal beside another live driver's.
func ownList(t *testing.T) string {
	t.Helper()
	labels := func(pid int) map[string]string {
		return map[string]string{"singl": "1", "singl.host": testHost(t), "singl.driver": strconv.Itoa(pid)}
	}
	out, err := json.Marshal(map[string]any{"id": 1, "jsonrpc": "2.0", "result": map[string]any{"terminals": []any{
		map[string]any{"address": "t-mine", "state": "live", "labels": labels(os.Getpid())},
		map[string]any{"address": "t-other", "state": "live", "labels": labels(liveDriverPID(t))},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func assertOnlyTouched(t *testing.T, f *hcFake, terminal string) {
	t.Helper()
	for _, c := range f.calls("") {
		if target, ok := c.Params["terminal"]; ok && target != terminal {
			t.Errorf("%s touched %v", c.Method, target)
		}
	}
}

// cleanup is what the SIGTERM handler runs, with a turn possibly in flight.
func TestHerdrDriverCleanupDuringTurn(t *testing.T) {
	f := newHCFake(t)
	f.hook("terminal.send", 1, "exec sleep 20")
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	pr, pw := io.Pipe()
	done := make(chan int, 1)
	go func() { done <- d.run(pr) }()
	if _, err := pw.Write(herdrTaskLine("long job")); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the prompt to be sent", func() bool { return len(f.calls("terminal.send")) > 0 })

	start := time.Now()
	d.cleanup()
	d.cleanup() // a second caller is harmless
	if took := time.Since(start); took > herdrTerminationGrace {
		t.Errorf("cleanup took %s, longer than the grace period", took)
	}
	_ = pw.Close()
	<-done
	f.assertDestroyed("t1k")
	if n := len(f.calls("terminal.kill")); n != 1 {
		t.Errorf("terminal.kill called %d times, want 1", n)
	}
	if got := states(t, out.String()); len(got) != 0 {
		t.Errorf("states = %+v, want none: a killed agent's turn is not news", got)
	}
}

func TestHerdrDestroy(t *testing.T) {
	for _, tc := range []struct {
		name    string
		arrange func(f *hcFake)
		wantRm  int
		wantErr bool
	}{
		{"kill then rm", func(*hcFake) {}, 1, false},
		{"already removed", func(f *hcFake) { f.reply("terminal.kill", 0, "error.not_found") }, 0, false},
		{"removed in between", func(f *hcFake) { f.reply("terminal.rm", 0, "error.not_found") }, 1, false},
		{"still live once", func(f *hcFake) { f.reply("terminal.rm", 1, "error.rm_live") }, 2, false},
		{"stays live", func(f *hcFake) { f.reply("terminal.rm", 0, "error.rm_live") }, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHCFake(t)
			tc.arrange(f)
			err := hcClient{bin: f.bin}.destroy(t.Context(), "t1k")
			if (err != nil) != tc.wantErr {
				t.Errorf("destroy = %v, want error: %v", err, tc.wantErr)
			}
			if n := len(f.calls("terminal.rm")); n != tc.wantRm {
				t.Errorf("terminal.rm called %d times, want %d", n, tc.wantRm)
			}
		})
	}
}

type brokenPipe struct{}

func (brokenPipe) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// A reader that died (a SIGKILLed one-shot caller) must not leave claude.
func TestHerdrDriverCleansUpWhenStdoutIsGone(t *testing.T) {
	f := newHCFake(t)
	d := newTestDriver(t, f, &syncBuffer{})
	d.out.Reset(brokenPipe{})
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pw.Close() })
	done := make(chan int, 1)
	go func() { done <- d.run(pr) }()
	select {
	case code := <-done:
		if code != 1 {
			t.Errorf("run() = %d, want 1", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("driver kept running with nobody reading")
	}
	f.assertDestroyed("t1k")
}

// TestHerdrDriverForgivesTurnLimitWhileBlocked: the time the agent waits on
// operator questions does not count against the turn limit, so a wait past
// it neither interrupts claude nor fails the turn.
func TestHerdrDriverForgivesTurnLimitWhileBlocked(t *testing.T) {
	f := newHCFake(t)
	f.hook("terminal.send", 1, "sleep 0.4")
	f.reply("terminal.send", 0, "send.wait_checkin")
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	d.timing.turn = 300 * time.Millisecond
	d.waits.set(true)

	if code := d.run(taskLines("ask me")); code != 0 {
		t.Fatalf("run() = %d\n%s", code, out.String())
	}
	if s := oneState(t, out.String()); !s.OK {
		t.Errorf("state = %+v, want the turn waited out", s)
	}
	if n := len(f.calls("terminal.interrupt")); n != 0 {
		t.Errorf("interrupt called %d times while blocked", n)
	}
}

// TestHerdrRelayTracksBlockedLines: the engine's B:1 / B:0 stdin lines run
// the driver's blocked clock without being mistaken for prompts.
func TestHerdrRelayTracksBlockedLines(t *testing.T) {
	f := newHCFake(t)
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	backend := NewHerdrBackend().(BlockAwareBackend)

	d.relay(strings.NewReader(string(backend.BlockedInput(true))))
	if _, waiting := d.waits.elapsed(); !waiting {
		t.Fatal("B:1 did not mark the driver blocked")
	}
	time.Sleep(20 * time.Millisecond)
	d.inbox = newHerdrInbox() // the first relay saw its stdin end
	d.relay(strings.NewReader(string(backend.BlockedInput(false))))
	waited, waiting := d.waits.elapsed()
	if waiting || waited < 20*time.Millisecond {
		t.Errorf("after B:0: waited %s, waiting %v", waited, waiting)
	}
	if again, _ := d.waits.elapsed(); again != waited {
		t.Errorf("the clock kept running after B:0: %s then %s", waited, again)
	}
	if n := len(f.calls("terminal.send")); n != 0 {
		t.Errorf("a blocked line was submitted as a prompt (%d sends)", n)
	}
}
