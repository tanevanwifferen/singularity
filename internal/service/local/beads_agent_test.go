package local

// What an agent the daemon spawns is given, and the proof that its bd then
// reaches the right database.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
	"gitlab.com/tanevanwifferen1/singularity/internal/engine"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// The paragraph is appended only when the work directory's beads are ready,
// and it names the project and the absolute beads directory.
func TestAgentContextOnlyWhenReady(t *testing.T) {
	ctx := context.Background()
	env := newBeadsEnv(t)

	// Not initialised: nothing at all.
	if p, e := env.beads.AgentContext(ctx, env.api, ""); p != "" || e != nil {
		t.Errorf("not initialised: %q %v", p, e)
	}

	apiBeads := beadstest.Workspace(t, env.api, "api")
	env.beads.cache.clear()
	paragraph, vars := env.beads.AgentContext(ctx, env.api, "")
	if paragraph != beads.AgentParagraph("proj-x", apiBeads) {
		t.Errorf("paragraph = %q", paragraph)
	}
	if !strings.Contains(paragraph, "`proj-x`") || !strings.Contains(paragraph, apiBeads) {
		t.Errorf("paragraph lacks project or directory: %q", paragraph)
	}
	if len(vars) != 1 || vars[0] != "BEADS_DIR="+apiBeads {
		t.Errorf("env = %v", vars)
	}

	// Each repo of a per-repo project gets its own workspace.
	webBeads := beadstest.Workspace(t, env.web, "web")
	env.beads.cache.clear()
	if _, vars := env.beads.AgentContext(ctx, env.web, ""); len(vars) != 1 || vars[0] != "BEADS_DIR="+webBeads {
		t.Errorf("web env = %v", vars)
	}
	// A workflow directory spanning both is told about both, and pinned to
	// neither: bd picks by the worktree it runs in.
	base := t.TempDir()
	beadstest.Git(t, env.api, "worktree", "add", "-q", "-b", "feat", filepath.Join(base, "api"))
	beadstest.Git(t, env.web, "worktree", "add", "-q", "-b", "feat", filepath.Join(base, "web"))
	paragraph, vars = env.beads.AgentContext(ctx, base, "")
	if vars != nil {
		t.Errorf("workflow dir was pinned to one workspace: %v", vars)
	}
	if paragraph != beads.SpanningAgentParagraph("proj-x", []string{apiBeads, webBeads}) {
		t.Errorf("workflow dir paragraph: %q", paragraph)
	}
	// Work on a bead is pinned to the bead's workspace, whichever repo is
	// listed first, and wherever the agent starts.
	for _, dir := range []string{base, filepath.Join(base, "api")} {
		paragraph, vars = env.beads.AgentContext(ctx, dir, webBeads)
		if len(vars) != 1 || vars[0] != "BEADS_DIR="+webBeads {
			t.Errorf("bead work in %s: env = %v", dir, vars)
		}
		if paragraph != beads.AgentParagraph("proj-x", webBeads, apiBeads) {
			t.Errorf("bead work in %s: paragraph = %q", dir, paragraph)
		}
	}

	// A directory with no beads, and a machine with no bd.
	plain := t.TempDir()
	if p, e := env.beads.AgentContext(ctx, plain, ""); p != "" || e != nil {
		t.Errorf("plain dir: %q %v", p, e)
	}
	beadstest.NoBd(t)
	env.beads.cache.clear()
	env.beads.version.clear()
	if p, e := env.beads.AgentContext(ctx, env.api, ""); p != "" || e != nil {
		t.Errorf("no bd: %q %v", p, e)
	}
	if p, e := env.beads.AgentContext(ctx, env.api, apiBeads); p != "" || e != nil {
		t.Errorf("no bd, bead work: %q %v", p, e)
	}
}

// shellBackend is an engine backend whose "agent" is a shell script, so a
// test sees exactly the environment and directory a spawned agent gets.
type shellBackend struct {
	engine.Backend // the claude backend, for everything not overridden
	script         string
}

func (b shellBackend) Binary() string                              { return "sh" }
func (b shellBackend) Args(string, string, int, []string) []string { return []string{"-c", b.script} }
func (b shellBackend) PostStartCommands(string) [][]byte           { return nil }
func (b shellBackend) InitialInput(task, _ string) ([]byte, error) {
	return []byte(task + "\n"), nil
}
func (b shellBackend) ParseEvent(line []byte) ([]*engine.BackendEvent, error) {
	return []*engine.BackendEvent{{Kind: engine.BackendText, Content: string(line)}}, nil
}

