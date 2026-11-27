package engine

import (
	"encoding/base64"
	"regexp"
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/config"
)

func newHerdrTestBackend(t *testing.T) *herdrBackend {
	t.Helper()
	SetModels(config.DefaultModelsConfig())
	t.Cleanup(func() { SetModels(nil) })
	return &herdrBackend{name: "singltest", sessionID: "0f0f0f0f-0f0f-4f0f-8f0f-0f0f0f0f0f0f"}
}

func TestHerdrArgsBuildsDriverInvocation(t *testing.T) {
	b := newHerdrTestBackend(t)
	args := b.Args("sonnet", "high", 0, []string{"Read", "Edit"})

	joined := strings.Join(args, " ")
	if args[0] != "herdr-driver" {
		t.Fatalf("Args()[0] = %q, want herdr-driver", args[0])
	}
	for _, want := range []string{
		"--name singltest",
		"--turn-timeout-ms 1800000",
		// Everything after `--` is claude's own flags. The session id goes
		// to the driver (which transcript to tail) and to claude (which
		// session to write it as).
		"--session-id 0f0f0f0f-0f0f-4f0f-8f0f-0f0f0f0f0f0f -- --permission-mode bypassPermissions --session-id 0f0f0f0f-0f0f-4f0f-8f0f-0f0f0f0f0f0f",
		"--model sonnet",
		"--effort high",
		"--allowedTools Read --allowedTools Edit",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("args missing %q\nfull args: %v", want, args)
		}
	}
	// No shell is involved on this path, so nothing is quoted.
	if strings.Contains(joined, "'") {
		t.Errorf("args contain shell quoting, which nothing on this path needs: %v", args)
	}
}

func TestHerdrArgsCarryLabelsAndTurnTimeout(t *testing.T) {
	b := newHerdrTestBackend(t).NewForAgent("agent-1757338800-4").(*herdrBackend)
	var labelled LabelledBackend = b
	labelled.SetLabels(map[string]string{"singl.workflow": "proj-x/feature/y"})
	b.SetTurnTimeout(90 * time.Second)
	b.SetTurnTimeout(0) // no timeout configured keeps what is set

	driver := strings.Join(b.Args("", "", 0, nil), " ")
	driver, _, _ = strings.Cut(driver, " -- ")
	for _, want := range []string{
		"--turn-timeout-ms 90000",
		"--label singl.agent=agent-1757338800-4 --label singl.workflow=proj-x/feature/y",
	} {
		if !strings.Contains(driver, want) {
			t.Errorf("driver args %q lack %q", driver, want)
		}
	}
}

// labelStub records the labels Engine.StartAgent hands over.
type labelStub struct {
	stubBackend
	got map[string]string
}

func (s *labelStub) SetLabels(labels map[string]string) { s.got = labels }

func TestStartAgentLabelsBackendWithWorkflow(t *testing.T) {
	e := New(2)
	t.Cleanup(e.Shutdown)
	stub := &labelStub{}
	if _, err := e.StartAgent(t.TempDir(), "task", AgentOptions{Backend: stub, WorkflowID: "wf-7"}); err != nil {
		t.Fatalf("StartAgent: %v", err)
	}
	if stub.got["singl.workflow"] != "wf-7" {
		t.Errorf("labels = %v", stub.got)
	}
}

func TestHerdrBinaryIsTheSingularityBinary(t *testing.T) {
	b := newHerdrTestBackend(t)
	// The driver is this binary re-invoked (see herdr_driver.go). Which path
	// resolves depends on how the test binary was built, so the assertion is
	// only that it names singularity rather than a shell.
	if got := b.Binary(); !strings.HasSuffix(got, "singularity") {
		t.Errorf("Binary() = %q, want the singularity binary", got)
	}
}

func TestHerdrArgsWarnsOnMaxTurns(t *testing.T) {
	b := newHerdrTestBackend(t)
	b.Args("", "", 5, nil)

	events, err := b.ParseEvent([]byte("__SINGL_INIT__"))
	if err != nil {
		t.Fatalf("ParseEvent: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2 (warning + init)", len(events))
	}
	if events[0].Kind != BackendError || !strings.Contains(events[0].Content, "max_turns") {
		t.Errorf("events[0] = %+v, want a max_turns warning", events[0])
	}
	if events[1].Kind != BackendSessionInit {
		t.Errorf("events[1] = %+v, want BackendSessionInit", events[1])
	}
}

