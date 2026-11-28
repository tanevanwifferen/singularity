package main

// The pre-land hooks of `feature land` (plan sections 3.6 step 4 and 6c):
// their environment, a failure that stops the land with nothing merged,
// and the builtin ordered_prefix on migrations that collide.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
)

func TestFeatureLandHooks(t *testing.T) {
	h := newLandHarness(t)
	out := t.TempDir()
	commitFile(t, h.api, "db/migrations/0001_init.sql", "init\n")
	commitFile(t, h.api, "db/migrations/0002_users.sql", "users\n")
	h.setFeatureRuns(project.FeatureRunsConfig{Check: "true", Land: &project.LandConfig{Hooks: []project.LandHook{
		{Name: "env", Run: `env | grep '^SINGL_' | sort > '` + out + `/env-'"$SINGL_REPO"; ` +
			`cp "$SINGL_ADDED_FILES" '` + out + `/added'; pwd > '` + out + `/pwd'`},
		{Name: "order", Builtin: project.HookOrderedPrefix, Dirs: []string{"db/migrations"}, Repos: []string{"api"}},
	}}, Runtime: &project.RuntimeConfig{Env: map[string]string{"STACK": "px-{run}"}}})
	h.start()
	h.commitIn("fr1", "api", "db/migrations/0003_reports.sql", "reports\n")
	h.commitIn("fr1", "api", "feature.txt", "the feature\n")
	h.markDone("fr1", "px-e1.1", "px-e1.2", "px-e1.3")
	forkPoint := tip(t, h.api, "main")
	run := h.run("fr1")
	wt := run.Repos["api"].Worktree

	dry := h.land(0, "--dry-run")
	if hooks := dry.Repos["api"].Hooks; len(hooks) != 2 || !hooks[0].Planned || hooks[1].Kind != "ordered_prefix" ||
		len(dry.Repos["web"].Hooks) != 0 {
		t.Fatalf("dry run hooks: api %+v, web %+v", hooks, dry.Repos["web"].Hooks)
	}
	if _, err := os.Stat(filepath.Join(out, "pwd")); err == nil {
		t.Fatal("a dry run ran a hook")
	}

	// Another feature landed 0003 on main meanwhile.
	mainBefore := commitFile(t, h.api, "db/migrations/0003_roles.sql", "roles\n")
	res := h.land(1)
	if res.Outcome != featurerun.LandHookFailed || res.State != featurerun.StateLandFailed {
		t.Fatalf("land = %+v", res)
	}
	mustContain(t, "reason", res.Reason, "order in api", "nothing was merged", "feature flow --run fr1 --update")
	hooks := res.Repos["api"].Hooks
	if len(hooks) != 2 || hooks[0].Failed() || !hooks[1].Failed() || hooks[1].Exit != 1 {
		t.Fatalf("hooks = %+v", hooks)
	}
	mustContain(t, "order output", hooks[1].Output, "db/migrations/0003_reports.sql: its number 3 is not above 3",
		"(0003_roles.sql)")
	if tip(t, h.api, "main") != mainBefore || len(h.closes()) != 0 || res.Repos["api"].Merge != nil {
		t.Fatal("a failed hook merged or closed")
	}
	if _, err := os.Stat(filepath.Join(out, "env-web")); err == nil {
		t.Error("a hook ran in web, which has nothing to land")
	}

	// The hook's environment: the run's, and what section 6c names.
	updated := res.Repos["api"].UpdateCommit
	env := readFile(t, filepath.Join(out, "env-api"))
	mustContain(t, "env", env, "SINGL_BASE_COMMIT="+mainBefore, "SINGL_MERGE_BASE="+forkPoint,
		"SINGL_FEATURE_BRANCH="+run.Branch, "SINGL_FEATURE_COMMIT="+updated, "SINGL_REPO=api",
		"SINGL_DEFAULT_BRANCH=main", "SINGL_RUN=fr1", "SINGL_ADDED_FILES=")
	if added := readFile(t, filepath.Join(out, "added")); added != "db/migrations/0003_reports.sql\nfeature.txt\n" {
		t.Errorf("added files = %q", added)
	}
	if pwd := strings.TrimSpace(readFile(t, filepath.Join(out, "pwd"))); pwd != wt {
		t.Errorf("the hook ran in %s, not in the worktree %s", pwd, wt)
	}
	mustContain(t, "markdown", fmtFeatureLand(&res), "hook `order` FAILED (exit 1)", "0003_reports.sql")

	// The fix, as an update flow makes it: the migration goes after 0003.
	beadsGit(t, wt, "mv", "db/migrations/0003_reports.sql", "db/migrations/0004_reports.sql")
	commitAll(t, wt)
	res = h.land(0)
	if res.Outcome != featurerun.LandLanded || len(res.Repos["api"].Hooks) != 2 ||
		res.Repos["api"].Hooks[1].Failed() {
		t.Fatalf("land after the fix = %+v", res)
	}
	if gitOut(t, h.api, "cat-file", "-t", "main:db/migrations/0004_reports.sql") != "blob" {
		t.Error("main lacks the renumbered migration")
	}
}

