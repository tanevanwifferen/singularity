package engine

// The hc access layer, binary resolution, startup checks, labels and the
// orphan reaper.

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// binDir returns a directory holding empty executables of those names.
func binDir(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestResolveHCBinary(t *testing.T) {
	both := binDir(t, "hc", "herdr-core")
	core := binDir(t, "herdr-core")
	other := filepath.Join(binDir(t, "my-hc"), "my-hc")
	oldOnly := binDir(t, "herdr")

	for _, tc := range []struct{ path, override, want string }{
		{both, "", filepath.Join(both, "hc")},
		{core, "", filepath.Join(core, "herdr-core")},
		{both, other, other},
		{both, "herdr-core", filepath.Join(both, "herdr-core")},
	} {
		t.Setenv("PATH", tc.path)
		got, err := resolveHCBinary(tc.override)
		if err != nil || got != tc.want {
			t.Errorf("resolveHCBinary(%q) = %q, %v; want %q", tc.override, got, err, tc.want)
		}
	}

	t.Setenv("PATH", both)
	if _, err := resolveHCBinary("/no/such/hc"); err == nil || !strings.Contains(err.Error(), "herdr_binary") {
		t.Errorf("bad override: err = %v, want it to name herdr_binary, not fall back", err)
	}

	// The old herdr alone is not herdr core.
	t.Setenv("PATH", oldOnly)
	_, err := resolveHCBinary("")
	if err == nil {
		t.Fatal("resolved without hc or herdr-core on PATH")
	}
	for _, want := range []string{"neither hc nor herdr-core", "install herdr-core", "herdr_binary"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

func TestConfiguredHCBinary(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if got := configuredHCBinary(); got != "" {
		t.Errorf("without a config file = %q", got)
	}
	if err := os.MkdirAll(filepath.Join(dir, "singularity"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "singularity", "config.json"),
		[]byte(`{"ai":{"provider":"herdr","herdr_binary":"/opt/hc"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := configuredHCBinary(); got != "/opt/hc" {
		t.Errorf("configuredHCBinary() = %q, want /opt/hc", got)
	}
}

func TestHerdrPreflight(t *testing.T) {
	t.Run("ready", func(t *testing.T) {
		f := newHCFake(t)
		if err := herdrPreflight(); err != nil {
			t.Fatalf("preflight: %v", err)
		}
		if c := f.calls("hello"); len(c) != 1 || c[0].Params["generation"] != float64(1) {
			t.Errorf("hello calls = %+v", c)
		}
	})
	for name, tc := range map[string]struct {
		arrange func(f *hcFake)
		want    func(f *hcFake) []string
	}{
		"server down": {
			func(f *hcFake) { f.down() },
			func(f *hcFake) []string { return []string{"cannot start core", "`" + f.bin + " server start`"} },
		},
		"other protocol generation": {
			func(f *hcFake) { f.reply("hello", 0, "error.unsupported_generation") },
			func(f *hcFake) []string { return []string{"generation 1", "`" + f.bin + " update`"} },
		},
		"missing binary": {
			func(f *hcFake) { f.t.Setenv("PATH", f.t.TempDir()) },
			func(*hcFake) []string { return []string{"not installed", "herdr_binary"} },
		},
		"no claude": {
			func(f *hcFake) {
				f.t.Setenv("PATH", f.dir+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
				if err := os.Remove(f.claude); err != nil {
					f.t.Fatal(err)
				}
				if _, err := exec.LookPath("claude"); err == nil {
					f.t.Skip("claude is installed system-wide")
				}
			},
			func(*hcFake) []string { return []string{"claude is not on the PATH"} },
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newHCFake(t)
			tc.arrange(f)
			err := herdrPreflight()
			if err == nil {
				t.Fatal("preflight passed")
			}
			for _, want := range tc.want(f) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q lacks %q", err, want)
				}
			}
		})
	}
}

func TestHCCallDecodesRepliesAndErrors(t *testing.T) {
	f := newHCFake(t)
	c := hcClient{bin: f.bin}

	f.reply("terminal.get", 1, "get.blocked_trust")
	got, err := c.get(context.Background(), "t1k")
	if err != nil {
		t.Fatal(err)
	}
	if got.Address != "t1k" || got.word() != "blocked" || got.Status.describe() != "permission: trust this folder" {
		t.Errorf("terminal = %+v status %+v", got, got.Status)
	}

	for fixture, kind := range map[string]string{
		"error.not_found": hcKindNotFound, "error.rm_live": hcKindLive, "error.name_taken": hcKindNameTaken,
		"error.send_blocked": hcKindBlocked, "error.send_status_mismatch": hcKindStatusMismatch,
	} {
		f.reply("probe."+kind, 0, fixture)
		if err := c.call(context.Background(), "probe."+kind, struct{}{}, nil); hcKind(err) != kind {
			t.Errorf("%s: kind = %q (%v), want %q", fixture, hcKind(err), err, kind)
		}
	}

	// A reply larger than any scanner's default line limit.
	f.replyRaw("terminal.read", 0, `{"id":1,"jsonrpc":"2.0","result":{"text":"`+strings.Repeat("x", 2<<20)+`"}}`)
	var read hcReadResult
	if err := c.call(context.Background(), "terminal.read", struct{}{}, &read); err != nil || len(read.Text) != 2<<20 {
		t.Errorf("big reply: %d bytes, %v", len(read.Text), err)
	}

	f.replyRaw("hello", 0, "")
	err = c.call(context.Background(), "hello", struct{}{}, nil)
	if err == nil || hcKind(err) != "" || !strings.Contains(err.Error(), "closed without a reply") {
		t.Errorf("no reply: %v", err)
	}

	f.down()
	if err := c.call(context.Background(), "hello", struct{}{}, nil); hcKind(err) != hcKindUnavailable {
		t.Errorf("down: %v, want kind unavailable from stderr", err)
	}
}

func TestHCEnvDropsCallerIdentity(t *testing.T) {
	got := hcEnv([]string{"PATH=/bin", "HC_TERMINAL_ID=t3", "HC_SCOPE=x", "CLAUDECODE=1", "CLAUDE_PID=9",
		"CLAUDE_CODE_SESSION_ID=s", "CLAUDE_CONFIG_DIR=/c", "HC_SESSION=work"})
	want := []string{"PATH=/bin", "CLAUDE_CONFIG_DIR=/c", "HC_SESSION=work"}
	if !slices.Equal(got, want) {
		t.Errorf("hcEnv = %v, want %v", got, want)
	}
}

func testHost(t *testing.T) string {
	t.Helper()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	return host
}

// deadPID is the pid of a process that has exited and been reaped.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Skipf("true: %v", err)
	}
	return cmd.Process.Pid
}

// liveDriverPID is a running process that looks like a herdr driver.
func liveDriverPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sh", "-c", "read line", "herdr-driver")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skipf("sh: %v", err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Wait() })
	return cmd.Process.Pid
}

// reapList is a terminal.list reply in the captured shape, with one orphan
// among terminals that must all be left alone.
func reapList(t *testing.T, host string) string {
	t.Helper()
	base := fixtureResult(t, "list.test")
	template, err := json.Marshal(base["terminals"].([]any)[0])
	if err != nil {
		t.Fatal(err)
	}
	dead, live := strconv.Itoa(deadPID(t)), strconv.Itoa(liveDriverPID(t))
	terminal := func(address, state string, labels map[string]string) any {
		var m map[string]any
		if err := json.Unmarshal(template, &m); err != nil {
			t.Fatal(err)
		}
		m["address"], m["state"], m["labels"] = address, state, labels
		return m
	}
	ours := func(host, pid string) map[string]string {
		return map[string]string{"singl": "1", "singl.host": host, "singl.driver": pid}
	}
	base["terminals"] = []any{
		terminal("t-orphan", "live", ours(host, dead)),
		terminal("t-live-driver", "live", ours(host, live)),
		terminal("vps/t3", "live", ours(host, dead)),
		terminal("t-other-host", "live", ours("elsewhere", dead)),
		terminal("t-no-driver", "live", map[string]string{"singl": "1", "singl.host": host}),
		// The filter is not trusted: an owner's terminal that came back anyway.
		terminal("t-owner", "live", map[string]string{"where": "looz / 1"}),
		terminal("t-owner-lookalike", "live", map[string]string{"singl.host": host, "singl.driver": dead}),
	}
	out, err := json.Marshal(map[string]any{"id": 1, "jsonrpc": "2.0", "result": base})
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestReapHerdrOrphansOnlyReapsOrphans(t *testing.T) {
	f := newHCFake(t)
	f.replyRaw("terminal.list", 0, reapList(t, testHost(t)))

	n, err := ReapHerdrOrphans(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("reaped %d, %v; want 1", n, err)
	}
	list := f.calls("terminal.list")
	if len(list) != 1 || list[0].Params["all"] != true ||
		list[0].Params["labels"].(map[string]any)["singl"] != "1" {
		t.Errorf("list calls = %+v", list)
	}
	for _, c := range f.calls("") {
		if target, ok := c.Params["terminal"]; ok && target != "t-orphan" {
			t.Errorf("%s touched %v", c.Method, target)
		}
	}
	f.assertDestroyed("t-orphan")
}

func TestHerdrDriverAlive(t *testing.T) {
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skip("needs /proc")
	}
	if !herdrDriverAlive(liveDriverPID(t)) {
		t.Error("a running driver counts as dead")
	}
	if herdrDriverAlive(deadPID(t)) {
		t.Error("an exited pid counts as alive")
	}
	// A recycled pid: alive, but not a driver.
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skipf("sleep: %v", err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	waitUntil(t, "sleep to exec", func() bool {
		data, _ := os.ReadFile("/proc/" + strconv.Itoa(cmd.Process.Pid) + "/cmdline")
		return strings.HasPrefix(string(data), "sleep")
	})
	if herdrDriverAlive(cmd.Process.Pid) {
		t.Error("an unrelated process counts as a driver")
	}
}

func TestHerdrTerminalLabelsKeepTheReapersOwn(t *testing.T) {
	got := herdrTerminalLabels(map[string]string{
		"singl": "0", "singl.driver": "1", "singl.host": "fake", "singl.workflow": "wf-1", "where": "mine",
	}, "singl-x", "/work/repo", "real", 42)
	for k, want := range map[string]string{
		"singl": "1", "singl.driver": "42", "singl.host": "real", "singl.workdir": "/work/repo",
		"singl.workflow": "wf-1", "where": "mine",
	} {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
}

func TestHerdrClassifyRecord(t *testing.T) {
	for record, want := range map[string]herdrRecordInfo{
		userRecord:          {forward: true, reopens: true},
		toolRecord:          {forward: true, reply: true, reopens: true},
		thinkingRecord:      {forward: true, reply: true},
		assistantText("hi"): {forward: true, reply: true, final: true},
		bookRecord:          {},
		`{"type":"system","subtype":"turn_duration"}`:                      {final: true},
		`{"type":"system","subtype":"stop_hook_summary"}`:                  {},
		`{"type":"assistant","isSidechain":true,"message":{"content":[]}}`: {},
		`not json`: {forward: true},
	} {
		if got := herdrClassifyRecord(record); got != want {
			t.Errorf("classify(%s) = %+v, want %+v", record, got, want)
		}
	}
}

// The engine stops reading an agent at a line over 1MiB.
func TestHerdrShrinkRecord(t *testing.T) {
	if got, ok := herdrShrinkRecord(userRecord); !ok || got != userRecord {
		t.Error("a small record was changed")
	}
	huge, err := json.Marshal(map[string]any{"type": "user", "n": 12345678901234567, "message": map[string]any{
		"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_9", "content": strings.Repeat("é", 1<<20)}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	small, ok := herdrShrinkRecord(string(huge))
	if !ok || len(small) > herdrMaxRecordBytes {
		t.Fatalf("ok=%v len=%d", ok, len(small))
	}
	events := herdrTranscriptEvents(small)
	if len(events) != 1 || events[0].ToolID != "toolu_9" || !strings.HasSuffix(events[0].Content, "[cut by singularity]") {
		t.Errorf("events after cutting = %d %v", len(events), events[0].ToolID)
	}
	if !strings.Contains(small, "12345678901234567") {
		t.Error("a number lost precision")
	}
}

func TestPositiveSecondsIsNeverZero(t *testing.T) {
	// Zero would be left out of the request and mean hc's 180s default.
	if got := positiveSeconds(-time.Second); got <= 0 {
		t.Errorf("positiveSeconds = %v", got)
	}
}
