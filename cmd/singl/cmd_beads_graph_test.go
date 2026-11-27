package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
)

// graphHarness answers `bd list` with the graph of section 3.1 of the plan.
func graphHarness(t *testing.T) (h *beadsHarness, beadsDir string) {
	t.Helper()
	h = newBeadsHarness(t)
	beadsDir = beadstest.Workspace(t, h.api, "px")
	h.fake.Set("list", beadstest.Fixture("list_graph.json"))
	return h, beadsDir
}

func TestBeadsGraphTree(t *testing.T) {
	h, beadsDir := graphHarness(t)
	code, out, errOut := h.beads("graph", "--project", "x", "--id", "px-e1")
	if code != 0 || errOut != "" {
		t.Fatalf("graph: %d %q", code, errOut)
	}
	want := `proj-x · px-e1 Export reports (epic) · 10 beads · run: none
Overlaps: px-a4 is held by run fr1 (feat/roles, in_flow)
Decisions open: px-d1

L0  ○ px-a4    P2 task      Role model                         held by run fr1
    ○ px-c9    P2 chore     Upgrade csv library                (outside the epic)
    ◆ px-d1    P1 decision  Decide CSV delimiter and encoding  needs_decision
    ○ px-e1.1  P1 task      Add reports table migration        [migration]
L1  ○ px-e1.2  P2 task      Report repository layer            ← px-e1.1
    ○ px-e1.3  P2 task      CSV writer                         ← px-c9, px-d1
L2  ○ px-e1.4  P1 task      Export API endpoint                ← px-e1.2, px-e1.3
L3  ○ px-e1.5  P2 task      Permission check on export         ← px-a4 [fr1], px-e1.4
    ○ px-e1.6  P3 task      Docs and config flag               ← px-e1.4
L4  ○ px-e1    P1 epic      Export reports                     ← children
`
	if out != want {
		t.Errorf("tree:\n%s\nwant:\n%s", out, want)
	}

	// Read-only: one listing, with the planes bd hides, in the workspace.
	calls := h.fake.CallsTo("list")
	wantArgs := "list --all --include-gates --include-infra --include-templates --include-ephemeral --limit=0 --json"
	if len(calls) != 1 || strings.Join(calls[0].Args, " ") != wantArgs || calls[0].BeadsDir != beadsDir {
		t.Errorf("bd list calls = %+v", calls)
	}
	for _, c := range h.fake.Calls() {
		if !slices.Contains([]string{"list", "where", "--version"}, c.Command()) {
			t.Errorf("graph ran bd %v", c.Args)
		}
	}
}