func TestHerdrParseEventSessionInitOnce(t *testing.T) {
	b := newHerdrTestBackend(t)
	b.launchModel = "anthropic/claude-sonnet-5"

	events, err := b.ParseEvent(b64Line("__SINGL_INIT__", "t14"))
	if err != nil || len(events) != 1 || events[0].Kind != BackendSessionInit {
		t.Fatalf("first init: events=%+v err=%v", events, err)
	}
	if events[0].SessionID != b.sessionID || events[0].Model != "anthropic/claude-sonnet-5" || events[0].Terminal != "t14" {
		t.Errorf("init event = %+v, want SessionID=%s Model=anthropic/claude-sonnet-5 Terminal=t14", events[0], b.sessionID)
	}

	events, err = b.ParseEvent(b64Line("__SINGL_INIT__", "t14"))
	if err != nil {
		t.Fatalf("second init: %v", err)
	}
	if len(events) != 0 {
		t.Errorf("second __SINGL_INIT__ produced %+v, want no events (initOnce)", events)
	}
}

// TestHerdrNewForAgentIsolatesConcurrentAgents covers the reason
// PerAgentBackend exists: one instance is installed as the engine's default
// backend, so without a per-agent copy two concurrent agents would share a
// terminal name (which hc requires to be unique among live terminals) and
// share this instance's one-shot session-init guard.
func TestHerdrNewForAgentIsolatesConcurrentAgents(t *testing.T) {
	template := newHerdrTestBackend(t)

	first, ok := Backend(template).(PerAgentBackend)
	if !ok {
		t.Fatal("herdrBackend must implement PerAgentBackend or the shared engine default will collide")
	}
	a := first.NewForAgent("agent-1757338800-1").(*herdrBackend)
	b := first.NewForAgent("agent-1757338800-2").(*herdrBackend)

	if a.name == b.name {
		t.Errorf("both agents got the terminal name %q; hc rejects a duplicate live name", a.name)
	}
	if a.sessionID == "" || a.sessionID == b.sessionID || a.sessionID == template.sessionID {
		t.Errorf("session ids a=%q b=%q template=%q; each agent needs its own claude session", a.sessionID, b.sessionID, template.sessionID)
	}
	if template.name != "singltest" {
		t.Errorf("template name changed to %q; NewForAgent must not mutate the receiver", template.name)
	}

	// Each instance reports its own session init, which a shared initOnce
	// would have swallowed for the second agent.
	for _, backend := range []*herdrBackend{a, b} {
		events, err := backend.ParseEvent(b64Line("__SINGL_INIT__", "t14"))
		if err != nil {
			t.Fatalf("ParseEvent: %v", err)
		}
		if len(events) != 1 || events[0].Kind != BackendSessionInit || events[0].SessionID != backend.sessionID {
			t.Errorf("agent %q init events = %+v, want one BackendSessionInit naming its own session",
				backend.name, events)
		}
	}
}

func TestHerdrAgentNameIsValidForHC(t *testing.T) {
	// hc requires 1-32 of a-z, 0-9, - and _ for a terminal name.
	valid := regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
	cases := map[string]string{
		"agent-1757338800-3":   "singl-agent-1757338800-3",
		"Agent-With-CAPS":      "singl-agent-with-caps",
		"weird/id with spaces": "singl-weird-id-with-spaces",
		// Over the 32-char limit, so the tail (which holds the ID's unique
		// sequence number) is what survives.
		"agent-99999999999999999999999999999999": "s9999999999999999999999999999999",
	}
	for id, want := range cases {
		got := herdrAgentName(id)
		if got != want {
			t.Errorf("herdrAgentName(%q) = %q, want %q", id, got, want)
		}
		if !valid.MatchString(got) {
			t.Errorf("herdrAgentName(%q) = %q is not a valid hc name", id, got)
		}
	}
}

func b64Line(marker, payload string) []byte {
	return []byte(marker + base64.StdEncoding.EncodeToString([]byte(payload)))
}

func TestHerdrParseEventStateDone(t *testing.T) {
	b := newHerdrTestBackend(t)
	events, err := b.ParseEvent(b64Line("__SINGL_STATE__", `{"ok":true,"status":"done"}`))
	if err != nil {
		t.Fatalf("ParseEvent: %v", err)
	}
	if len(events) != 1 || events[0].Kind != BackendResult || events[0].IsResultError || events[0].Subtype != "success" {
		t.Fatalf("events = %+v, want one successful BackendResult", events)
	}
}

func TestHerdrParseEventStateBlockedAndError(t *testing.T) {
	b := newHerdrTestBackend(t)
	for payload, want := range map[string]string{
		`{"ok":false,"status":"blocked","error":"claude is blocked (permission: x)"}`: "blocked (permission: x)",
		`{"ok":false,"status":"error"}`:                                               `"error"`,
		`{}`:                                                                          "failed",
		`not json`:                                                                    "unparseable",
	} {
		events, err := b.ParseEvent(b64Line("__SINGL_STATE__", payload))
		if err != nil {
			t.Fatalf("ParseEvent(%s): %v", payload, err)
		}
		if len(events) != 1 || events[0].Kind != BackendResult || !events[0].IsResultError ||
			!strings.Contains(events[0].Content, want) {
			t.Errorf("%s: events = %+v, want an error result mentioning %q", payload, events[0], want)
		}
	}
}

