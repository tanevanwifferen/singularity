package engine

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

// scriptBackend is the claude backend with a shell script for a process.
type scriptBackend struct {
	claudeBackend
	script string
}

func (b *scriptBackend) Binary() string                              { return "sh" }
func (b *scriptBackend) Args(string, string, int, []string) []string { return []string{"-c", b.script} }
func (b *scriptBackend) OneShotCommand(string) (string, []string)    { return "true", nil }

// The two ways the fake process ends. claude stays up after a result, waiting
// on stdin; a process that exits at once has its last events still in the pipe.
var processEndings = map[string]string{
	"stays alive":   "; exec cat >/dev/null",
	"exits at once": "",
}

func startScript(t *testing.T, script string) (*Engine, *Agent) {
	t.Helper()
	e := New(5)
	t.Cleanup(e.Shutdown)
	id, err := e.StartAgent(t.TempDir(), "task", AgentOptions{Backend: &scriptBackend{script: "read -r _; " + script}})
	if err != nil {
		t.Fatalf("StartAgent: %v", err)
	}
	return e, e.GetAgent(id)
}

// replay writes the events to a file and returns the script that prints them.
func replay(t *testing.T, events ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(events, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return "cat '" + path + "'"
}

func jsonLine(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

type obj = map[string]any

func textEvent(t *testing.T, text string) string {
	return jsonLine(t, obj{"type": "assistant", "message": obj{"content": []any{obj{"type": "text", "text": text}}}})
}

// imageEvent is what claude writes when it reads an image.
func imageEvent(t *testing.T, base64Len int) string {
	return jsonLine(t, obj{"type": "user", "message": obj{"content": []any{obj{
		"type": "tool_result", "tool_use_id": "tool-1", "content": []any{obj{
			"type":   "image",
			"source": obj{"type": "base64", "media_type": "image/png", "data": strings.Repeat("A", base64Len)},
		}},
	}}}})
}

func resultLine(t *testing.T, isError bool, result string) string {
	return jsonLine(t, obj{"type": "result", "subtype": "success", "is_error": isError, "result": result})
}

// waitFor polls until ok, because "complete" is set a moment before the
// entry that reports it is stored.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func entries(a *Agent, source string) []string {
	var out []string
	for _, en := range a.getOutput(0) {
		if en.Source == source {
			out = append(out, en.Content)
		}
	}
	return out
}

func waitForResultEntry(t *testing.T, a *Agent) {
	t.Helper()
	waitFor(t, "the result entry", func() bool { return len(entries(a, "result")) > 0 })
}

func storedBytes(a *Agent) (total, largest int) {
	for _, en := range a.getOutput(0) {
		total += len(en.Content)
		largest = max(largest, len(en.Content))
	}
	return total, largest
}

func assertNoStreamErrors(t *testing.T, a *Agent) {
	t.Helper()
	for _, e := range entries(a, "error") {
		if strings.Contains(e, "aborted") || strings.Contains(e, "parse error") {
			t.Errorf("error entry: %.200s", e)
		}
	}
}

// The production bug: a screenshot claude read is one line of megabytes.
func TestAgentCompletesAfterLargeEvent(t *testing.T) {
	for name, ending := range processEndings {
		t.Run(name, func(t *testing.T) {
			_, a := startScript(t, replay(t,
				imageEvent(t, 5<<20),
				textEvent(t, "after the screenshot"),
				textEvent(t, strings.Repeat("t", 5<<20)),
				textEvent(t, "the last words"),
				resultLine(t, false, "done"),
			)+ending)
			waitForResultEntry(t, a)

			if s := a.Snapshot(); s.State != AgentComplete {
				t.Errorf("state = %v (%s), want complete", s.State, s.Error)
			}
			if got := entries(a, "tool_result"); len(got) != 1 || got[0] != "[image, 3.8 MB]" {
				t.Errorf("tool results = %.200q, want one image placeholder", got)
			}
			texts := entries(a, "text")
			if len(texts) != 3 || texts[0] != "after the screenshot" || texts[2] != "the last words" {
				t.Fatalf("%d texts, want 3 around the large one", len(texts))
			}
			if !strings.Contains(texts[1], "[truncated: ") {
				t.Error("the large text has no truncation marker")
			}
			if _, largest := storedBytes(a); largest > maxEntryBytes+100 {
				t.Errorf("an entry of %d bytes was stored", largest)
			}
			assertNoStreamErrors(t, a)
		})
	}
}

// The completing event is itself a large line.
func TestAgentResultIsALargeLine(t *testing.T) {
	huge := strings.Repeat("r", 5<<20)
	for name, ending := range processEndings {
		t.Run(name, func(t *testing.T) {
			_, a := startScript(t, replay(t, resultLine(t, false, huge))+ending)
			waitForResultEntry(t, a)
			if s := a.Snapshot(); s.State != AgentComplete {
				t.Errorf("success: state = %v, want complete", s.State)
			}

			_, a = startScript(t, replay(t, resultLine(t, true, huge))+ending)
			waitFor(t, "the error state", func() bool { return a.Snapshot().State == AgentError })
			if n := len(a.Snapshot().Error); n == 0 || n > maxAgentErrorBytes+100 {
				t.Errorf("Agent.Error is %d bytes", n)
			}
		})
	}
}

func TestAgentSkipsEventOverTheCap(t *testing.T) {
	_, a := startScript(t, replay(t,
		textEvent(t, "before"),
		textEvent(t, strings.Repeat("z", maxEventBytes+1000)),
		textEvent(t, "after"),
		resultLine(t, false, "done"),
	)+processEndings["stays alive"])
	waitForResultEntry(t, a)

	if s := a.Snapshot(); s.State != AgentComplete {
		t.Errorf("state = %v, want complete", s.State)
	}
	if got := strings.Join(entries(a, "text"), "|"); got != "before|after" {
		t.Errorf("texts = %.200q", got)
	}
	errs := entries(a, "error")
	if len(errs) != 1 || !strings.HasPrefix(errs[0], "skipped an oversized event of ") {
		t.Errorf("errors = %.200q, want the one note", errs)
	}
}

func TestAgentStoredOutputIsBounded(t *testing.T) {
	const lines = 200 // 200 MiB of text through the stream
	path := filepath.Join(t.TempDir(), "line.jsonl")
	if err := os.WriteFile(path, []byte(textEvent(t, strings.Repeat("m", 1<<20))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, a := startScript(t, `i=0; while [ $i -lt 200 ]; do cat '`+path+`'; i=$((i+1)); done; `+
		replay(t, textEvent(t, "end"), resultLine(t, false, "done"))+processEndings["stays alive"])
	waitForResultEntry(t, a)

	texts := entries(a, "text")
	if len(texts) != lines+1 || texts[lines] != "end" {
		t.Fatalf("%d texts, want %d ending in \"end\"", len(texts), lines+1)
	}
	total, _ := storedBytes(a)
	if limit := outputBudgetBytes + (lines+10)*(overBudgetEntryBytes+100); total > limit {
		t.Errorf("stored %d bytes, want at most %d", total, limit)
	}
}

func TestAgentDrainsVeryLongStderrLine(t *testing.T) {
	_, a := startScript(t, `head -c 3000000 /dev/zero | tr '\0' e >&2; echo >&2; echo second >&2; `+
		replay(t, resultLine(t, false, "done")))
	<-a.Done()

	errs := entries(a, "error")
	if len(errs) != 2 || !strings.Contains(errs[0], "[truncated: ") || errs[1] != "second" {
		t.Fatalf("%d stderr entries, want the long line (truncated) and the next", len(errs))
	}
	if len(errs[0]) > maxEntryBytes+100 {
		t.Errorf("stored %d bytes of stderr", len(errs[0]))
	}
	if s := a.Snapshot(); s.State != AgentComplete {
		t.Errorf("state = %v, want complete", s.State)
	}
}

// A child of the agent that keeps the pipe open must not keep an agent whose
// process exited in "running".
func TestAgentFinishesWhenAChildHoldsThePipe(t *testing.T) {
	start := time.Now()
	_, a := startScript(t, "sleep 20 & exit 3")
	select {
	case <-a.Done():
	case <-time.After(outputDrainTimeout + 10*time.Second):
		t.Fatalf("not done after %v", time.Since(start))
	}
	if s := a.Snapshot(); s.State != AgentError || s.ExitCode != 3 {
		t.Errorf("state = %v, exit = %d", s.State, s.ExitCode)
	}
	assertNoStreamErrors(t, a)
}

// A failed read leaves a live process that nobody reads: it must not stay
// running.
func TestAgentStreamReadErrorEndsTheAgent(t *testing.T) {
	_, a := startScript(t, "exec sleep 60")
	a.streamOutput(io.NopCloser(iotest.ErrReader(errors.New("boom"))))

	if s := a.Snapshot(); s.State != AgentError || !strings.Contains(s.Error, "output stream aborted: boom") {
		t.Errorf("state = %v, error = %q", s.State, s.Error)
	}
	select {
	case <-a.Done():
	case <-time.After(20 * time.Second):
		t.Fatal("the process was left running")
	}
	if s := a.Snapshot(); s.State != AgentError || !strings.Contains(s.Error, "boom") {
		t.Errorf("after exit: state = %v, error = %q", s.State, s.Error)
	}
	if got := strings.Join(entries(a, "error"), "\n"); !strings.Contains(got, "output stream aborted: boom") {
		t.Errorf("errors = %q", got)
	}
}

// Every backend stores a placeholder, never the data.
func TestBackendsReplaceInlineImages(t *testing.T) {
	data := strings.Repeat("A", 412*1024*4/3)
	piLine := jsonLine(t, obj{"type": "tool_execution_end", "toolCallId": "t", "result": obj{"content": []any{
		obj{"type": "image", "data": data, "mimeType": "image/png"},
		obj{"type": "text", "text": "caption"},
	}}})
	herdrRecord := imageEvent(t, len(data))
	claudeAssistant := jsonLine(t, obj{"type": "assistant", "message": obj{"content": []any{obj{
		"type": "tool_result", "content": []any{obj{"type": "image", "source": obj{"data": data}}},
	}}}})

	pi, err := (&piBackend{}).ParseEvent([]byte(piLine))
	if err != nil {
		t.Fatal(err)
	}
	claudeUser, err := (&claudeBackend{}).ParseEvent([]byte(imageEvent(t, len(data))))
	if err != nil {
		t.Fatal(err)
	}
	claudeAsst, err := (&claudeBackend{}).ParseEvent([]byte(claudeAssistant))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		events []*BackendEvent
		want   string
	}{
		"pi":               {pi, "[image, 412 KB]\ncaption"},
		"claude user":      {claudeUser, "[image, 412 KB]"},
		"claude assistant": {claudeAsst, "[image, 412 KB]"},
		"herdr":            {herdrTranscriptEvents(herdrRecord), "[image, 412 KB]"},
	} {
		if len(tc.events) != 1 || tc.events[0].Kind != BackendToolResult || tc.events[0].Content != tc.want {
			t.Errorf("%s: %d events, content %.100q, want %q", name, len(tc.events), tc.events[0].Content, tc.want)
		}
	}

	// Claude's other user events stay hidden.
	plain, _ := (&claudeBackend{}).ParseEvent([]byte(`{"type":"user","message":{"content":[` +
		`{"type":"tool_result","content":"plain text"}]}}`))
	if len(plain) != 1 || plain[0].Kind != BackendIgnore {
		t.Errorf("plain tool result = %+v, want ignored", plain)
	}
}

// A failed result must not stop the reading: the driver writes on, and would
// block for good.
func TestHerdrOneshotDrainsLargeLines(t *testing.T) {
	encode := func(marker, payload string) string {
		return marker + base64.StdEncoding.EncodeToString([]byte(payload)) + "\n"
	}
	big := strings.Repeat("b", 3<<20)

	r := strings.NewReader(encode(herdrMarkerJSONL, textEvent(t, big)) +
		encode(herdrMarkerState, `{"ok":true}`))
	if answer, err := collectHerdrOneshotAnswer(r); err != nil || answer != big {
		t.Errorf("answer of %d bytes, err %v", len(answer), err)
	}

	r = strings.NewReader(encode(herdrMarkerState, `{"error":"no"}`) + encode(herdrMarkerJSONL, textEvent(t, big)))
	if _, err := collectHerdrOneshotAnswer(r); err == nil || err.Error() != "no" || r.Len() != 0 {
		t.Errorf("err = %v with %d bytes unread", err, r.Len())
	}
}
