package beads_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
)

// tempDir is t.TempDir with symlinks resolved, because git answers real
// paths.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// bd emits two different dependency shapes; both must decode.
func TestDependencyDecodesBothShapes(t *testing.T) {
	for _, fixture := range []string{"list.json", "show.json"} {
		var issues []beads.Issue
		if err := json.Unmarshal([]byte(beadstest.Fixture(fixture)), &issues); err != nil {
			t.Fatalf("%s: %v", fixture, err)
		}
		var found bool
		for _, issue := range issues {
			for _, dep := range issue.Dependencies {
				found = true
				if dep.TargetID() != "t-47v" || dep.Kind() != "blocks" {
					t.Errorf("%s: dependency = %q %q, want t-47v blocks", fixture, dep.TargetID(), dep.Kind())
				}
			}
		}
		if !found {
			t.Errorf("%s: no dependency decoded", fixture)
		}
	}
}

func TestRunnerCommands(t *testing.T) {
	fake := beadstest.New(t)
	dir := tempDir(t)
	beadsDir := beadstest.Workspace(t, dir, "t")
	ws := beads.Workspace{Dir: dir, BeadsDir: beadsDir}
	ctx := context.Background()
	// An inherited override must never redirect a call.
	r := beads.Runner{Env: append(os.Environ(), "BEADS_DIR=/elsewhere", "BD_DB=/elsewhere/db")}

	list, err := r.List(ctx, ws, beads.ListFilter{Status: "open", Priority: "P1", Labels: []string{"a", "b"}, Assignee: "-x", Limit: -1, All: true})
	if err != nil || len(list) != 2 || list[0].ID != "t-47v" || list[0].CreatedAt == nil {
		t.Fatalf("List = %+v, %v", list, err)
	}
	if _, err := r.Ready(ctx, ws, beads.ListFilter{Status: "open", Limit: 3}); err != nil {
		t.Fatal(err)
	}
	if issue, err := r.Show(ctx, ws, "t-2f0"); err != nil || issue.ID != "t-2f0" {
		t.Fatalf("Show = %+v, %v", issue, err)
	}
	if issue, err := r.Create(ctx, ws, beads.CreateSpec{Title: "-dash; rm -rf /", Description: "d", Type: "bug", Priority: "2", Labels: []string{"a", "b"}, Deps: []string{"t-1", "discovered-from:t-2"}}, ""); err != nil || issue.ID != "t-47v" {
		t.Fatalf("Create = %+v, %v", issue, err)
	}
	if _, err := r.Claim(ctx, ws, "t-47v", beads.Actor); err != nil {
		t.Fatal(err)
	}
	if closed, err := r.Close(ctx, ws, "t-47v", "done; commit abc", beads.Actor, false); err != nil || closed.CloseReason != "done; commit abc" {
		t.Fatalf("Close = %+v, %v", closed, err)
	}
	if c, err := r.Comment(ctx, ws, "t-47v", "--dash body\nline two", beads.Actor); err != nil || c.IssueID != "t-47v" {
		t.Fatalf("Comment = %+v, %v", c, err)
	}
	if err := r.DepAdd(ctx, ws, "t-2f0", "t-47v", "blocks"); err != nil {
		t.Fatal(err)
	}
	if err := r.DepRemove(ctx, ws, "t-2f0", "t-47v"); err != nil {
		t.Fatal(err)
	}
	if s, err := r.Status(ctx, ws); err != nil || s.TotalIssues != 2 || s.InProgressIssues != 1 {
		t.Fatalf("Status = %+v, %v", s, err)
	}

	want := []string{
		"list --status=open --priority=1 --label=a --label=b --assignee=-x --limit=0 --all --json",
		"ready --limit=3 --json",
		"show --id=t-2f0 --include-comments --json",
		"create --title=-dash; rm -rf / --description=d --type=bug --priority=2 --labels=a,b --deps=t-1,discovered-from:t-2 --json",
		"update t-47v --status=in_progress --assignee=singularity --actor=singularity --json",
		"close t-47v --reason=done; commit abc --actor=singularity --json",
		"comment t-47v --stdin --actor=singularity --json",
		"dep add t-2f0 t-47v --type=blocks --json",
		"dep remove t-2f0 t-47v --json",
		"status --json",
	}
	calls := fake.Calls()
	if len(calls) != len(want) {
		t.Fatalf("calls = %d, want %d: %+v", len(calls), len(want), calls)
	}
	for i, c := range calls {
		if got := strings.Join(c.Args, " "); got != want[i] {
			t.Errorf("call %d argv = %q, want %q", i, got, want[i])
		}
		if c.BeadsDir != beadsDir || c.Cwd != dir {
			t.Errorf("call %d ran in %q with BEADS_DIR=%q, want %q %q", i, c.Cwd, c.BeadsDir, dir, beadsDir)
		}
	}
	if got := calls[6].Stdin; got != "--dash body\nline two" {
		t.Errorf("comment stdin = %q", got)
	}
}

