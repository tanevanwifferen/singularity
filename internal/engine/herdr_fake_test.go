package engine

// A fake `hc` on PATH, replaying replies captured from hc 0.1.21
// (testdata/hc; only machine, host and user names are replaced).

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type hcFake struct {
	t      *testing.T
	dir    string
	bin    string
	claude string // a stub claude, also on PATH
}

// newHCFake installs a stub `hc` that serves one request per `hc connect`:
// the n-th call of a method gets <method>.<n>.json, else <method>.json, after
// sourcing <method>.<n>.sh if there is one. A send carrying `if: working` (a
// steer) gets steer.json when that exists.
func newHCFake(t *testing.T) *hcFake {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the hc stub is a shell script")
	}
	dir := t.TempDir()
	f := &hcFake{t: t, dir: dir, bin: filepath.Join(dir, "hc"), claude: filepath.Join(dir, "claude")}
	script := `#!/bin/sh
D='` + dir + `'
[ "$1" = connect ] || { echo "unexpected: $*" >&2; exit 2; }
env > "$D/env"
if [ -f "$D/down" ]; then cat "$D/down" >&2; exit 5; fi
IFS= read -r req
m=$(printf '%s\n' "$req" | sed -n 's/^{"jsonrpc":"2.0","id":1,"method":"\([^"]*\)".*/\1/p')
n=1; while ! mkdir "$D/count.$m.$n" 2>/dev/null; do n=$((n+1)); done
printf '%s\n' "$req" >> "$D/log"
if [ -f "$D/$m.$n.sh" ]; then . "$D/$m.$n.sh"; fi
f="$D/$m.$n.json"; [ -f "$f" ] || f="$D/$m.json"
case "$req" in *'"if":"working"'*) if [ -f "$D/steer.json" ]; then f="$D/steer.json"; fi ;; esac
[ -f "$f" ] || { echo "no fixture for $m" >&2; exit 1; }
cat "$f"
`
	f.write("hc", script, 0o755)
	f.write("claude", "#!/bin/sh\nexit 0\n", 0o755)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	// No test reads the developer's real config (ai.herdr_binary).
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	for method, fixture := range map[string]string{
		"hello":              "hello",
		"terminal.run":       "run.claude",
		"terminal.wait":      "wait.done",
		"terminal.get":       "get.idle",
		"terminal.send":      "send.wait_done",
		"terminal.keys":      "keys.ok",
		"terminal.interrupt": "interrupt.stopped",
		"terminal.kill":      "kill.claude",
		"terminal.rm":        "rm.ok",
		"terminal.read":      "read.plain",
	} {
		f.reply(method, 0, fixture)
	}
	f.replyRaw("terminal.list", 0, `{"id":1,"jsonrpc":"2.0","result":{"terminals":[]}}`)
	return f
}

func (f *hcFake) write(name, content string, mode os.FileMode) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(content), mode); err != nil {
		f.t.Fatalf("write fake %s: %v", name, err)
	}
}

func hcFixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "hc", name))
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	return strings.TrimSpace(string(data))
}

// fixtureWith is a captured reply with some of its result's fields changed.
func fixtureWith(t *testing.T, name string, change map[string]any) string {
	t.Helper()
	var reply map[string]any
	if err := json.Unmarshal([]byte(hcFixture(t, name+".json")), &reply); err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
	result := reply["result"].(map[string]any)
	for k, v := range change {
		result[k] = v
	}
	out, err := json.Marshal(reply)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func fixtureResult(t *testing.T, name string) map[string]any {
	t.Helper()
	var reply struct {
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal([]byte(hcFixture(t, name+".json")), &reply); err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
	return reply.Result
}

func replyName(method string, n int, ext string) string {
	if n == 0 {
		return method + "." + ext
	}
	return fmt.Sprintf("%s.%d.%s", method, n, ext)
}

// reply serves a captured fixture to the n-th call of method (0: any call).
func (f *hcFake) reply(method string, n int, fixture string) {
	f.t.Helper()
	f.replyRaw(method, n, hcFixture(f.t, fixture+".json"))
}

func (f *hcFake) replyRaw(method string, n int, body string) {
	f.t.Helper()
	f.write(replyName(method, n, "json"), body+"\n", 0o600)
}

// hook runs shell code inside the n-th call of method, before its reply.
func (f *hcFake) hook(method string, n int, shell string) {
	f.t.Helper()
	f.write(replyName(method, n, "sh"), shell+"\n", 0o600)
}

func (f *hcFake) down() {
	f.write("down", hcFixture(f.t, "error.unavailable.stderr")+"\n", 0o600)
}

type hcCall struct {
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

func (f *hcFake) calls(method string) []hcCall {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, "log"))
	if err != nil {
		return nil
	}
	var out []hcCall
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var c hcCall
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			f.t.Fatalf("unparseable request %q: %v", line, err)
		}
		if method == "" || c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

// assertDestroyed checks that the terminal was killed and then removed.
func (f *hcFake) assertDestroyed(terminal string) {
	f.t.Helper()
	var seen []string
	for _, c := range f.calls("") {
		if (c.Method == "terminal.kill" || c.Method == "terminal.rm") && c.Params["terminal"] == terminal {
			seen = append(seen, c.Method)
		}
	}
	if got := strings.Join(seen, ","); !strings.HasSuffix(got, "terminal.kill,terminal.rm") {
		f.t.Errorf("terminal %s was not killed and removed: calls %q", terminal, got)
	}
}

// syncBuffer is the driver's stdout, readable while the driver runs.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newTestDriver(t *testing.T, f *hcFake, out *syncBuffer) *herdrDriver {
	t.Helper()
	d := newHerdrDriver(out, newHerdrTranscriptTailer(t.TempDir(), "singltest-session"))
	t.Cleanup(d.cancel)
	d.name = "singltest"
	d.hc = hcClient{bin: f.bin}
	d.agentArgs = []string{"--session-id", "singltest-session"}
	d.trustFile = filepath.Join(t.TempDir(), ".claude.json")
	d.timing = herdrTimings{
		turn:  30 * time.Second,
		poll:  20 * time.Millisecond,
		watch: time.Hour, // off unless a test is about it
		// The rest only has to be short.
		checkIn:      time.Second,
		start:        10 * time.Second,
		startPoll:    5 * time.Millisecond,
		trustPause:   time.Millisecond,
		trustGrace:   2 * time.Second,
		settleQuiet:  50 * time.Millisecond,
		settleCap:    600 * time.Millisecond,
		steerRetry:   20 * time.Millisecond,
		steerGrace:   30 * time.Millisecond,
		startedGrace: 200 * time.Millisecond,
	}
	return d
}

