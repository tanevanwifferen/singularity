package engine

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runTurns runs the driver over prompts that are all on stdin already.
func runTurns(t *testing.T, d *herdrDriver, wantCode int, prompts ...string) {
	t.Helper()
	if code := d.run(taskLines(prompts...)); code != wantCode {
		t.Fatalf("run() = %d, want %d", code, wantCode)
	}
}

func TestHerdrDriverPromptAndOutputBeforeState(t *testing.T) {
	f := newHCFake(t)
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	// As captured: hc says done while the reply is not in the file yet, and
	// a thinking record with end_turn precedes the text.
	f.hook("terminal.send", 1, writes(t, d, userRecord, bookRecord, thinkingRecord)+
		later("0.2", writes(t, d, assistantText("the answer"))))

	runTurns(t, d, 0, "hello\nworld")

	send := f.calls("terminal.send")
	if len(send) != 1 {
		t.Fatalf("send calls = %+v", send)
	}
	p := send[0].Params
	if p["terminal"] != "t1k" || p["text"] != "hello\nworld" || p["wait"] != true || p["force"] != nil {
		t.Errorf("send params = %v", p)
	}
	if timeout, _ := p["timeout"].(float64); timeout <= 0 || timeout > 1 {
		t.Errorf("send timeout = %v, want one check-in (1s)", p["timeout"])
	}

	names, payloads := markers(t, out.String())
	want := []string{herdrMarkerInit, herdrMarkerJSONL, herdrMarkerJSONL, herdrMarkerJSONL, herdrMarkerState}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("markers = %v, want %v (all output before the result)\n%q", names, want, payloads)
	}
	if !strings.Contains(payloads[3], "the answer") {
		t.Errorf("last record = %q, want the late reply", payloads[3])
	}
	if strings.Contains(strings.Join(payloads, ""), "bookkeeping") {
		t.Error("a bookkeeping record was forwarded")
	}
	if s := oneState(t, out.String()); !s.OK || s.Status != "done" {
		t.Errorf("state = %+v", s)
	}
}