// A hook that runs a command which fails stops the land with its output;
// one that does not end in check_timeout_secs fails too.
func TestFeatureLandHookCommandFails(t *testing.T) {
	h := newLandHarness(t)
	h.setFeatureRuns(project.FeatureRunsConfig{Check: "true", CheckTimeoutSecs: 1,
		Land: &project.LandConfig{Hooks: []project.LandHook{
			{Name: "lint", Run: "echo 'gen/ is stale: run make gen'; exit 4"},
			{Name: "slow", Run: "sleep 30"},
		}}})
	h.readyToLand()
	res := h.land(1)
	hooks := res.Repos["api"].Hooks
	if res.Outcome != featurerun.LandHookFailed || len(hooks) != 2 || hooks[0].Exit != 4 || !hooks[1].TimedOut {
		t.Fatalf("land = %+v, hooks %+v", res, hooks)
	}
	mustContain(t, "output", hooks[0].Output, "gen/ is stale")
	mustContain(t, "reason", res.Reason, "lint in api, slow in api")
	mustContain(t, "markdown", fmtFeatureLand(&res), "hook `lint` FAILED (exit 4)", "hook `slow` FAILED: it timed out")
}

// A hook only detects: one that changes the worktree (a tracked file, a new
// file) fails, even with exit 0, so that the check never passes on files
// that the merge does not take; nothing is merged, and the next land refuses
// while the changes are there.
func TestFeatureLandHookThatChangesFiles(t *testing.T) {
	h := newLandHarness(t)
	h.setFeatureRuns(project.FeatureRunsConfig{Check: "grep -q fixed api/feature.txt",
		Land: &project.LandConfig{Hooks: []project.LandHook{
			{Name: "fixer", Run: "echo fixed > feature.txt; echo n > new.txt"},
		}}})
	h.readyToLand()
	mainBefore := tip(t, h.api, "main")
	res := h.land(1)
	hooks := res.Repos["api"].Hooks
	if res.Outcome != featurerun.LandHookFailed || len(hooks) != 1 || hooks[0].Exit != 0 || !hooks[0].Failed() {
		t.Fatalf("land = %+v, hooks %+v", res, hooks)
	}
	if got := strings.Join(hooks[0].Changed, "|"); got != " M feature.txt|?? new.txt" {
		t.Errorf("changed = %q", got)
	}
	mustContain(t, "output", hooks[0].Output, "changed the worktree", " M feature.txt", "?? new.txt")
	mustContain(t, "reason", res.Reason, "fixer in api", "nothing was merged", "changed files in the worktree")
	if res.Check != nil || tip(t, h.api, "main") != mainBefore || res.Repos["api"].Merge != nil ||
		len(h.closes()) != 0 {
		t.Fatalf("a hook that changed files let the land go on: check %+v, merge %+v", res.Check,
			res.Repos["api"].Merge)
	}
	mustContain(t, "markdown", fmtFeatureLand(&res), "hook `fixer` FAILED: it changed 2 path(s)")
	again := h.land(1)
	if again.Outcome != featurerun.LandRefused {
		t.Fatalf("the next land = %+v", again)
	}
	mustContain(t, "refusal", again.Reason, "uncommitted changes")
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func beadsGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := gitCmd(dir, args...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// A hook that commits on the run's branch (M5 review, finding a) leaves `git
// status` clean, and still fails: it moved HEAD. Nothing is merged and its
// commit stays on the branch, unreviewed, so the next land refuses while
// the branch has it; once it is taken off, the run lands without it.
func TestFeatureLandHookThatCommits(t *testing.T) {
	h := newLandHarness(t)
	cfg := project.FeatureRunsConfig{Check: "true", Land: &project.LandConfig{Hooks: []project.LandHook{
		{Name: "fixer", Run: "echo fixed > feature.txt && git add feature.txt && " +
			"git -c user.name=hook -c user.email=hook@example.com commit -q -m 'hook fix'"},
	}}}
	h.setFeatureRuns(cfg)
	h.readyToLand()
	worktree := h.run("fr1").Repos["api"].Worktree
	before := tip(t, worktree, "HEAD")
	mainBefore := tip(t, h.api, "main")

	res := h.land(1)
	hooks := res.Repos["api"].Hooks
	if res.Outcome != featurerun.LandHookFailed || len(hooks) != 1 || hooks[0].Exit != 0 || !hooks[0].Failed() ||
		len(hooks[0].Changed) != 0 || len(hooks[0].Moved) != 1 {
		t.Fatalf("land = %+v, hooks %+v", res, hooks)
	}
	moved := hooks[0].Moved[0]
	hookCommit := tip(t, worktree, "HEAD")
	if moved.Repo != "api" || moved.BeforeCommit != before || len(moved.Commits) != 1 ||
		moved.Commits[0] != hookCommit {
		t.Errorf("moved = %+v, want %s..%s", moved, before, hookCommit)
	}
	mustContain(t, "output", hooks[0].Output, "moved HEAD", "api: ", hookCommit[:12])
	mustContain(t, "reason", res.Reason, "fixer in api", "nothing was merged", "moved HEAD",
		"refuses to merge a commit that a hook made", "BEFORE any update flow")
	if res.Check != nil || tip(t, h.api, "main") != mainBefore || len(h.closes()) != 0 {
		t.Fatalf("a hook that committed let the land go on: check %+v", res.Check)
	}
	mustContain(t, "markdown", fmtFeatureLand(&res), "hook `fixer` FAILED: it moved HEAD in 1 worktree(s)")

	// Without the hook, the commit it made is still not landed.
	h.setFeatureRuns(project.FeatureRunsConfig{Check: "true"})
	again := h.land(1)
	if again.Outcome != featurerun.LandRefused {
		t.Fatalf("the next land = %+v", again)
	}
	mustContain(t, "refusal", again.Reason, "pre-land hook fixer of land attempt 1", "no review saw",
		hookCommit[:12], "git reset --keep "+before[:12])
	dry := h.land(1, "--dry-run")
	if dry.Outcome != featurerun.LandRefused || !strings.Contains(dry.Reason, "no review saw") {
		t.Errorf("a dry run = %+v", dry)
	}

	beadsGit(t, worktree, "reset", "-q", "--keep", before)
	landed := h.land(0)
	if landed.Outcome != featurerun.LandLanded {
		t.Fatalf("land after the commit is off = %+v", landed)
	}
	if got := gitOut(t, h.api, "show", "main:feature.txt"); got != "the feature" {
		t.Errorf("main has feature.txt %q, want the reviewed content", got)
	}
}
