package main

// `feature flow` and `feature wait`: a partial flow, its marks, the one live
// flow per run, and the refusals.

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

func decodeJSON(t *testing.T, data string, out any) {
	t.Helper()
	if err := json.Unmarshal([]byte(data), out); err != nil {
		t.Fatalf("%v:\n%s", err, data)
	}
}

// smallFeature is an epic with a chain a, b, c, and d on its own.
func smallFeature() []beads.Issue {
	child := dependsOn("parent-child", "px-e1")
	accept := func(text string) func(*beads.Issue) {
		return func(i *beads.Issue) { i.AcceptanceCriteria = text }
	}
	return []beads.Issue{
		testIssue("px-e1", "epic", "Export reports"),
		testIssue("px-e1.1", "task", "Migration", child, dependsOn("blocks", "px-d1"), accept("the table exists")),
		testIssue("px-e1.2", "task", "Repository", child, dependsOn("blocks", "px-e1.1")),
		testIssue("px-e1.3", "task", "Endpoint", child, dependsOn("blocks", "px-e1.2")),
		testIssue("px-e1.4", "task", "Docs", child),
		testIssue("px-d1", "decision", "Delimiter", func(i *beads.Issue) {
			i.Status, i.CloseReason = "closed", "semicolon"
		}),
	}
}

func startSmall(t *testing.T, args ...string) *featureHarness {
	t.Helper()
	h := newFlowHarness(t, newFeatureHarness(t, smallFeature()...))
	h.start(args...)
	return h
}