func TestRunnerRejectsBadIDs(t *testing.T) {
	fake := beadstest.New(t)
	r := beads.Runner{}
	for _, id := range []string{"", "-x", "--force", "a b", "a;b", "../x"} {
		if _, err := r.Show(context.Background(), beads.Workspace{}, id); !errors.Is(err, beads.ErrIssueNotFound) {
			t.Errorf("Show(%q) err = %v, want a refusal", id, err)
		}
	}
	if n := len(fake.Calls()); n != 0 {
		t.Errorf("bd ran %d times for invalid ids", n)
	}
}

func TestRunnerErrors(t *testing.T) {
	fake := beadstest.New(t)
	dir := tempDir(t)
	ws := beads.Workspace{Dir: dir, BeadsDir: beadstest.Workspace(t, dir, "t")}
	ctx, r := context.Background(), beads.Runner{}

	fake.Fail("show", 1, beadstest.Fixture("show_missing.json"), beadstest.Fixture("show_missing.err"))
	if _, err := r.Show(ctx, ws, "t-zzz"); !errors.Is(err, beads.ErrIssueNotFound) {
		t.Errorf("missing issue err = %v", err)
	}
	fake.Fail("list", 1, "", beadstest.Fixture("list_none.err"))
	if _, err := r.List(ctx, ws, beads.ListFilter{}); !errors.Is(err, beads.ErrNotInitialized) {
		t.Errorf("no database err = %v", err)
	}
	// Anything else passes bd's stderr through.
	fake.Fail("update", 1, beadstest.Fixture("update_refused.json"), beadstest.Fixture("update_refused.err"))
	_, err := r.Claim(ctx, ws, "t-2f0", beads.Actor)
	var bdErr *beads.BdError
	if !errors.As(err, &bdErr) || bdErr.ExitCode != 1 || !strings.Contains(err.Error(), `held by "bob"`) {
		t.Errorf("refused claim err = %v", err)
	}
	// Another failure that mentions "not found" is not a missing issue:
	// the lifecycle gives up on those.
	fake.Fail("update", 1, "", "Error: issue tracker config file not found")
	if _, err := r.Claim(ctx, ws, "t-2f0", beads.Actor); errors.Is(err, beads.ErrIssueNotFound) || !errors.As(err, &bdErr) {
		t.Errorf("unrelated failure err = %v", err)
	}
	fake.Set("status", "this is not json")
	if _, err := r.Status(ctx, ws); !errors.As(err, &bdErr) {
		t.Errorf("garbage output err = %v", err)
	}
}

func TestNotInstalled(t *testing.T) {
	beadstest.NoBd(t)
	r := beads.Runner{}
	if _, err := r.List(context.Background(), beads.Workspace{}, beads.ListFilter{}); !errors.Is(err, beads.ErrNotInstalled) {
		t.Errorf("err = %v, want ErrNotInstalled", err)
	}
	if state, _ := r.Probe(context.Background(), nil); state != beads.StateNotInstalled {
		t.Errorf("state = %s", state)
	}
}

func TestProbe(t *testing.T) {
	beadstest.New(t)
	ctx, r := context.Background(), beads.Runner{}
	if state, ws := r.Probe(ctx, nil); state != beads.StateNotInitialized || ws != nil {
		t.Errorf("no candidates: %s %v", state, ws)
	}
	a, b := tempDir(t), tempDir(t)
	good := beads.Workspace{Dir: a, BeadsDir: beadstest.Workspace(t, a, "api")}
	// A clone that has only the committed .beads/config.yaml: `bd where`
	// succeeds and names no database.
	empty := beads.Workspace{Dir: b, BeadsDir: beadstest.Workspace(t, b, "web")}
	if err := os.WriteFile(filepath.Join(empty.BeadsDir, "fake.where.out"), []byte(`{"path":"x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	state, ws := r.Probe(ctx, []beads.Workspace{empty, good})
	if state != beads.StateReady || len(ws) != 1 || ws[0].Prefix != "api" {
		t.Errorf("probe = %s %+v", state, ws)
	}
}

func TestAgentParagraph(t *testing.T) {
	got := beads.AgentParagraph("proj-x", "/code/x/.beads")
	want := "## Issue tracking: beads\n\n" +
		"This repository (project `proj-x`) tracks work in beads, at `/code/x/.beads`. Run `bd prime` to learn the workflow. " +
		"File follow-up work you discover with `bd create` (add `--deps discovered-from:<id>` when it came from a bead you were given) instead of leaving TODO comments. " +
		"If `bd where` does not show `/code/x/.beads`, prefix your bd commands with `BEADS_DIR=/code/x/.beads`. " +
		"Do not close or reassign a bead you were given: singularity closes it when the work is accepted."
	if got != want {
		t.Errorf("paragraph =\n%s\nwant\n%s", got, want)
	}
	bare := beads.AgentParagraph("", "/r/.beads", "/r2/.beads")
	if strings.Contains(bare, "(project") || !strings.Contains(bare, "`/r2/.beads`") {
		t.Errorf("bare paragraph = %s", bare)
	}
}
