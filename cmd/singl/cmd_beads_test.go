package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
)

func TestBeadsReadVerbs(t *testing.T) {
	h := newBeadsHarness(t)
	apiBeads := beadstest.Workspace(t, h.api, "t")

	code, out, errOut := h.beads("list", "--project", "x", "--status", "open", "--priority", "P1",
		"--label", "a,b", "--assignee", "bob", "--limit", "0")
	if code != 0 || errOut != "" {
		t.Fatalf("list: %d %q", code, errOut)
	}
	// A one-line header naming project and prefix comes first.
	if first, _, _ := strings.Cut(out, "\n"); !strings.Contains(first, "project `proj-x`") || !strings.Contains(first, "prefix `t`") {
		t.Errorf("header = %q", first)
	}
	mustContain(t, "list", out, "## Issues (2)", "- `t-47v` P1 `open` task — First issue [api]")
	calls := h.fake.CallsTo("list")
	want := "list --status=open --priority=1 --label=a --label=b --assignee=bob --limit=0 --json"
	if len(calls) != 1 || strings.Join(calls[0].Args, " ") != want || calls[0].BeadsDir != apiBeads {
		t.Errorf("bd call = %+v", calls)
	}

	m := h.jsonOf("ready", "--project", "proj-x")
	if m["project"] != "proj-x" || m["beads_dir"] != apiBeads || m["resolved_from"] != "flag" || m["prefix"] != "t" {
		t.Errorf("envelope = %v", m)
	}
	if issues, _ := m["issues"].([]any); len(issues) != 1 {
		t.Errorf("issues = %v", m["issues"])
	}
	h.fake.Set("ready", "[]")
	if issues, ok := h.jsonOf("ready", "--project", "x")["issues"].([]any); !ok || len(issues) != 0 {
		t.Error("an empty listing must still carry an issues array")
	}

	code, out, _ = h.beads("show", "--project", "x", "--id", "t-2f0")
	if code != 0 {
		t.Fatalf("show exit %d", code)
	}
	mustContain(t, "show", out, "### t-2f0 — Second issue", "#### Dependencies", "- `t-47v` blocks `open` — First issue")
}

func TestBeadsWriteVerbs(t *testing.T) {
	h := newBeadsHarness(t)
	beadstest.Workspace(t, h.api, "t")
	steps := []struct {
		args []string
		want string // argv bd received
		out  string
	}{
		{[]string{"create", "--project", "x", "--title", "New", "--description", "D", "--type", "bug", "--priority", "1", "--labels", "a,b", "--deps", "t-1,discovered-from:t-2"},
			"create --title=New --description=D --type=bug --priority=1 --labels=a,b --deps=t-1,discovered-from:t-2 --json", "## Created `t-47v`"},
		{[]string{"update", "--project", "x", "--id", "t-47v", "--status", "open", "--assignee", ""},
			"update t-47v --status=open --assignee= --json", "## Updated"},
		{[]string{"close", "--project", "x", "--id", "t-47v", "--reason", "done", "--force"},
			"close t-47v --reason=done --force --json", "## Closed"},
		{[]string{"comment", "--project", "x", "--id", "t-47v", "--body", "hi"},
			"comment t-47v --stdin --json", "Comment added to `t-47v`"},
		{[]string{"dep", "add", "--project", "x", "--id", "t-2f0", "--on", "t-47v", "--type", "related"},
			"dep add t-2f0 t-47v --type=related --json", "now depends on"},
		{[]string{"dep", "remove", "--project", "x", "--id", "t-2f0", "--on", "t-47v"},
			"dep remove t-2f0 t-47v --json", "no longer depends on"},
	}
	for _, s := range steps {
		h.fake.Reset()
		code, out, errOut := h.beads(s.args...)
		if code != 0 {
			t.Fatalf("%v: exit %d: %s", s.args, code, errOut)
		}
		mustContain(t, strings.Join(s.args, " "), out, "Beads — project `proj-x`", s.out)
		var got []string
		for _, c := range h.fake.Calls() {
			if line := strings.Join(c.Args, " "); c.Command() != "where" && c.Command() != "--version" {
				got = append(got, line)
			}
		}
		if !reflect.DeepEqual(got, []string{s.want}) {
			t.Errorf("%v: bd argv = %q, want %q", s.args, got, s.want)
		}
	}
}