func TestHerdrParseEventErrorMarker(t *testing.T) {
	b := newHerdrTestBackend(t)
	events, err := b.ParseEvent(b64Line("__SINGL_ERR__", "hc terminal t14 is gone"))
	if err != nil {
		t.Fatalf("ParseEvent: %v", err)
	}
	if len(events) != 1 || events[0].Kind != BackendError || !strings.Contains(events[0].Content, "is gone") {
		t.Fatalf("events = %+v, want one BackendError carrying the driver's message", events)
	}
}

func TestHerdrParseEventUnknownLineIgnored(t *testing.T) {
	b := newHerdrTestBackend(t)
	events, err := b.ParseEvent([]byte(`{"id":1,"result":{}}`))
	if err != nil {
		t.Fatalf("ParseEvent: %v", err)
	}
	if len(events) != 1 || events[0].Kind != BackendIgnore {
		t.Fatalf("events = %+v, want a single BackendIgnore", events)
	}
}

func TestHerdrUnattendedSessionCommandIsPi(t *testing.T) {
	b := newHerdrTestBackend(t)
	binary, args, err := b.UnattendedSessionCommand("do something")
	if err != nil {
		t.Fatalf("UnattendedSessionCommand: %v", err)
	}
	wantBinary, wantArgs, _ := NewPiBackend("").UnattendedSessionCommand("do something")
	if binary != wantBinary || strings.Join(args, " ") != strings.Join(wantArgs, " ") {
		t.Fatalf("UnattendedSessionCommand = %q %v, want pi's %q %v", binary, args, wantBinary, wantArgs)
	}
}

func TestHerdrOneShotCommandUsesHerdrOneshot(t *testing.T) {
	b := newHerdrTestBackend(t)
	binary, args := b.OneShotCommand("hello")
	// Never `claude --print` (refused on the Max-plan auth this backend
	// exists for) and never pi directly (same restriction, one layer down):
	// a one-shot call goes through a throwaway hc terminal, same as a real
	// session.
	if binary == "claude" {
		t.Fatalf("OneShotCommand = %q %v, must not use claude's print mode", binary, args)
	}
	if binary == "pi" {
		t.Fatalf("OneShotCommand = %q %v, must not shell out to pi directly", binary, args)
	}
	if binary != b.Binary() {
		t.Fatalf("OneShotCommand binary = %q, want the singularity binary %q (re-invoked as herdr-oneshot)", binary, b.Binary())
	}
	if len(args) != 2 || args[0] != "herdr-oneshot" || args[1] != "hello" {
		t.Fatalf("OneShotCommand args = %v, want [herdr-oneshot hello]", args)
	}
}

func TestHerdrTerminationGraceIsPositive(t *testing.T) {
	b := newHerdrTestBackend(t)
	graceful, ok := Backend(b).(GracefulBackend)
	if !ok {
		t.Fatal("herdrBackend must implement GracefulBackend, or a killed agent leaks its terminal and claude session")
	}
	if graceful.TerminationGrace() <= herdrCleanupTimeout {
		t.Errorf("TerminationGrace() = %v, want more than the driver's cleanup bound %v",
			graceful.TerminationGrace(), herdrCleanupTimeout)
	}
}

func TestHerdrInitialInputEncodesBase64(t *testing.T) {
	b := newHerdrTestBackend(t)
	data, err := b.InitialInput("hello\nworld \"quoted\"", "")
	if err != nil {
		t.Fatalf("InitialInput: %v", err)
	}
	line := strings.TrimSuffix(string(data), "\n")
	if !strings.HasPrefix(line, "T:") {
		t.Fatalf("InitialInput = %q, want a T: line", line)
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(line, "T:"))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if string(decoded) != "hello\nworld \"quoted\"" {
		t.Errorf("decoded = %q, want original task text unchanged", decoded)
	}
}

func TestBackendByName(t *testing.T) {
	for name, wantName := range map[string]string{
		"claude": "claude",
		"pi":     "pi",
		"herdr":  "herdr",
	} {
		b := BackendByName(name)
		if b == nil {
			t.Errorf("BackendByName(%q) = nil, want a backend", name)
			continue
		}
		if b.Name() != wantName {
			t.Errorf("BackendByName(%q).Name() = %q, want %q", name, b.Name(), wantName)
		}
	}
	if b := BackendByName("nope"); b != nil {
		t.Errorf("BackendByName(\"nope\") = %v, want nil so callers fall back to the engine default", b)
	}
}