func TestHerdrDriverStreamsWhileTurnRuns(t *testing.T) {
	f := newHCFake(t)
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	release := f.dir + "/release"
	f.hook("terminal.send", 1, writes(t, d, userRecord, toolRecord)+
		"while [ ! -f '"+release+"' ]; do sleep 0.02; done\n"+writes(t, d, assistantText("done now")))

	done := make(chan int, 1)
	go func() { done <- d.run(taskLines("go")) }()
	// hc has not answered yet, so only the live tail can have sent these.
	waitUntil(t, "records during the turn", func() bool {
		return len(payloadsOf(t, out.String(), herdrMarkerJSONL)) == 2
	})
	if len(states(t, out.String())) != 0 {
		t.Fatal("a result arrived while the turn was running")
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	<-done
	if got := payloadsOf(t, out.String(), herdrMarkerJSONL); len(got) != 3 {
		t.Errorf("records = %q, want 3", got)
	}
}

func TestHerdrDriverWaitsThroughCheckIns(t *testing.T) {
	f := newHCFake(t)
	f.reply("terminal.send", 0, "send.wait_checkin")
	f.reply("terminal.wait", 2, "wait.timeout_checkin")
	f.replyRaw("terminal.wait", 3, "") // a core that died mid-wait says nothing
	var out syncBuffer
	d := newTestDriver(t, f, &out)

	runTurns(t, d, 0, "long job")

	if s := oneState(t, out.String()); !s.OK {
		t.Errorf("state = %+v: a check-in is not a failure", s)
	}
	// One at startup, then check-in, lost reply, done.
	if n := len(f.calls("terminal.wait")); n != 4 {
		t.Errorf("terminal.wait called %d times, want 4", n)
	}
	if n := len(f.calls("terminal.send")); n != 1 {
		t.Errorf("sent %d times: a prompt is never resent", n)
	}
}

func TestHerdrDriverSendsBigPromptWhole(t *testing.T) {
	f := newHCFake(t)
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	// Over Linux's 128KiB limit for one argv entry.
	big := strings.Repeat("abcdefghij", 20000)
	runTurns(t, d, 0, big)
	send := f.calls("terminal.send")
	if len(send) != 1 || send[0].Params["text"] != big {
		t.Fatalf("the prompt did not arrive whole in one send (%d calls)", len(send))
	}
}

func TestHerdrDriverReportsMissingTranscript(t *testing.T) {
	f := newHCFake(t)
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	runTurns(t, d, 0, "hello")
	errs := payloadsOf(t, out.String(), herdrMarkerErr)
	if len(errs) != 1 || !strings.Contains(errs[0], "hc read t1k --lines 200") {
		t.Errorf("errors = %q, want one naming the command that shows the screen", errs)
	}
	if s := oneState(t, out.String()); !s.OK {
		t.Errorf("state = %+v", s)
	}
}

func TestHerdrDriverTurnOutcomes(t *testing.T) {
	waitIn := func(t *testing.T, name string, change map[string]any) string {
		wait := fixtureResult(t, name)
		for k, v := range change {
			wait[k] = v
		}
		return fixtureWith(t, "send.wait_done", map[string]any{"wait": wait})
	}
	for _, tc := range []struct {
		name    string
		arrange func(f *hcFake)
		ok      bool
		code    int
		want    []string
	}{
		{"idle", func(f *hcFake) {
			f.replyRaw("terminal.send", 0, waitIn(f.t, "wait.done", map[string]any{"status": "idle"}))
		}, true, 0, nil},
		{"blocked turn", func(f *hcFake) {
			f.replyRaw("terminal.send", 0, waitIn(f.t, "wait.done", map[string]any{"status": "blocked"}))
			f.reply("terminal.get", 2, "get.blocked_trust")
		}, false, 0, []string{"blocked (permission: trust this folder)", "hc attach t1k"}},
		{"send refused as blocked", func(f *hcFake) {
			f.reply("terminal.send", 0, "error.send_blocked")
			f.reply("terminal.get", 2, "get.blocked_trust")
		}, false, 0, []string{"blocked", "hc attach t1k"}},
		{"claude error", func(f *hcFake) {
			f.replyRaw("terminal.send", 0, waitIn(f.t, "wait.done", map[string]any{"status": "error"}))
		}, false, 0, []string{"reports an error"}},
		{"unknown status", func(f *hcFake) {
			f.replyRaw("terminal.send", 0, waitIn(f.t, "wait.done", map[string]any{"status": "pondering"}))
		}, false, 0, []string{"pondering"}},
		{"claude exits", func(f *hcFake) {
			f.replyRaw("terminal.send", 0, waitIn(f.t, "wait.exit", nil))
		}, false, 1, []string{"ended during the turn", "last screen", "hello-fixture"}},
		{"terminal removed during a check-in", func(f *hcFake) {
			f.reply("terminal.send", 0, "send.wait_checkin")
			f.reply("terminal.wait", 2, "error.not_found")
		}, false, 1, []string{"ended during the turn", "not_found"}},
		{"never started", func(f *hcFake) {
			f.reply("terminal.send", 0, "send.not_started")
			f.replyRaw("terminal.get", 0, fixtureWith(f.t, "get.done", map[string]any{"turn": 3}))
		}, false, 0, []string{"did not start working", "hc read t1k"}},
		{"over before hc saw it start", func(f *hcFake) {
			f.reply("terminal.send", 0, "send.not_started")
			f.replyRaw("terminal.get", 0, fixtureWith(f.t, "get.done", map[string]any{"turn": 4}))
		}, true, 0, nil},
		{"started late", func(f *hcFake) {
			f.reply("terminal.send", 0, "send.not_started")
			f.reply("terminal.get", 2, "get.working")
		}, true, 0, nil},
		{"send gets no reply", func(f *hcFake) {
			f.replyRaw("terminal.send", 0, "")
		}, false, 0, []string{"may or may not have arrived"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHCFake(t)
			tc.arrange(f)
			var out syncBuffer
			d := newTestDriver(t, f, &out)
			runTurns(t, d, tc.code, "go")
			s := oneState(t, out.String())
			if s.OK != tc.ok {
				t.Fatalf("state = %+v, want ok=%v", s, tc.ok)
			}
			for _, want := range tc.want {
				if !strings.Contains(s.Error, want) {
					t.Errorf("error %q lacks %q", s.Error, want)
				}
			}
			if n := len(f.calls("terminal.send")); n != 1 {
				t.Errorf("sent %d times, want 1", n)
			}
			f.assertDestroyed("t1k")
		})
	}
}

func TestHerdrDriverInterruptsTurnPastItsLimit(t *testing.T) {
	f := newHCFake(t)
	f.hook("terminal.send", 1, "sleep 0.4")
	f.reply("terminal.send", 0, "send.wait_checkin")
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	d.timing.turn = 300 * time.Millisecond

	runTurns(t, d, 0, "too long")

	s := oneState(t, out.String())
	if s.OK || !strings.Contains(s.Error, "turn exceeded 300ms; interrupted (outcome: stopped)") {
		t.Errorf("state = %+v", s)
	}
	if n := len(f.calls("terminal.interrupt")); n != 1 {
		t.Errorf("interrupt called %d times, want 1", n)
	}
}

// The engine drops a line over maxEventBytes.
func TestHerdrDriverReportsOversizedRecord(t *testing.T) {
	f := newHCFake(t)
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	big := filepath.Join(f.dir, "big")
	f.write("big", assistantText(strings.Repeat("x", herdrMaxRecordBytes))+"\n", 0o600)
	f.hook("terminal.send", 1, "cat '"+big+"' >> '"+transcriptPath(t, d)+"'\n"+writes(t, d, assistantText("short")))
	runTurns(t, d, 0, "go")

	if got := payloadsOf(t, out.String(), herdrMarkerJSONL); len(got) != 1 || !strings.Contains(got[0], "short") {
		t.Errorf("forwarded %d records", len(got))
	}
	if errs := payloadsOf(t, out.String(), herdrMarkerErr); len(errs) != 1 || !strings.Contains(errs[0], "skipped an oversized event of") {
		t.Errorf("errors = %q", errs)
	}
}

// A check-in that comes back at once must not become a loop of `hc connect`
// processes.
func TestHerdrDriverPacesEarlyCheckIns(t *testing.T) {
	f := newHCFake(t)
	f.reply("terminal.send", 0, "send.wait_checkin")
	f.reply("terminal.wait", 0, "wait.timeout_checkin")
	f.reply("terminal.wait", 1, "wait.done") // startup
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	d.timing.pause = 200 * time.Millisecond
	d.timing.turn = 700 * time.Millisecond

	runTurns(t, d, 0, "go")

	if s := oneState(t, out.String()); s.OK {
		t.Errorf("state = %+v, want the turn limit", s)
	}
	// Startup, then at most one per pause within the limit.
	if n := len(f.calls("terminal.wait")); n < 2 || n > 5 {
		t.Errorf("terminal.wait called %d times, want 2..5", n)
	}
}

// claude working again after "done" (a person typing in the terminal) stays
// under the same limit.
func TestHerdrDriverKeepsOneLimitPerResult(t *testing.T) {
	f := newHCFake(t)
	f.reply("terminal.get", 0, "get.working")
	f.reply("terminal.get", 1, "get.idle") // startup
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	d.timing.turn = 1500 * time.Millisecond

	done := make(chan int, 1)
	go func() { done <- d.run(taskLines("go")) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		d.cleanup()
		t.Fatal("the result never came: each new wait got a new limit")
	}
	if s := oneState(t, out.String()); s.OK || !strings.Contains(s.Error, "turn exceeded 1.5s; interrupted") {
		t.Errorf("state = %+v", s)
	}
}

// session is a driver fed one prompt at a time through a pipe.
type session struct {
	t     *testing.T
	stdin *io.PipeWriter
	done  chan int
}

func startSession(t *testing.T, d *herdrDriver) *session {
	t.Helper()
	pr, pw := io.Pipe()
	s := &session{t: t, stdin: pw, done: make(chan int, 1)}
	go func() { s.done <- d.run(pr) }()
	return s
}

func (s *session) send(text string) {
	s.t.Helper()
	if _, err := s.stdin.Write(herdrTaskLine(text)); err != nil {
		s.t.Fatal(err)
	}
}

func (s *session) end() {
	s.t.Helper()
	_ = s.stdin.Close()
	select {
	case code := <-s.done:
		if code != 0 {
			s.t.Errorf("run() = %d, want 0", code)
		}
	case <-time.After(20 * time.Second):
		s.t.Fatal("driver did not exit after stdin EOF")
	}
}

func TestHerdrDriverFollowUpIsANewTurn(t *testing.T) {
	f := newHCFake(t)
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	s := startSession(t, d)
	s.send("first")
	waitUntil(t, "the first result", func() bool { return len(states(t, out.String())) == 1 })
	s.send("second")
	waitUntil(t, "the second result", func() bool { return len(states(t, out.String())) == 2 })
	s.end()

	sends := f.calls("terminal.send")
	if len(sends) != 2 || sends[1].Params["text"] != "second" || sends[1].Params["wait"] != true || sends[1].Params["if"] != nil {
		t.Errorf("sends = %+v", sends)
	}
}

// steerSession starts a turn that runs until the returned release is called.
func steerSession(t *testing.T, f *hcFake, d *herdrDriver) (*session, func()) {
	t.Helper()
	release := f.dir + "/release"
	f.hook("terminal.send", 1, "while [ ! -f '"+release+"' ]; do sleep 0.02; done")
	s := startSession(t, d)
	s.send("first")
	waitUntil(t, "the turn to be in flight", func() bool { return len(f.calls("terminal.send")) == 1 })
	return s, func() {
		if err := os.WriteFile(release, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHerdrDriverSteersRunningTurn(t *testing.T) {
	f := newHCFake(t)
	f.reply("steer", 0, "send.steer_working")
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	s, release := steerSession(t, f, d)

	s.send("also this")
	waitUntil(t, "the follow-up while the turn runs", func() bool { return len(f.calls("terminal.send")) == 2 })
	release()
	s.end()

	steer := f.calls("terminal.send")[1].Params
	if steer["text"] != "also this" || steer["if"] != "working" || steer["wait"] != nil || steer["force"] != nil {
		t.Errorf("steer params = %v", steer)
	}
	if got := oneState(t, out.String()); !got.OK {
		t.Errorf("state = %+v", got)
	}
	if n := len(f.calls("terminal.send")); n != 2 {
		t.Errorf("sent %d times, want 2", n)
	}
}

func TestHerdrDriverRefusedFollowUpRunsUnderSameResult(t *testing.T) {
	f := newHCFake(t)
	f.reply("steer", 0, "error.send_status_mismatch") // nothing was typed
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	s, release := steerSession(t, f, d)

	s.send("second")
	s.send("third")
	// Refused while the turn runs: retried, in order.
	waitUntil(t, "two refused tries", func() bool { return len(f.calls("terminal.send")) >= 3 })
	for _, c := range f.calls("terminal.send")[1:] {
		if c.Params["text"] != "second" {
			t.Errorf("%q was tried ahead of the refused one", c.Params["text"])
		}
	}
	release()
	s.end()

	var run []string
	for _, c := range f.calls("terminal.send") {
		if c.Params["wait"] == true {
			run = append(run, c.Params["text"].(string))
		}
	}
	if strings.Join(run, ",") != "first,second,third" {
		t.Errorf("prompts run as turns = %v", run)
	}
	if got := oneState(t, out.String()); !got.OK {
		t.Errorf("state = %+v", got)
	}
}

// After a failed turn no follow-up may run: a success would complete the
// failed agent in the engine and merge its worktree.
func TestHerdrDriverFailedTurnRunsNoFollowUp(t *testing.T) {
	f := newHCFake(t)
	f.reply("steer", 0, "error.send_status_mismatch") // stays queued
	wait := fixtureResult(t, "wait.done")
	wait["status"] = "error"
	f.replyRaw("terminal.send", 1, fixtureWith(t, "send.wait_done", map[string]any{"wait": wait}))
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	s, release := steerSession(t, f, d)
	s.send("second")
	s.send("third")
	waitUntil(t, "a refused try", func() bool { return len(f.calls("terminal.send")) >= 2 })
	release()
	waitUntil(t, "the result", func() bool { return len(states(t, out.String())) == 1 })

	errs := strings.Join(payloadsOf(t, out.String(), herdrMarkerErr), "\n")
	for _, want := range []string{`not delivered, because the turn failed: "second"`, `"third"`} {
		if !strings.Contains(errs, want) {
			t.Errorf("errors %q lack %q", errs, want)
		}
	}
	if got := oneState(t, out.String()); got.OK {
		t.Errorf("state = %+v, want the failure", got)
	}

	// One that arrives after the result gets a failure, never a success.
	s.send("too late")
	waitUntil(t, "its result", func() bool { return len(states(t, out.String())) == 2 })
	s.end()
	if got := states(t, out.String())[1]; got.OK || !strings.Contains(got.Error, `"too late"`) {
		t.Errorf("late result = %+v", got)
	}
	for _, c := range f.calls("terminal.send") {
		if c.Params["wait"] == true && c.Params["text"] != "first" {
			t.Errorf("%q ran as a turn after the failure", c.Params["text"])
		}
	}
}

func TestHerdrDriverWaitsForFollowUpClaudeQueued(t *testing.T) {
	f := newHCFake(t)
	f.reply("steer", 0, "send.steer_working")
	// Looks: startup, then claude is working again after "done".
	f.reply("terminal.get", 2, "get.working")
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	s, release := steerSession(t, f, d)
	s.send("late one")
	waitUntil(t, "the follow-up", func() bool { return len(f.calls("terminal.send")) == 2 })
	release()
	s.end()

	if got := oneState(t, out.String()); !got.OK {
		t.Errorf("state = %+v", got)
	}
	// One at startup and one for the queued follow-up's turn.
	if n := len(f.calls("terminal.wait")); n != 2 {
		t.Errorf("terminal.wait called %d times, want 2", n)
	}
}

func TestHerdrDriverDoesNotResendAmbiguousFollowUp(t *testing.T) {
	f := newHCFake(t)
	f.replyRaw("steer", 0, "")
	var out syncBuffer
	d := newTestDriver(t, f, &out)
	s, release := steerSession(t, f, d)
	s.send("maybe")
	waitUntil(t, "the error", func() bool { return len(payloadsOf(t, out.String(), herdrMarkerErr)) > 0 })
	release()
	s.end()
	if n := len(f.calls("terminal.send")); n != 2 {
		t.Errorf("sent %d times, want 2", n)
	}
	if errs := payloadsOf(t, out.String(), herdrMarkerErr); !strings.Contains(errs[0], "may not have reached claude") {
		t.Errorf("errors = %q", errs)
	}
}