func TestBeadsUsageErrorsExit2(t *testing.T) {
	h := newBeadsHarness(t)
	beadstest.Workspace(t, h.api, "t")
	for _, args := range [][]string{
		{"show", "--project", "x"},
		{"create", "--project", "x"},
		{"update", "--project", "x", "--id", "t-1"},
		{"update", "--project", "x", "--status", "open"},
		{"close", "--project", "x"},
		{"comment", "--project", "x", "--id", "t-1"},
		{"dep", "--project", "x"},
		{"dep", "add", "--project", "x", "--id", "t-1"},
		{"list", "--project", "x", "--limit", "-1"},
		{"list", "--nonsense"},
		{"list"}, // no target at all
		{"frobnicate"},
	} {
		if code, _, errOut := h.beads(args...); code != 2 {
			t.Errorf("%v: exit %d, want 2: %s", args, code, errOut)
		}
	}
	// --project and --repo naming different projects is a usage error
	// that names both.
	code, _, errOut := h.beads("list", "--project", "x", "--repo", h.other)
	if code != 2 {
		t.Fatalf("disagreement exit %d: %s", code, errOut)
	}
	mustContain(t, "disagreement", errOut, "x", "proj-y")
	if len(h.fake.CallsTo("list")) != 0 {
		t.Error("bd ran despite the disagreement")
	}
}

func TestBeadsNotReadyAndFailures(t *testing.T) {
	h := newBeadsHarness(t)
	code, _, errOut := h.beads("list", "--project", "x")
	if code != 1 {
		t.Fatalf("exit %d", code)
	}
	mustContain(t, "not initialised", errOut, "no .beads", "singl beads init --project proj-x --run")
	code, _, errOut = h.beads("ready", "--repo", h.other)
	if code != 1 {
		t.Fatalf("exit %d", code)
	}
	mustContain(t, "not initialised via repo", errOut, "singl beads init --project proj-y --run")

	// bd's own stderr is passed through.
	beadstest.Workspace(t, h.api, "t")
	h.fake.Fail("list", 1, "", "Error: the dolt server exploded")
	code, _, errOut = h.beads("list", "--project", "x")
	if code != 1 {
		t.Fatalf("exit %d", code)
	}
	mustContain(t, "bd failure", errOut, "the dolt server exploded")

	beadstest.NoBd(t)
	if code, _, _ := h.beads("status", "--project", "x"); code != 0 {
		t.Errorf("status must report a missing bd, exit %d", code)
	}
	code, _, errOut = h.beads("list", "--project", "x")
	if code != 1 {
		t.Fatalf("exit %d", code)
	}
	mustContain(t, "not installed", errOut, "bd is not installed", "singl beads install")
}

// The cwd fallback is for humans: something that is not a terminal is told
// which project the cwd resolved to.
func TestBeadsCwdWarning(t *testing.T) {
	h := newBeadsHarness(t)
	beadstest.Workspace(t, h.api, "t")
	globals.repo, globals.repoSource = h.api, fromCwd

	isTTY = false
	code, _, errOut := h.beads("list")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	mustContain(t, "non-TTY warning", errOut, "warning:", "resolved from cwd to project proj-x", "pass --project proj-x")
	if n := strings.Count(errOut, "\n"); n != 1 {
		t.Errorf("the warning is %d lines: %q", n, errOut)
	}
	if got := h.jsonOf("list")["resolved_from"]; got != "cwd" {
		t.Errorf("resolved_from = %v", got)
	}

	isTTY = true
	if code, _, errOut := h.beads("list"); code != 0 || errOut != "" {
		t.Errorf("TTY: exit %d stderr %q, want no warning", code, errOut)
	}

	// Anything explicit silences it and is reported as such.
	isTTY = false
	for _, source := range []string{fromEnv, fromConfig, fromFlag} {
		globals.repoSource = source
		globals.json = true
		code, out, errOut := h.beads("list")
		globals.json = false
		if code != 0 || errOut != "" {
			t.Errorf("%s: exit %d stderr %q", source, code, errOut)
		}
		mustContain(t, source, out, `"resolved_from": "`+source+`"`)
	}
	globals.repoSource = fromCwd
	if _, _, errOut := h.beads("list", "--project", "x"); errOut != "" {
		t.Errorf("--project: stderr %q", errOut)
	}
}