// A flow for two beads that the reviewer accepts without an attempt at one:
// the other is marked done on the branch, and that one is ready again.
func TestFeaturePartialFlow(t *testing.T) {
	h := startSmall(t, "--rules-file", rulesFile(t, "Run make test.\n"))
	var raw map[string]any
	h.featureJSON(&raw, "flow", "--run", "fr1", "--beads", "px-e1.1,px-e1.2", "--beads", "px-e1.1",
		"--prompt", "Mind the indexes.", "--max-rounds", "2", "--review-prompt", "Check the SQL.")
	if raw["id"] != "f1" || raw["run_id"] != "fr1" || raw["project"] != "proj-x" || raw["beads_dir"] != h.beadsDir ||
		raw["resolved_from"] != "flag" || raw["bead_id"] != nil || raw["max_rounds"] != 2.0 ||
		raw["title"] != "fr1: px-e1.1, px-e1.2" || raw["review_goal"] != "Check the SQL." {
		t.Fatalf("flow = %v", raw)
	}
	f := h.getFlow("f1")
	run, _ := h.runs.Get("fr1")
	if f.WorkDir != run.WorkflowDir || !slices.Equal(f.BeadIDs, []string{"px-e1.1", "px-e1.2"}) ||
		f.BeadHeads["api"] == "" || f.BeadHeads["web"] == "" {
		t.Errorf("flow record = %+v", f)
	}
	mustContain(t, "goal", f.Goal,
		`Feature run fr1 — branch `+exportBranch+` — target px-e1 "Export reports".`,
		"This flow implements 2 beads.", "# Bead px-e1.1", "the table exists",
		"- px-d1 (blocks, closed)\n  Decided: semicolon", "# Bead px-e1.2",
		"## Not in this flow\n\nThe other beads of the feature are done elsewhere (in later flows, or by the run that holds them): px-e1.4 (Docs), px-e1.3 (Endpoint).",
		"## House rules", "Run make test.", "## Extra instructions\n\nMind the indexes.")
	mustNotContain(t, "goal", f.Goal, "Already on this branch", "Uncommitted", "px-e1 (Export")
	for _, id := range f.BeadIDs {
		if got := h.bd.Issue(id).Metadata.String("singl.state"); got != "in_flow" {
			t.Errorf("%s singl.state = %q", id, got)
		}
	}
	res := h.status("fr1")
	if got := states(res); got["px-e1.1"] != "in_flow" || got["px-e1.2"] != "in_flow" || res.Run.State != "active" {
		t.Errorf("in flight: %s %v", res.Run.State, got)
	}
	if len(res.Flows) != 1 || res.Flows[0].ID != "f1" || res.Flows[0].Settled || res.Counts.InFlow != 2 {
		t.Errorf("flows = %+v, counts %+v", res.Flows, res.Counts)
	}

	// One live flow per run.
	h.refused([]string{"flow f1 of feature run fr1 is live", "singl feature wait --run fr1"},
		"flow", "--run", "fr1", "--beads", "px-e1.4")
	if got := h.wait(1, "--timeout", "1"); got.Outcome != "timeout" || !got.TimedOut || got.Flow.ID != "f1" {
		t.Errorf("a live flow: %+v", got.FeatureProgress)
	}

	api := h.worktree("api")
	// px-e1.2 is not attempted.
	h.round("f1", 1, func(task queue.Task) {
		writes := h.writes(filepath.Join("api", "table.sql"))
		writes(task)
	}, verdict("accept", "px-e1.1=met", "px-e1.2=not_attempted"))
	h.await("accept", func() bool { return h.getFlow("f1").CommitTaskID != "" })
	// Accepted, and not committed: still live, and nothing is marked.
	h.sweepBeads()
	h.refused([]string{"flow f1 of feature run fr1 is live"}, "flow", "--run", "fr1", "--beads", "px-e1.4")
	if got := h.wait(1, "--timeout", "1"); got.Outcome != "timeout" {
		t.Errorf("before the commit: %+v", got.FeatureProgress)
	}
	if got := states(h.status("fr1")); got["px-e1.1"] != "in_flow" {
		t.Errorf("before the commit: %v", got)
	}
	h.commitStep("f1", api)
	// Committed, and not written yet: no next flow, and the flow stays.
	h.refused([]string{"what that means for its beads is not written yet"}, "flow", "--run", "fr1", "--beads", "px-e1.4")
	if code, _, errOut := capture(t, func() int { return cmdFlow(t.Context(), "remove", []string{"--id", "f1"}) }); code != 1 ||
		!strings.Contains(errOut, "has not written yet") {
		t.Errorf("remove: %d %s", code, errOut)
	}
	if got := h.wait(1, "--timeout", "1"); got.Outcome != "timeout" || !strings.Contains(got.Reason, "not written yet") {
		t.Errorf("unwritten: %+v", got.FeatureProgress)
	}

	h.sweepBeads()
	head := strings.TrimSpace(gitOut(t, api, "rev-parse", "HEAD"))
	done := h.bd.Issue("px-e1.1")
	if done.Status != "in_progress" || done.Assignee != "singularity" || !slices.Equal(done.Labels, []string{"singl:on-branch"}) ||
		done.Metadata.String("singl.state") != "done_on_branch" || done.Metadata.String("singl.run") != "fr1" ||
		done.Metadata.String("singl.commits") != "api@"+head {
		t.Errorf("px-e1.1 = %s %q %v %v", done.Status, done.Assignee, done.Labels, done.Metadata)
	}
	comments := h.bd.Comments("px-e1.1")
	if len(comments) != 1 || comments[0] != "done on branch `"+exportBranch+"` in feature run fr1 (flow f1), commit `api@"+
		head[:12]+"`; closes when the feature lands" {
		t.Errorf("comments = %q", comments)
	}
	back := h.bd.Issue("px-e1.2")
	if back.Metadata.String("singl.state") != "queued" || len(back.Labels) != 0 || back.Metadata.String("singl.commits") != "" {
		t.Errorf("px-e1.2 = %v %v", back.Labels, back.Metadata)
	}
	if got := h.bd.Comments("px-e1.2"); len(got) != 1 ||
		!strings.Contains(got[0], "flow f1 of feature run fr1 was accepted without an attempt at this bead (the reviewer: about px-e1.2)") {
		t.Errorf("comments = %q", got)
	}

	waited := h.wait(0)
	if waited.Outcome != "idle" || waited.Run.State != "active" || waited.Flow.ID != "f1" || !waited.Flow.Settled ||
		waited.Flow.CommitState != "done" || waited.TimedOut || waited.Next == nil ||
		!slices.Equal(waited.Next.Ready, []string{"px-e1.4", "px-e1.2"}) {
		t.Errorf("wait = %+v next %+v", waited.FeatureProgress, waited.Next)
	}
	res = h.status("fr1")
	if got := states(res); got["px-e1.1"] != "done_on_branch" || got["px-e1.2"] != "ready" || got["px-e1.3"] != "waiting" {
		t.Errorf("states = %v", got)
	}
	for _, b := range res.Beads {
		switch b.ID {
		case "px-e1.1":
			if b.Flow != "f1" || b.Commits["api"] != head || len(b.Commits) != 1 {
				t.Errorf("px-e1.1 in status = %+v", b)
			}
		case "px-e1.2":
			if b.Flow != "" || b.Commits != nil {
				t.Errorf("px-e1.2 in status = %+v", b)
			}
		}
	}
	// A bead that is done on the branch takes no second flow.
	h.refused([]string{"px-e1.1 is done_on_branch"}, "flow", "--run", "fr1", "--beads", "px-e1.1")

	// The next flow needs the done bead only, and its goal says it is there.
	second := h.flow("--beads", "px-e1.2", "--workdir", filepath.Join(res.Run.WorkflowDir, "api"))
	mustContain(t, "goal", second.Goal, "This flow implements 1 bead.",
		"## Already on this branch (do not redo)\n\n- px-e1.1 Migration — api@"+head[:12])
	if second.WorkDir != api || second.Title != "fr1: px-e1.2" {
		t.Errorf("second = %q %q", second.WorkDir, second.Title)
	}
	_, out, _ := h.feature("status", "--run", "fr1")
	mustContain(t, "markdown", out, "Flow f1: accepted, 1 round(s), px-e1.1, px-e1.2 · commit step",
		"Flow f2: ", "· not settled", "· in_flow", "· done_on_branch")
	_, out, _ = capture(t, func() int { return cmdFlow(t.Context(), "show", []string{"--id", "f1"}) })
	mustContain(t, "flow show", out, "Feature run: `fr1` · beads px-e1.1, px-e1.2", "Bead `px-e1.2`: `not_attempted`")
}

