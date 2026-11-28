package main

// The feature run tests run the real layers over the test daemon of the beads
// tests, with real git repositories in temp dirs and a stateful fake bd.

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
	"gitlab.com/tanevanwifferen1/singularity/internal/service/local"
)

func TestMain(m *testing.M) {
	beadstest.Main(m)
}

type featureHarness struct {
	*beadsHarness
	bd       *beadstest.Stateful
	beadsDir string
	// stateDir is the daemon's <state-dir>/runs.
	stateDir string
	runs     *featurerun.Registry
	svc      *service.Services
}

// restart gives the daemon new services over a registry loaded from disk, as
// a daemon restart does.
func (h *featureHarness) restart() {
	h.t.Helper()
	store, err := featurerun.NewStore(h.stateDir)
	if err != nil {
		h.t.Fatal(err)
	}
	h.runs = featurerun.NewRegistry(store)
	h.runs.Restore()
	h.svc = h.services(local.WithFeatureRuns(h.runs))
	h.server.SetServices(h.svc)
}

func (h *featureHarness) sweep() {
	h.t.Helper()
	h.svc.Feature.(interface{ SweepFeatureRuns(context.Context) }).SweepFeatureRuns(context.Background())
	// The sweep lands in goroutines of its own (land.auto).
	h.svc.Feature.(interface{ WaitAutoLands() }).WaitAutoLands()
}

func testIssue(id, kind, title string, change ...func(*beads.Issue)) beads.Issue {
	issue := beads.Issue{ID: id, IssueType: kind, Title: title, Status: "open", Priority: 2}
	for _, c := range change {
		c(&issue)
	}
	return issue
}

func dependsOn(kind string, on ...string) func(*beads.Issue) {
	return func(i *beads.Issue) {
		for _, to := range on {
			i.Dependencies = append(i.Dependencies, beads.Dependency{IssueID: i.ID, DependsOnID: to, Type: kind})
		}
	}
}

func holder(status, assignee string, metadata ...string) func(*beads.Issue) {
	return func(i *beads.Issue) {
		i.Status, i.Assignee = status, assignee
		for n := 0; n+1 < len(metadata); n += 2 {
			if i.Metadata == nil {
				i.Metadata = beads.Metadata{}
			}
			i.Metadata[metadata[n]] = metadata[n+1]
		}
	}
}

// exportEpic is the graph of section 3.1 of the plan, with an open bead that
// somebody is assigned to (px-c9), a message and a closed child.
func exportEpic() []beads.Issue {
	child := dependsOn("parent-child", "px-e1")
	blocks := func(on ...string) func(*beads.Issue) { return dependsOn("blocks", on...) }
	return []beads.Issue{
		testIssue("px-e1", "epic", "Export reports"),
		testIssue("px-e1.1", "task", "Add reports table migration", child),
		testIssue("px-e1.2", "task", "Report repository layer", child, blocks("px-e1.1")),
		testIssue("px-e1.3", "task", "CSV writer", child, blocks("px-c9", "px-d1")),
		testIssue("px-e1.4", "task", "Export API endpoint", child, blocks("px-e1.2", "px-e1.3")),
		testIssue("px-e1.5", "task", "Permission check on export", child, blocks("px-e1.4", "px-a4")),
		testIssue("px-e1.6", "task", "Docs and config flag", child, blocks("px-e1.4", "px-m1")),
		testIssue("px-e1.8", "task", "Already there", child, holder("closed", "")),
		testIssue("px-c9", "chore", "Upgrade csv library", holder("open", "alice")),
		testIssue("px-d1", "decision", "Decide CSV delimiter and encoding"),
		testIssue("px-m1", "message", "A note"),
		testIssue("px-a4", "task", "Role model", holder("in_progress", "singularity",
			"singl.run", "fr90", "singl.branch", "feat/roles", "singl.state", "queued")),
		// Outside the graph: it depends on the epic's work.
		testIssue("px-z1", "task", "Later", blocks("px-e1.2")),
	}
}