func TestBeadsMultipleWorkspaces(t *testing.T) {
	h := newBeadsHarness(t)
	apiBeads := beadstest.Workspace(t, h.api, "api")
	webBeads := beadstest.Workspace(t, h.web, "web")
	for dir, list := range map[string]string{
		apiBeads: `[{"id":"api-1","title":"From api","status":"open","priority":3,"issue_type":"task"}]`,
		webBeads: `[{"id":"web-1","title":"From web","status":"open","priority":1,"issue_type":"bug"}]`,
	} {
		if err := os.WriteFile(filepath.Join(dir, "fake.list.out"), []byte(list), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	code, out, errOut := h.beads("list", "--project", "x")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	mustContain(t, "merged list", out, "2 workspaces: api (prefix `api`), web (prefix `web`)", "From api [api]", "From web [web]")
	if strings.Index(out, "web-1") > strings.Index(out, "api-1") {
		t.Error("merged issues must be ordered by priority")
	}

	// An id goes to the workspace with its prefix.
	h.fake.Reset()
	if code, _, errOut := h.beads("show", "--project", "x", "--id", "web-1"); code != 0 {
		t.Fatalf("show: %s", errOut)
	}
	if calls := h.fake.CallsTo("show"); len(calls) != 1 || calls[0].BeadsDir != webBeads {
		t.Errorf("show calls = %+v", calls)
	}
	code, _, errOut = h.beads("show", "--project", "x", "--id", "zzz-1")
	if code != 1 {
		t.Errorf("unknown prefix exit %d", code)
	}
	mustContain(t, "unknown prefix", errOut, "api, web")

	// create needs to be told which.
	code, _, errOut = h.beads("create", "--project", "x", "--title", "n")
	if code != 1 {
		t.Errorf("ambiguous create exit %d", code)
	}
	mustContain(t, "ambiguous create", errOut, "--repo-name")
	for _, args := range [][]string{
		{"create", "--project", "x", "--title", "n", "--repo-name", "web"},
		{"create", "--repo", h.web, "--title", "n"},
	} {
		h.fake.Reset()
		if code, _, errOut := h.beads(args...); code != 0 {
			t.Fatalf("%v: %s", args, errOut)
		}
		if calls := h.fake.CallsTo("create"); len(calls) != 1 || calls[0].BeadsDir != webBeads {
			t.Errorf("%v: calls = %+v", args, calls)
		}
	}
}

func TestBeadsStatus(t *testing.T) {
	h := newBeadsHarness(t)
	apiBeads := beadstest.Workspace(t, h.api, "t")
	// A fake bv ahead of any real one.
	if err := os.WriteFile(filepath.Join(h.fake.Dir, "bv"), []byte("#!/bin/sh\necho 'bv v9.8.7'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := h.jsonOf("status", "--project", "x")
	if m["state"] != "ready" || m["beads_dir"] != apiBeads || m["resolved_from"] != "flag" || m["project"] != "proj-x" {
		t.Errorf("status = %v", m)
	}
	bd, _ := m["bd"].(map[string]any)
	if bd["installed"] != true || bd["version"] != "1.3.4" {
		t.Errorf("bd = %v", bd)
	}
	counts, _ := m["counts"].(map[string]any)
	if counts["in_progress"] != float64(1) || counts["total"] != float64(2) {
		t.Errorf("counts = %v", counts)
	}

	code, out, _ := h.beads("status", "--project", "y")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	mustContain(t, "status y", out, "State: `not_initialized`", "singl beads init --project proj-y --run", "bv: version `9.8.7`")
}

func TestBeadsInit(t *testing.T) {
	h := newBeadsHarness(t)
	code, out, errOut := h.beads("init", "--project", "y", "--prefix", "why")
	if code != 0 {
		t.Fatalf("plan: %d %s", code, errOut)
	}
	mustContain(t, "plan", out, "bd init --non-interactive --prefix=why", h.other, "Nothing was run", "AGENTS.md")
	if len(h.fake.CallsTo("init")) != 0 {
		t.Fatal("the plan ran bd init")
	}

	// A project of several repos with no git root must be told which.
	code, _, errOut = h.beads("init", "--project", "x", "--run")
	if code != 1 {
		t.Errorf("exit %d", code)
	}
	mustContain(t, "pick a repo", errOut, "--repo", h.api, h.web)

	// --run executes exactly the planned argv in the MAIN repo, even
	// when a worktree was named.
	wt := filepath.Join(filepath.Dir(h.root), "wt")
	beadstest.Git(t, h.other, "worktree", "add", "-q", "-b", "wt", wt)
	code, out, errOut = h.beads("init", "--repo", wt, "--prefix", "why", "--run")
	if code != 0 {
		t.Fatalf("run: %d %s", code, errOut)
	}
	calls := h.fake.CallsTo("init")
	if len(calls) != 1 || !reflect.DeepEqual(calls[0].Args, []string{"init", "--non-interactive", "--prefix=why"}) {
		t.Fatalf("init calls = %+v", calls)
	}
	if calls[0].Cwd != h.other || calls[0].BeadsDir != "<unset>" {
		t.Errorf("init ran in %s with BEADS_DIR=%s, want %s and unset", calls[0].Cwd, calls[0].BeadsDir, h.other)
	}
	mustContain(t, "run", out, "## Ran", "State:")

	beadstest.Workspace(t, h.other, "why")
	code, _, errOut = h.beads("init", "--project", "y", "--run")
	if code != 1 {
		t.Errorf("second init exit %d", code)
	}
	mustContain(t, "second init", errOut, "already initialised")
}

// machine makes PATH hold only fake package managers that record their
// arguments, so no test can ever run a real one.
func machine(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range names {
		script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > '" + filepath.Join(dir, name+".args") + "'\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	t.Cleanup(beads.SetFallbackDirs())
	return dir
}

func TestBeadsInstallPlanOnly(t *testing.T) {
	h := newBeadsHarness(t)
	for _, c := range []struct {
		have    []string
		args    []string
		command string
	}{
		{[]string{"yay"}, []string{"install"}, "yay -S beads-bin"},
		{[]string{"paru"}, []string{"install"}, "paru -S beads-bin"},
		{[]string{"brew"}, []string{"install"}, "brew install beads"},
		{[]string{"curl", "bash"}, []string{"install"}, "scripts/install.sh | bash"},
		{[]string{"yay"}, []string{"install", "--viewer"}, "yay -S beads-viewer-bin"},
		{[]string{"brew"}, []string{"install", "--viewer"}, "brew install dicklesworthstone/tap/bv"},
	} {
		dir := machine(t, c.have...)
		code, out, errOut := h.beads(c.args...)
		if code != 0 {
			t.Fatalf("%v %v: %d %s", c.have, c.args, code, errOut)
		}
		mustContain(t, strings.Join(c.have, "+"), out, c.command, "Nothing was run", "--run")
		if ran, _ := filepath.Glob(filepath.Join(dir, "*.args")); len(ran) != 0 {
			t.Errorf("%v: the plan executed %v", c.have, ran)
		}
	}
	// A named target is resolved and named in the answer.
	machine(t, "yay")
	m := h.jsonOf("install", "--project", "x")
	if m["project"] != "proj-x" || m["resolved_from"] != "flag" || m["ran"] != false {
		t.Errorf("install --project = %v", m)
	}
	if code, out, _ := h.beads("install", "--project", "x"); code != 0 || !strings.HasPrefix(out, "Beads — project `proj-x`") {
		t.Errorf("header: %d %q", code, out)
	}
	// Without one the fields are still there, and empty: installing is
	// about the host.
	m = h.jsonOf("install")
	for _, field := range []string{"project", "beads_dir", "resolved_from"} {
		if v, ok := m[field]; !ok || v != "" {
			t.Errorf("install without a target: %s = %v (present %v)", field, v, ok)
		}
	}
	if code, out, _ := h.beads("install"); code != 0 || !strings.HasPrefix(out, "Beads — this host") {
		t.Errorf("header without a target: %d %q", code, out)
	}
	machine(t)
	code, _, errOut := h.beads("install")
	if code != 1 {
		t.Errorf("no method: exit %d", code)
	}
	mustContain(t, "no method", errOut, "https://")
}

func TestBeadsInstallRun(t *testing.T) {
	h := newBeadsHarness(t)
	dir := machine(t, "yay")
	oldExec, oldTTY := installExec, stdinIsTTY
	t.Cleanup(func() { installExec, stdinIsTTY = oldExec, oldTTY })

	// A prompting command with no terminal fails with the command.
	stdinIsTTY = func() bool { return false }
	code, _, errOut := h.beads("install", "--run")
	if code != 1 {
		t.Errorf("no TTY: exit %d", code)
	}
	mustContain(t, "no TTY", errOut, "yay -S beads-bin")
	if _, err := os.Stat(filepath.Join(dir, "yay.args")); err == nil {
		t.Fatal("yay ran without a terminal")
	}

	// --run executes exactly the planned argument vector.
	stdinIsTTY = func() bool { return true }
	var argv []string
	installExec = func(c *exec.Cmd) error { argv = c.Args; return nil }
	if code, _, errOut := h.beads("install", "--run"); code != 0 {
		t.Fatalf("run: %d %s", code, errOut)
	}
	if want := []string{"yay", "-S", "beads-bin"}; !reflect.DeepEqual(argv, want) {
		t.Errorf("argv = %q, want %q", argv, want)
	}
	// And against the fake executable for real.
	installExec = nil
	if code, _, errOut := h.beads("install", "--viewer", "--run"); code != 0 {
		t.Fatalf("run: %d %s", code, errOut)
	}
	got, err := os.ReadFile(filepath.Join(dir, "yay.args"))
	if err != nil || string(got) != "-S\nbeads-viewer-bin\n" {
		t.Errorf("yay got %q, %v", got, err)
	}
}