// The last flow of an epic's scope makes the run ready to land.
func TestFeatureWholeRun(t *testing.T) {
	h := startSmall(t)
	h.flow("--beads", "px-e1.1,px-e1.2,px-e1.3,px-e1.4")
	api, web := h.worktree("api"), h.worktree("web")
	h.round("f1", 1, func(task queue.Task) {
		h.writes("api/a.txt")(task)
		h.writes("web/b.txt")(task)
	}, verdict("accept", "px-e1.1=met", "px-e1.2=met", "px-e1.3=met", "px-e1.4=met"))
	h.commitStep("f1", api, web)
	h.sweepBeads()
	waited := h.wait(0)
	if waited.Run.State != "ready_to_land" || waited.Outcome != "idle" {
		t.Errorf("wait = %+v", waited.FeatureProgress)
	}
	for _, b := range h.status("fr1").Beads {
		if b.ID != "px-d1" && b.ID != "px-e1" && (b.State != "done_on_branch" || len(b.Commits) != 2) {
			t.Errorf("%s = %s %v", b.ID, b.State, b.Commits)
		}
	}
	if got := h.bd.Issue("px-e1.1").Metadata.String("singl.commits"); !strings.HasPrefix(got, "api@") ||
		!strings.Contains(got, ",web@") {
		t.Errorf("singl.commits = %q", got)
	}
	h.refused([]string{"px-e1.4 is done_on_branch"}, "flow", "--run", "fr1", "--beads", "px-e1.4")
	_, out, _ := h.feature("wait", "--run", "fr1")
	mustContain(t, "markdown", out, "Feature run `fr1`: idle", "Run state: `ready_to_land`", "Flow: `f1` `accepted`")
}