func transcriptPath(t *testing.T, d *herdrDriver) string {
	t.Helper()
	dir := filepath.Join(d.transcript.configDir, "projects", "-tmp-project")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir transcript dir: %v", err)
	}
	return filepath.Join(dir, d.transcript.sessionID+".jsonl")
}

// writes is shell code appending records to claude's transcript.
func writes(t *testing.T, d *herdrDriver, records ...string) string {
	t.Helper()
	var sh strings.Builder
	for _, r := range records {
		fmt.Fprintf(&sh, "printf '%%s\\n' '%s' >> '%s'\n", r, transcriptPath(t, d))
	}
	return sh.String()
}

// later runs shell code in the background, after the call has replied.
func later(delay, shell string) string {
	return "( sleep " + delay + "\n" + shell + ") >/dev/null 2>&1 &"
}

const (
	userRecord     = `{"type":"user","message":{"role":"user","content":"hello"}}`
	toolRecord     = `{"type":"assistant","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"ls"}}]}}`
	thinkingRecord = `{"type":"assistant","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"thinking","thinking":""}]}}`
	bookRecord     = `{"type":"api-request-blob","blob":"bookkeeping"}`
)

func assistantText(text string) string {
	return `{"type":"assistant","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"` + text + `"}]}}`
}

func taskLines(texts ...string) *strings.Reader {
	var sb strings.Builder
	for _, text := range texts {
		sb.Write(herdrTaskLine(text))
	}
	return strings.NewReader(sb.String())
}

// markers returns the markers emitted, in order, with their payloads.
func markers(t *testing.T, out string) (names, payloads []string) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		known := false
		for _, m := range []string{herdrMarkerInit, herdrMarkerJSONL, herdrMarkerState, herdrMarkerErr} {
			if rest, ok := strings.CutPrefix(line, m); ok {
				decoded, err := base64.StdEncoding.DecodeString(rest)
				if err != nil {
					t.Fatalf("payload of %s is not base64: %v", m, err)
				}
				names = append(names, m)
				payloads = append(payloads, string(decoded))
				known = true
			}
		}
		if !known {
			t.Fatalf("unknown output line %q", line)
		}
	}
	return names, payloads
}

func payloadsOf(t *testing.T, out, marker string) []string {
	t.Helper()
	var found []string
	names, payloads := markers(t, out)
	for i, name := range names {
		if name == marker {
			found = append(found, payloads[i])
		}
	}
	return found
}

// states decodes every turn result the driver reported.
func states(t *testing.T, out string) []herdrTurnState {
	t.Helper()
	var found []herdrTurnState
	for _, p := range payloadsOf(t, out, herdrMarkerState) {
		var s herdrTurnState
		if err := json.Unmarshal([]byte(p), &s); err != nil {
			t.Fatalf("state %q: %v", p, err)
		}
		found = append(found, s)
	}
	return found
}

func oneState(t *testing.T, out string) herdrTurnState {
	t.Helper()
	got := states(t, out)
	if len(got) != 1 {
		t.Fatalf("got %d turn results %+v, want exactly 1", len(got), got)
	}
	return got[0]
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
