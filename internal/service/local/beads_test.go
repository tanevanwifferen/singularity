package local

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// writeProjects writes a project config and loads it. root, when set, is
// every project's configured root.
func writeProjects(t *testing.T, dir string, projects map[string][]string, root string) *project.Loader {
	t.Helper()
	cfg := project.ProjectConfig{Projects: map[string]project.ProjectDef{}}
	for key, repos := range projects {
		def := project.ProjectDef{Name: "Project " + key, Root: root}
		for _, r := range repos {
			def.Repos = append(def.Repos, project.RepoDef{Name: filepath.Base(r), Path: r, DefaultBranch: "main"})
		}
		cfg.Projects[key] = def
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "projects.json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	loader, err := project.NewLoaderFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return loader
}

type beadsEnv struct {
	fake                  *beadstest.Fake
	proj                  *localProjectService
	beads                 *localBeadsService
	root, api, web, other string
	clock                 time.Time
}

// newBeadsEnv is project "x" (api, web) and project "y" (other) over a fake
// bd, with a hand-driven cache clock.
func newBeadsEnv(t *testing.T) *beadsEnv {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(tmp, "home"))
	e := &beadsEnv{fake: beadstest.New(t), root: filepath.Join(tmp, "x"), clock: time.Unix(1_800_000_000, 0)}
	e.api, e.web = filepath.Join(e.root, "api"), filepath.Join(e.root, "web")
	e.other = filepath.Join(tmp, "y", "other")
	for _, dir := range []string{e.api, e.web, e.other} {
		beadstest.GitRepo(t, dir)
	}
	loader := writeProjects(t, tmp, map[string][]string{"x": {e.api, e.web}, "y": {e.other}}, "")
	e.proj = newProjectService(loader, nil)
	e.beads = newBeadsService(e.proj)
	e.proj.beads = e.beads
	e.beads.cache.now = func() time.Time { return e.clock }
	return e
}

func (e *beadsEnv) resolve(t *testing.T, target service.BeadsTarget) *service.BeadsResolution {
	t.Helper()
	res, err := e.beads.Resolve(context.Background(), target)
	if err != nil {
		t.Fatalf("Resolve(%+v): %v", target, err)
	}
	return res
}

func TestBeadsResolveTargets(t *testing.T) {
	e := newBeadsEnv(t)
	ctx := context.Background()
	apiBeads := beadstest.Workspace(t, e.api, "api")

	for _, target := range []service.BeadsTarget{{Project: "proj-x"}, {Project: "x"}, {Repo: e.api}, {Repo: e.web}, {Project: "x", Repo: e.web}} {
		res := e.resolve(t, target)
		if res.Project != "proj-x" || res.State != beads.StateReady || res.Primary().BeadsDir != apiBeads || res.Primary().Repo != "api" {
			t.Errorf("%+v: %+v", target, res)
		}
	}
	if res := e.resolve(t, service.BeadsTarget{Project: "y"}); res.State != beads.StateNotInitialized || len(res.Workspaces) != 0 {
		t.Errorf("y = %+v", res)
	}

	// A worktree outside every project directory is its main repo's
	// project, and so is the workflow directory around it.
	base := t.TempDir()
	wt := filepath.Join(base, "feat", "api")
	beadstest.Git(t, e.api, "worktree", "add", "-q", "-b", "feat", wt)
	beadstest.Workspace(t, wt, "stray")
	for _, path := range []string{wt, filepath.Join(base, "feat")} {
		res, err := e.beads.ResolvePath(ctx, path)
		if err != nil || res.Project != "proj-x" || res.Primary().BeadsDir != apiBeads {
			t.Errorf("%s: %+v, %v", path, res, err)
		}
	}

	// A repository outside every project is itself.
	bare := filepath.Join(t.TempDir(), "bare")
	beadstest.GitRepo(t, bare)
	bareBeads := beadstest.Workspace(t, bare, "b")
	bareWt := filepath.Join(t.TempDir(), "bare-wt")
	beadstest.Git(t, bare, "worktree", "add", "-q", "-b", "w", bareWt)
	res := e.resolve(t, service.BeadsTarget{Repo: bareWt})
	if res.Project != "" || res.Primary().BeadsDir != bareBeads || !strings.HasSuffix(res.Repo, "bare") {
		t.Errorf("bare worktree = %+v", res)
	}

	_, err := e.beads.Resolve(ctx, service.BeadsTarget{Project: "y", Repo: e.api})
	if !errors.Is(err, service.ErrInvalidRequest) || !strings.Contains(err.Error(), "proj-y") || !strings.Contains(err.Error(), "proj-x") {
		t.Errorf("disagreement = %v", err)
	}
	if _, err := e.beads.Resolve(ctx, service.BeadsTarget{Project: "nope"}); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("unknown project = %v", err)
	}
	for _, bad := range []service.BeadsTarget{{}, {Repo: "relative"}, {Repo: "/does/not/exist"}} {
		if _, err := e.beads.Resolve(ctx, bad); !errors.Is(err, service.ErrInvalidRequest) {
			t.Errorf("%+v = %v", bad, err)
		}
	}
}

func TestBeadsNotReadyErrors(t *testing.T) {
	e := newBeadsEnv(t)
	ctx := context.Background()
	_, err := e.beads.List(ctx, service.BeadsTarget{Project: "x"}, service.BeadsListFilter{})
	if !errors.Is(err, service.ErrBeadsNotInitialized) || !strings.Contains(err.Error(), "singl beads init --project proj-x --run") {
		t.Errorf("not initialised = %v", err)
	}
	beadstest.NoBd(t)
	e.beads.cache.clear()
	_, err = e.beads.List(ctx, service.BeadsTarget{Project: "x"}, service.BeadsListFilter{})
	if !errors.Is(err, service.ErrBeadsNotInstalled) || !strings.Contains(err.Error(), "singl beads install") {
		t.Errorf("not installed = %v", err)
	}
}