func TestFeatureFlowRefusals(t *testing.T) {
	h := startSmall(t)
	if got := h.wait(0); got.Outcome != "idle" || got.Flow != nil || got.Run.State != "active" {
		t.Errorf("no flow yet: %+v", got.FeatureProgress)
	}
	writes := len(h.bd.Writes())
	for name, tc := range map[string]struct {
		args []string
		code int
		want []string
	}{
		"no run":             {[]string{"flow", "--beads", "px-e1.1"}, 2, []string{"--run is required"}},
		"no beads":           {[]string{"flow", "--run", "fr1"}, 2, []string{"--beads is required"}},
		"empty beads":        {[]string{"flow", "--run", "fr1", "--beads", ""}, 1, []string{"beads required"}},
		"bad bead id":        {[]string{"flow", "--run", "fr1", "--beads", "--x"}, 1, []string{"valid issue id required"}},
		"unknown run":        {[]string{"flow", "--run", "fr9", "--beads", "px-e1.1"}, 1, []string{"not found"}},
		"unknown bead":       {[]string{"flow", "--run", "fr1", "--beads", "px-nope"}, 1, []string{"bead px-nope", "not found"}},
		"max retries":        {[]string{"flow", "--run", "fr1", "--beads", "px-e1.1", "--max-retries", "1"}, 2, []string{"--max-retries"}},
		"no --bead":          {[]string{"flow", "--run", "fr1", "--bead", "px-e1.1"}, 2, nil},
		"too many rounds":    {[]string{"flow", "--run", "fr1", "--beads", "px-e1.1", "--max-rounds", "99"}, 1, []string{"max_rounds"}},
		"outside the run":    {[]string{"flow", "--run", "fr1", "--beads", "px-e1.1", "--workdir", h.api}, 1, []string{"is not in the workflow of feature run fr1"}},
		"another project":    {[]string{"flow", "--run", "fr1", "--beads", "px-e1.1", "--project", "y"}, 1, []string{"belongs to project proj-x"}},
		"the epic target":    {[]string{"flow", "--run", "fr1", "--beads", "px-e1"}, 1, []string{"epic target, which has no flow of its own"}},
		"needs not met":      {[]string{"flow", "--run", "fr1", "--beads", "px-e1.2,px-e1.4"}, 1, []string{"px-e1.2 needs px-e1.1 (blocks), which is neither done nor in --beads"}},
		"a closed decision":  {[]string{"flow", "--run", "fr1", "--beads", "px-d1"}, 1, []string{"px-d1 is closed"}},
		"wait: no run":       {[]string{"wait"}, 2, []string{"--run is required"}},
		"wait: bad interval": {[]string{"wait", "--run", "fr1", "--interval", "0"}, 2, nil},
		"wait: unknown run":  {[]string{"wait", "--run", "fr9"}, 1, []string{"not found"}},
	} {
		code, _, errOut := h.feature(tc.args...)
		if code != tc.code {
			t.Errorf("%s: exit %d, want %d: %s", name, code, tc.code, errOut)
		}
		mustContain(t, name, errOut, tc.want...)
	}
	if flows, _ := h.flows.List(nil); len(flows) != 0 || len(h.bd.Writes()) != writes {
		t.Errorf("a refusal started or wrote something: %v %v", flows, h.bd.Writes()[writes:])
	}

	// A cycle refuses every flow until it is fixed.
	h.bd.Change("px-e1.1", func(i *beads.Issue) { dependsOn("blocks", "px-e1.2")(i) })
	h.refused([]string{"cannot be computed", "dependency cycle"}, "flow", "--run", "fr1", "--beads", "px-e1.4")
	h.bd.Change("px-e1.1", func(i *beads.Issue) { i.Dependencies = i.Dependencies[:2] })

	// A run that waits takes no flow: every bead says why.
	h.bd.Change("px-d1", func(i *beads.Issue) { i.Status = "open" })
	h.refused([]string{"px-d1 is needs_decision"}, "flow", "--run", "fr1", "--beads", "px-d1")

	if code, _, errOut := h.feature("abandon", "--run", "fr1"); code != 0 {
		t.Fatal(errOut)
	}
	h.refused([]string{"feature run fr1 is abandoned: it takes no flow"}, "flow", "--run", "fr1", "--beads", "px-e1.4")
}

// A step that asks a question ends the wait early.
func TestFeatureWaitForAQuestion(t *testing.T) {
	h := startSmall(t)
	f := h.flow("--beads", "px-e1.4")
	h.await("round 1", func() bool { return len(h.getFlow(f.ID).Rounds) == 1 })
	work := h.getFlow(f.ID).Rounds[0].WorkTaskID
	h.await("work", func() bool { return h.task(work).State == queue.StateRunning })
	h.agents.set(h.task(work).AgentID, "waiting_human", "Semicolon or comma?")
	h.await("the question", func() bool { return h.task(work).State == queue.StateWaitingHuman })

	got := h.wait(1)
	if got.Outcome != "waiting_human" || len(got.Waiting) != 1 || got.Waiting[0].TaskID != work ||
		got.Waiting[0].Question != "Semicolon or comma?" || got.TimedOut || got.Next != nil {
		t.Errorf("wait = %+v", got.FeatureProgress)
	}
	code, out, errOut := h.feature("wait", "--run", "fr1")
	if code != 1 || !strings.Contains(errOut, "waiting for an answer") {
		t.Errorf("exit %d: %s", code, errOut)
	}
	mustContain(t, "markdown", out, "Semicolon or comma?", "singl queue answer --id "+work)
}

// An orphan flow, started just before the daemon died without the run being
// saved, is the run's all the same.
func TestFeatureAdoptsAnOrphanFlow(t *testing.T) {
	h := startSmall(t)
	run, _ := h.runs.Get("fr1")
	f, err := h.flows.Start(service.FlowStartRequest{Goal: "g", WorkDir: run.WorkflowDir, RunID: "fr1",
		BeadIDs: []string{"px-e1.4"}, BeadsDir: run.BeadsDir})
	if err != nil {
		t.Fatal(err)
	}
	h.refused([]string{"flow " + f.ID + " of feature run fr1 is live"}, "flow", "--run", "fr1", "--beads", "px-e1.1")
	if got := states(h.status("fr1")); got["px-e1.4"] != "in_flow" {
		t.Errorf("states = %v", got)
	}
}
