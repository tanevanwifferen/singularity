package flow

import (
	"encoding/json"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
)

// fixtureIssue is the single issue of a captured `bd show --json`.
func fixtureIssue(t *testing.T, name string) *beads.Issue {
	t.Helper()
	var issues []beads.Issue
	if err := json.Unmarshal([]byte(beadstest.Fixture(name)), &issues); err != nil {
		t.Fatal(err)
	}
	return &issues[0]
}

func TestGoalFromBead(t *testing.T) {
	title, goal := GoalFromBead(fixtureIssue(t, "show_comments.json"))
	if title != "t-47v: First issue" {
		t.Errorf("title = %q", title)
	}
	want := "Bead: t-47v\nTitle: First issue\nType: task  Priority: P1\n\n" +
		"Do the first thing\n\n" +
		"## Acceptance criteria\n\nIt works\n\n" +
		"## Design\n\nKeep it small\n\n" +
		"## Notes\n\nA note"
	if goal != want {
		t.Errorf("goal =\n%s\nwant\n%s", goal, want)
	}
}

// `bd show` embeds the depended-on issue; its ID is what the goal carries.
// Sections the bead does not have are left out.
func TestGoalFromBeadDependencies(t *testing.T) {
	_, goal := GoalFromBead(fixtureIssue(t, "show.json"))
	if !strings.Contains(goal, "## Depends on\n\n- t-47v (blocks, open)") {
		t.Errorf("goal lacks the dependency:\n%s", goal)
	}
	for _, absent := range []string{"## Acceptance criteria", "## Design", "## Notes"} {
		if strings.Contains(goal, absent) {
			t.Errorf("goal has an empty section %q:\n%s", absent, goal)
		}
	}
}

func TestGoalFromBeadAndAppendInstructions(t *testing.T) {
	if title, goal := GoalFromBead(nil); title != "" || goal != "" {
		t.Errorf("nil bead: %q %q", title, goal)
	}
	if got := AppendInstructions("goal\n", ""); got != "goal\n" {
		t.Errorf("empty extra changed the goal: %q", got)
	}
	if got := AppendInstructions("goal\n", "be careful"); got != "goal\n\n## Additional instructions\n\nbe careful" {
		t.Errorf("appended = %q", got)
	}
}

// An accept records which task is its commit step: the bead lifecycle waits
// for that task. It is still not a step of the flow.
func TestAcceptRecordsCommitTask(t *testing.T) {
	m, q := newDriven(t)
	req := startReq(t)
	req.BeadID, req.BeadsDir = "t-1", "/code/x/.beads"
	f, err := m.Start(req)
	if err != nil {
		t.Fatal(err)
	}
	m.tick()
	finishSteps(t, m, q, f.ID)
	writeVerdict(t, m, f.ID, 1, 1, `{"verdict":"accept","summary":"ok","findings":[]}`)
	m.tick()

	got, err := m.Get(f.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateAccepted || got.CommitTaskID == "" {
		t.Fatalf("state=%s commit task=%q", got.State, got.CommitTaskID)
	}
	task, err := q.Get(got.CommitTaskID)
	if err != nil || !strings.Contains(task.Title, "commit") {
		t.Errorf("commit task = %+v, %v", task, err)
	}
	for _, id := range recordedTaskIDs(&got) {
		if id == got.CommitTaskID {
			t.Error("the commit task must not become a step of the flow")
		}
	}

	// The bead fields and the sync mark survive a restart.
	if err := m.MarkBeadSynced(f.ID, "accepted:x"); err != nil {
		t.Fatal(err)
	}
	restarted := NewManager(q, m.store)
	restarted.Restore()
	again, err := restarted.Get(f.ID)
	if err != nil {
		t.Fatal(err)
	}
	if again.BeadID != "t-1" || again.BeadsDir != "/code/x/.beads" ||
		again.CommitTaskID != got.CommitTaskID || again.BeadSynced != "accepted:x" {
		t.Errorf("restored = %+v", again)
	}
	if err := m.MarkBeadSynced("f999", "x"); err == nil {
		t.Error("marking an unknown flow must fail")
	}
}

func TestValidateStart(t *testing.T) {
	good := startReq(t)
	if err := ValidateStart(good); err != nil {
		t.Fatal(err)
	}
	bad := good
	bad.WorkDir = "/definitely/not/here"
	if err := ValidateStart(bad); err == nil {
		t.Error("missing work dir accepted")
	}
	bad = good
	bad.Opts.UseWorktree = true
	if err := ValidateStart(bad); err == nil {
		t.Error("use_worktree accepted")
	}
	bad = good
	bad.MaxRounds = 99
	if err := ValidateStart(bad); err == nil {
		t.Error("99 rounds accepted")
	}
}