// Probes are cached per project and dropped by every write, by project
// refresh and update, by a lifecycle write and by age.
func TestBeadsCacheInvalidation(t *testing.T) {
	e := newBeadsEnv(t)
	ctx := context.Background()
	apiBeads := beadstest.Workspace(t, e.api, "api")
	otherBeads := beadstest.Workspace(t, e.other, "oth")
	x := service.BeadsTarget{Project: "proj-x"}

	probes := func(dir string) int {
		n := 0
		for _, c := range e.fake.CallsTo("where") {
			if c.BeadsDir == dir {
				n++
			}
		}
		return n
	}
	e.resolve(t, x)
	e.resolve(t, service.BeadsTarget{Project: "y"})
	e.resolve(t, x)
	if probes(apiBeads) != 1 {
		t.Fatalf("probes = %d, want 1 (cached)", probes(apiBeads))
	}
	// step runs invalidate and asserts that the next resolve probes x
	// again, while y stays cached.
	step := func(name string, invalidate func() error) {
		t.Helper()
		e.resolve(t, x)
		before, otherBefore := probes(apiBeads), probes(otherBeads)
		if err := invalidate(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		// Exactly one new probe: by the action itself (project refresh
		// reports the new state) or by the resolve after it.
		e.resolve(t, x)
		if got := probes(apiBeads) - before; got != 1 {
			t.Errorf("%s: x was probed %d times, want 1", name, got)
		}
		e.resolve(t, service.BeadsTarget{Project: "y"})
		if name != "ttl" && name != "refresh all" && probes(otherBeads) != otherBefore {
			t.Errorf("%s: an unrelated project was dropped too", name)
		}
	}
	step("write", func() error { _, err := e.beads.Comment(ctx, x, "api-1", "hi"); return err })
	step("lifecycle close", func() error { return e.beads.CloseAsDaemon(ctx, apiBeads, "api-1", "r") })
	step("lifecycle comment", func() error { return e.beads.CommentAsDaemon(ctx, apiBeads, "api-1", "c") })
	step("project refresh", func() error { _, err := e.proj.Refresh(ctx, "proj-x"); return err })
	step("project update", func() error { _, err := e.proj.UpdateRepos(ctx, "proj-x", e.root); return err })
	step("beads refresh", func() error { return e.beads.Refresh(ctx, x) })
	step("refresh all", func() error { return e.beads.Refresh(ctx, service.BeadsTarget{}) })
	step("ttl", func() error { e.clock = e.clock.Add(beadsProbeTTL + time.Second); return nil })

	// A read does not invalidate.
	before := probes(apiBeads)
	if _, err := e.beads.List(ctx, x, service.BeadsListFilter{}); err != nil {
		t.Fatal(err)
	}
	e.resolve(t, x)
	if probes(apiBeads) != before {
		t.Error("a read dropped the cache")
	}
}

func TestBeadsCountsCacheAndProjectViews(t *testing.T) {
	e := newBeadsEnv(t)
	ctx := context.Background()
	beadstest.Workspace(t, e.api, "api")

	info, err := e.proj.Info(ctx, "proj-x")
	if err != nil {
		t.Fatal(err)
	}
	if info.Beads == nil || info.Beads.State != beads.StateReady || info.Beads.Counts == nil || info.Beads.Counts.InProgress != 1 {
		t.Fatalf("info beads = %+v", info.Beads)
	}
	status, err := e.proj.Status(ctx, "proj-x")
	if err != nil || status.Beads == nil || status.Beads.Prefix != "api" {
		t.Fatalf("status beads = %+v, %v", status.Beads, err)
	}
	if n := len(e.fake.CallsTo("status")); n != 1 {
		t.Errorf("bd status ran %d times, want 1 (cached)", n)
	}
	// Agents write with raw bd, so counts age quickly.
	e.clock = e.clock.Add(beadsCountsTTL + time.Second)
	if _, err := e.proj.Info(ctx, "proj-x"); err != nil {
		t.Fatal(err)
	}
	if n := len(e.fake.CallsTo("status")); n != 2 {
		t.Errorf("bd status ran %d times after the TTL, want 2", n)
	}

	states, err := e.beads.States(ctx)
	if err != nil || len(states) != 2 {
		t.Fatalf("states = %+v, %v", states, err)
	}
	if states[0].Project != "proj-x" || states[0].State != beads.StateReady ||
		states[1].Project != "proj-y" || states[1].State != beads.StateNotInitialized || states[1].Counts != nil {
		t.Errorf("states = %+v", states)
	}
}

// A `bd init` done behind the daemon's back is seen by the next command,
// without waiting for the cache to age.
func TestBeadsNotReadyIsProbedAgain(t *testing.T) {
	e := newBeadsEnv(t)
	x := service.BeadsTarget{Project: "x"}
	e.resolve(t, x)
	beadstest.Workspace(t, e.api, "api")
	if _, err := e.beads.List(context.Background(), x, service.BeadsListFilter{}); err != nil {
		t.Errorf("list after an external init: %v", err)
	}
}

// A probe that was already running when the cache was dropped must not put
// its older answer back.
func TestBeadsCacheDropDuringProbe(t *testing.T) {
	c := newBeadsCache()
	c.probe("k", func() (beads.State, []beads.Workspace) {
		c.invalidate("k")
		return beads.StateNotInitialized, nil
	})
	state, _ := c.probe("k", func() (beads.State, []beads.Workspace) { return beads.StateReady, nil })
	if state != beads.StateReady {
		t.Errorf("state = %s: the stale probe was cached", state)
	}
}