// spawnThroughDaemon runs a queued task the way the daemon does — the real
// engine, the queue's engine runner and the beads decorator — and returns
// what the agent printed.
func spawnThroughDaemon(t *testing.T, svc *localBeadsService, workDir, script string) string {
	t.Helper()
	eng := engine.New(2)
	eng.SetDefaultBackend(shellBackend{Backend: engine.NewClaudeBackend(), script: script})
	t.Cleanup(eng.Shutdown)
	runner := queue.NewEngineRunner(eng)
	runner.SetTaskDecorator(func(ctx context.Context, task queue.Task) (string, []string) {
		return svc.AgentContext(ctx, task.WorkDir, task.BeadsDir)
	})
	off := false
	id, err := runner.StartTask(context.Background(), queue.Task{
		ID: "t1", Title: "probe", Prompt: "do it", WorkDir: workDir,
		Opts: queue.TaskOptions{SmartRoute: &off},
	})
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	select {
	case <-eng.GetAgent(id).Done():
	case <-time.After(60 * time.Second):
		t.Fatal("agent did not finish")
	}
	// The output readers may still be draining when the process exits.
	var out strings.Builder
	deadline := time.Now().Add(5 * time.Second)
	for {
		out.Reset()
		entries, err := eng.GetOutputEntries(id, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			out.WriteString(e.Content + "\n")
		}
		if strings.Contains(out.String(), "END-OF-AGENT") || time.Now().After(deadline) {
			return out.String()
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The spawned agent gets BEADS_DIR and the paragraph, through the daemon's
// spawn path (fake bd).
func TestSpawnPathCarriesBeads(t *testing.T) {
	env := newBeadsEnv(t)
	apiBeads := beadstest.Workspace(t, env.api, "api")
	t.Setenv("BEADS_DIR", "/inherited/from/the/daemon")
	out := spawnThroughDaemon(t, env.beads, env.api, `read first; echo "dir=$BEADS_DIR"; echo END-OF-AGENT`)
	if !strings.Contains(out, "dir="+apiBeads) {
		t.Errorf("agent environment:\n%s", out)
	}
	if !strings.Contains(out, "## Issue tracking: beads") {
		t.Errorf("the logged prompt lacks the beads paragraph:\n%s", out)
	}
}

// realBd sets up a throwaway beads repository with the real bd. It skips
// when bd is not installed.
func realBd(t *testing.T, dir, prefix, title string) {
	t.Helper()
	bd, err := exec.LookPath("bd")
	if err != nil {
		t.Skip("bd is not on PATH")
	}
	run := func(args ...string) {
		cmd := exec.Command(bd, args...)
		cmd.Dir = dir
		cmd.Env = beads.CleanEnv(os.Environ())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("bd %v: %v\n%s", args, err, out)
		}
	}
	run("init", "--prefix="+prefix, "--non-interactive", "--skip-agents", "--skip-hooks")
	run("create", "--title="+title)
}

func listedTitles(t *testing.T, out string) string {
	t.Helper()
	start, end := strings.Index(out, "BEGIN"), strings.Index(out, "END-OF-AGENT")
	if start < 0 || end < start {
		t.Fatalf("no agent listing in:\n%s", out)
	}
	return out[start:end]
}

// `bd` run by an agent in a workflow worktree sees the main repository's
// issues. With the real bd.
func TestRealBdFromAWorktree(t *testing.T) {
	if _, err := exec.LookPath("bd"); err != nil {
		t.Skip("bd is not on PATH")
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(tmp, "home"))
	repo := filepath.Join(tmp, "repo")
	beadstest.GitRepo(t, repo)
	realBd(t, repo, "wt", "seen-from-the-worktree")
	worktree := filepath.Join(tmp, "workflows", "feat", "repo")
	beadstest.Git(t, repo, "worktree", "add", "-q", "-b", "feat", worktree)

	const script = `echo BEGIN; bd list --json | tr -d '\n'; echo; echo END-OF-AGENT`
	svc := newBeadsService(newProjectService(nil, nil))

	// On its own: bd finds the main repository from a worktree.
	cmd := exec.Command("sh", "-c", script)
	cmd.Dir = worktree
	cmd.Env = beads.CleanEnv(os.Environ())
	raw, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(raw), "seen-from-the-worktree") {
		t.Fatalf("bare bd in the worktree: %v\n%s", err, raw)
	}
	// And through the daemon's spawn path.
	out := listedTitles(t, spawnThroughDaemon(t, svc, worktree, script))
	var issues []beads.Issue
	if err := json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(out, "BEGIN"))), &issues); err != nil {
		t.Fatalf("agent output is not bd's JSON: %v\n%s", err, out)
	}
	if len(issues) != 1 || issues[0].Title != "seen-from-the-worktree" {
		t.Errorf("issues = %+v", issues)
	}
}