func keys(m map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func TestBeadsGraphJSON(t *testing.T) {
	h, beadsDir := graphHarness(t)
	m := h.jsonOf("graph", "--project", "proj-x", "--id", "px-e1")
	want := []string{"beads", "beads_dir", "counts", "edges", "layers", "overlaps", "project",
		"resolved_from", "run", "target", "warnings"}
	if got := keys(m); !reflect.DeepEqual(got, want) {
		t.Errorf("keys = %v, want %v", got, want)
	}
	if m["project"] != "proj-x" || m["beads_dir"] != beadsDir || m["resolved_from"] != "flag" ||
		m["target"] != "px-e1" || m["run"] != nil {
		t.Errorf("envelope = %v", m)
	}
	var held map[string]any
	for _, entry := range m["beads"].([]any) {
		bead := entry.(map[string]any)
		wantKeys := []string{"assignee", "held_by", "id", "labels", "layer", "needed_by", "needs",
			"priority", "state", "status", "title", "type", "via"}
		if got := keys(bead); !reflect.DeepEqual(got, wantKeys) {
			t.Fatalf("bead keys = %v", got)
		}
		if bead["id"] == "px-e1.5" {
			held = bead
		}
	}
	if held == nil || held["state"] != "blocked_by_run" || held["layer"] != 3.0 || held["via"] != "child" ||
		!reflect.DeepEqual(held["held_by"], map[string]any{"run": "fr1", "bead": "px-a4"}) {
		t.Errorf("px-e1.5 = %v", held)
	}
	if edge := m["edges"].([]any)[0].(map[string]any); !reflect.DeepEqual(keys(edge), []string{"from", "needs", "type"}) {
		t.Errorf("edge = %v", edge)
	}
	wantCounts := map[string]any{"total": 10.0, "ready": 2.0, "waiting": 5.0, "needs_decision": 1.0,
		"blocked_by_run": 2.0, "closed": 0.0}
	if !reflect.DeepEqual(m["counts"], wantCounts) {
		t.Errorf("counts = %v", m["counts"])
	}
}

func TestBeadsGraphFlags(t *testing.T) {
	h, _ := graphHarness(t)
	h.fake.Set("list", strings.Replace(beadstest.Fixture("list_graph.json"),
		`"title": "Add reports table migration",
    "status": "open",`, `"title": "Add reports table migration",
    "status": "closed",`, 1))

	_, out, _ := h.beads("graph", "--project", "x", "--id", "px-e1")
	mustContain(t, "closed hidden", out, "1 closed bead not shown (--all-states shows them)")
	if strings.Contains(out, "px-e1.1") {
		t.Errorf("a closed bead is shown:\n%s", out)
	}
	_, out, _ = h.beads("graph", "--project", "x", "--id", "px-e1", "--all-states")
	mustContain(t, "all states", out, "✓ px-e1.1", "[migration] closed")
	_, out, _ = h.beads("graph", "--project", "x", "--id", "px-e1.1")
	mustContain(t, "closed target", out, "proj-x · px-e1.1 · 1 bead · run: none", "1 closed bead not shown")

	_, out, _ = h.beads("graph", "--project", "x", "--id", "px-e1", "--depth", "1")
	mustContain(t, "depth", out, "Warning: --depth 1 hides", "px-e1.6")
	if strings.Contains(out, "○ px-c9") {
		t.Errorf("a bead two edges away is shown:\n%s", out)
	}
}

func TestBeadsGraphErrors(t *testing.T) {
	h, _ := graphHarness(t)

	for name, args := range map[string][]string{
		"no id":          {"graph", "--project", "x"},
		"negative depth": {"graph", "--project", "x", "--id", "px-e1", "--depth", "-1"},
		"unknown flag":   {"graph", "--project", "x", "--id", "px-e1", "--nope"},
		"no target":      {"graph", "--id", "px-e1"},
	} {
		if code, _, errOut := h.beads(args...); code != 2 {
			t.Errorf("%s: exit %d: %s", name, code, errOut)
		}
	}
	if calls := h.fake.CallsTo("list"); len(calls) != 0 {
		t.Errorf("a usage error ran bd: %v", calls)
	}

	fails := func(name string, args []string, wants ...string) {
		t.Helper()
		globals.json = true
		defer func() { globals.json = false }()
		code, out, errOut := h.beads(args...)
		if code != 1 || out != "" {
			t.Errorf("%s: exit %d, stdout %q", name, code, out)
		}
		mustContain(t, name, errOut, wants...)
	}
	graph := []string{"graph", "--project", "x", "--id", "px-e1"}
	fails("unknown bead", []string{"graph", "--project", "x", "--id", "px-nope"}, "px-nope", "not found")
	fails("invalid id", []string{"graph", "--project", "x", "--id", "../x"}, "valid issue id required")
	fails("unknown project", []string{"graph", "--project", "zz", "--id", "px-e1"}, "not found")
	fails("not initialised", []string{"graph", "--project", "y", "--id", "px-e1"}, "singl beads init --project proj-y")

	h.fake.Set("list", `[{"id":"px-e1","status":"open","dependencies":[{"depends_on_id":"px-a","type":"blocks"}]},
		{"id":"px-a","status":"open","dependencies":[{"depends_on_id":"px-e1","type":"waits-for"}]}]`)
	fails("cycle", graph, "dependency cycle", "px-a needs px-e1 (waits-for)", "px-e1 needs px-a (blocks)")

	h.fake.Fail("list", 1, "", "Error: the database is on fire")
	fails("bd failure", graph, "the database is on fire")
}

// A repository per workspace: the ID's prefix picks the workspace, and the
// graph stays in it.
func TestBeadsGraphStaysInItsWorkspace(t *testing.T) {
	h := newBeadsHarness(t)
	beadstest.Workspace(t, h.api, "a")
	webBeads := beadstest.Workspace(t, h.web, "w")
	if err := os.WriteFile(filepath.Join(webBeads, "fake.list.out"), []byte(
		`[{"id":"w-1","status":"open","title":"Web","issue_type":"task","dependencies":[{"depends_on_id":"a-1","type":"blocks"}]}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	m := h.jsonOf("graph", "--project", "x", "--id", "w-1")
	if m["beads_dir"] != webBeads || len(m["beads"].([]any)) != 1 {
		t.Errorf("graph = %v", m)
	}
	warnings := m["warnings"].([]any)
	if len(warnings) != 1 || warnings[0].(map[string]any)["code"] != "missing_dependency" {
		t.Errorf("warnings = %v", warnings)
	}
	if calls := h.fake.CallsTo("list"); len(calls) != 1 || calls[0].BeadsDir != webBeads {
		t.Errorf("bd calls = %+v", calls)
	}
}

// realBd is the harness over a really installed bd, in a temp repository
// with its own HOME. run runs bd there and returns its stdout.
func realBd(t *testing.T) (h *beadsHarness, run func(args ...string) string) {
	t.Helper()
	bd, err := exec.LookPath("bd")
	if err != nil {
		t.Skip("bd is not installed")
	}
	path := os.Getenv("PATH")
	h = newBeadsHarness(t)
	t.Setenv("PATH", path) // drop the fake; HOME is the harness's temp one
	t.Setenv("DO_NOT_TRACK", "1")
	for _, name := range []string{"BEADS_DIR", "BEADS_DB", "BD_DB"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	if err := os.MkdirAll(os.Getenv("HOME"), 0o700); err != nil {
		t.Fatal(err)
	}
	run = func(args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		cmd := exec.Command(bd, args...)
		cmd.Dir = h.api
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("bd %v: %v\n%s%s", args, err, &stdout, &stderr)
		}
		return stdout.String()
	}
	return h, run
}

// The graph against a really installed bd, through every layer.
func TestBeadsGraphAgainstRealBd(t *testing.T) {
	h, run := realBd(t)
	run("init", "--non-interactive", "--prefix=it", "--skip-agents", "--skip-hooks")
	create := func(id, kind string, extra ...string) {
		run(append([]string{"create", "--id=" + id, "--title=Title " + id, "--type=" + kind}, extra...)...)
	}
	create("it-e", "epic")
	for _, child := range []string{"it-e.1", "it-e.2"} {
		create(child, "task")
		run("dep", "add", child, "it-e", "--type=parent-child")
	}
	create("it-out", "chore")
	create("it-dec", "decision")
	create("it-after", "task")
	run("dep", "add", "it-e.2", "it-e.1")
	run("dep", "add", "it-e.2", "it-dec")
	run("dep", "add", "it-e.1", "it-out")
	run("dep", "add", "it-after", "it-e.2")
	run("update", "it-out", "--status=in_progress", "--assignee=singularity",
		"--set-metadata=singl.run=fr9", "--set-metadata=singl.branch=feat/other", "--set-metadata=singl.state=queued")
	// A gate is a blocker that a plain `bd list --all` hides.
	run("gate", "create", "--type=human", "--blocks=it-e.2")

	m := h.jsonOf("graph", "--project", "x", "--id", "it-e")
	got := map[string]string{}
	gate := ""
	for _, entry := range m["beads"].([]any) {
		bead := entry.(map[string]any)
		id := bead["id"].(string)
		if bead["type"] == "gate" {
			gate, id = id, "gate"
		}
		got[id] = bead["state"].(string)
	}
	want := map[string]string{"it-e": "waiting", "it-e.1": "blocked_by_run", "it-e.2": "waiting",
		"it-out": "blocked_by_run", "it-dec": "needs_decision", "gate": "ready"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("states = %v, want %v (gate %q)", got, want, gate)
	}
	var codes []string
	for _, w := range m["warnings"].([]any) {
		codes = append(codes, w.(map[string]any)["code"].(string))
	}
	slices.Sort(codes)
	if !reflect.DeepEqual(codes, []string{"decision_open", "gate_open"}) {
		t.Errorf("warnings = %v", m["warnings"])
	}
	if overlaps := m["overlaps"].([]any); len(overlaps) != 1 || !reflect.DeepEqual(overlaps[0],
		map[string]any{"bead": "it-out", "run": "fr9", "branch": "feat/other", "state": "queued"}) {
		t.Errorf("overlaps = %v", m["overlaps"])
	}

	if code, _, errOut := h.beads("graph", "--project", "x", "--id", "it-nope"); code != 1 {
		t.Errorf("unknown bead: %d %s", code, errOut)
	}
	// bd itself accepts this loop.
	run("dep", "add", "it-dec", "it-e.2", "--type=waits-for")
	code, _, errOut := h.beads("graph", "--project", "x", "--id", "it-e")
	if code != 1 {
		t.Errorf("cycle: exit %d", code)
	}
	mustContain(t, "real cycle", errOut, "dependency cycle", "it-dec needs it-e.2 (waits-for)", "it-e.2 needs it-dec (blocks)")
}