// claimedAtStart are the beads of exportEpic that a run claims.
var claimedAtStart = []string{"px-c9", "px-e1", "px-e1.1", "px-e1.2", "px-e1.3", "px-e1.4", "px-e1.5", "px-e1.6"}

func newFeatureHarness(t *testing.T, issues ...beads.Issue) *featureHarness {
	t.Helper()
	h := &featureHarness{beadsHarness: newBeadsHarness(t)}
	if len(issues) == 0 {
		issues = exportEpic()
	}
	h.bd = beadstest.NewStateful(t, issues...)
	for _, repo := range []string{h.api, h.web, h.other} {
		beadstest.Git(t, repo, "branch", "-M", "main")
	}
	h.beadsDir = beadstest.Workspace(t, h.api, "px")
	h.stateDir = filepath.Join(t.TempDir(), "runs")
	h.restart()
	return h
}

// feature runs `singl feature <args>`.
func (h *featureHarness) feature(args ...string) (int, string, string) {
	h.t.Helper()
	return capture(h.t, func() int { return cmdFeature(context.Background(), args[0], args[1:]) })
}

// featureJSON runs a verb with --json, wants exit 0 and decodes into out.
func (h *featureHarness) featureJSON(out any, args ...string) {
	h.t.Helper()
	globals.json = true
	defer func() { globals.json = false }()
	code, stdout, stderr := h.feature(args...)
	if code != 0 {
		h.t.Fatalf("feature %v: exit %d: %s", args, code, stderr)
	}
	if err := json.Unmarshal([]byte(stdout), out); err != nil {
		h.t.Fatalf("feature %v: %v\n%s", args, err, stdout)
	}
}

func (h *featureHarness) start(args ...string) featurerun.StartResult {
	h.t.Helper()
	var res featurerun.StartResult
	h.featureJSON(&res, append([]string{"start", "--project", "x", "--target", "px-e1"}, args...)...)
	return res
}

func (h *featureHarness) status(run string) featurerun.StatusResult {
	h.t.Helper()
	var res featurerun.StatusResult
	h.featureJSON(&res, "status", "--run", run)
	return res
}

func states(res featurerun.StatusResult) map[string]string {
	out := map[string]string{}
	for _, b := range res.Beads {
		out[b.ID] = b.State
	}
	return out
}

// assertHeld wants every bead claimed by the run.
func (h *featureHarness) assertHeld(run, branch string, ids ...string) {
	h.t.Helper()
	for _, id := range ids {
		issue := h.bd.Issue(id)
		if issue.Status != "in_progress" || issue.Assignee != "singularity" ||
			issue.Metadata.String("singl.run") != run || issue.Metadata.String("singl.state") != "queued" ||
			issue.Metadata.String("singl.branch") != branch {
			h.t.Errorf("%s is not claimed by %s: %s %q %v", id, run, issue.Status, issue.Assignee, issue.Metadata)
		}
	}
}

// assertAsBefore wants every issue as it is in issues: status, assignee and
// metadata.
func (h *featureHarness) assertAsBefore(issues []beads.Issue) {
	h.t.Helper()
	for _, want := range issues {
		got := h.bd.Issue(want.ID)
		a, _ := json.Marshal([]any{want.Status, want.Assignee, want.Metadata})
		b, _ := json.Marshal([]any{got.Status, got.Assignee, got.Metadata})
		if string(a) != string(b) {
			h.t.Errorf("%s: %s, want %s", want.ID, b, a)
		}
	}
}

func branches(t *testing.T, repo string) string {
	t.Helper()
	return gitOut(t, repo, "branch", "--format=%(refname:short)")
}

func mustNotContain(t *testing.T, label, got string, bad ...string) {
	t.Helper()
	for _, b := range bad {
		if strings.Contains(got, b) {
			t.Errorf("%s contains %q:\n%s", label, b, got)
		}
	}
}

func sameIDs(t *testing.T, label string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %v, want %v", label, got, want)
	}
}