// A project whose .beads sits at a root ABOVE its repositories: bd cannot
// find it from a repository below, so the daemon's BEADS_DIR is what makes
// it reachable. With the real bd.
func TestRealBdProjectRootNeedsBeadsDir(t *testing.T) {
	if _, err := exec.LookPath("bd"); err != nil {
		t.Skip("bd is not on PATH")
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(tmp, "home"))
	root := filepath.Join(tmp, "proj")
	beadstest.GitRepo(t, root)
	realBd(t, root, "root", "seen-from-the-sub-repo")
	// The root stops being a git repository, as a plain project folder is.
	if err := os.RemoveAll(filepath.Join(root, ".git")); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "api")
	beadstest.GitRepo(t, sub)
	svc := newBeadsService(newProjectService(writeProjects(t, tmp, map[string][]string{"p": {sub}}, root), nil))

	// On its own, bd does not see a .beads above the repository.
	bare := exec.Command("bd", "list", "--json")
	bare.Dir = sub
	bare.Env = beads.CleanEnv(os.Environ())
	if raw, err := bare.CombinedOutput(); err == nil {
		t.Errorf("bd found the parent workspace by itself, so this test proves nothing: %s", raw)
	}

	const script = `echo BEGIN; bd list --json 2>&1 | tr -d '\n'; echo; echo END-OF-AGENT`
	out := listedTitles(t, spawnThroughDaemon(t, svc, sub, script))
	if !strings.Contains(out, "seen-from-the-sub-repo") {
		t.Errorf("the agent cannot reach the project's beads:\n%s", out)
	}
}

// With the real bd: it refuses to close a blocked issue. lookupBead refuses
// such a bead up front, and a blocker added during the work is recognised as
// a refusal when the daemon tries to close.
func TestRealBdBlockedBead(t *testing.T) {
	if _, err := exec.LookPath("bd"); err != nil {
		t.Skip("bd is not on PATH")
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(tmp, "home"))
	repo := filepath.Join(tmp, "repo")
	beadstest.GitRepo(t, repo)
	realBd(t, repo, "blk", "the work")
	svc := newBeadsService(newProjectService(nil, nil))
	ctx := context.Background()
	target := service.BeadsTarget{Repo: repo}
	listed, err := svc.List(ctx, target, service.BeadsListFilter{})
	if err != nil || len(listed.Issues) != 1 {
		t.Fatalf("list: %+v, %v", listed, err)
	}
	id := listed.Issues[0].ID

	work, err := svc.lookupBead(ctx, repo, "", id)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.claimBead(ctx, work); err != nil {
		t.Fatal(err)
	}
	blocker, err := svc.Create(ctx, target, service.BeadsCreateSpec{Title: "found on the way"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DepAdd(ctx, target, id, blocker.Issue.ID, "blocks"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.lookupBead(ctx, repo, "", id); !errors.Is(err, service.ErrConflict) ||
		!strings.Contains(err.Error(), "blocked by "+blocker.Issue.ID) {
		t.Errorf("lookup of a blocked bead = %v", err)
	}
	err = svc.CloseAsDaemon(ctx, work.ws.BeadsDir, id, "done")
	why, refused := beads.CloseRefusal(err)
	if !refused || !strings.Contains(why, blocker.Issue.ID) {
		t.Fatalf("close of a blocked bead = %v (refusal %v %q)", err, refused, why)
	}
	// The comment the lifecycle posts instead goes through.
	if err := svc.CommentAsDaemon(ctx, work.ws.BeadsDir, id, "left open: "+why); err != nil {
		t.Errorf("comment: %v", err)
	}
}
