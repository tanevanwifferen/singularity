package main

// The land tests run `feature land` through every layer, on real git
// repositories in temp dirs and the stateful fake bd.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
)

// landFeature is an epic with a chain: .2 needs .1, .3 needs .2.
func landFeature() []beads.Issue {
	child := dependsOn("parent-child", "px-e1")
	return []beads.Issue{
		testIssue("px-e1", "epic", "Export reports"),
		testIssue("px-e1.1", "task", "Migration", child),
		testIssue("px-e1.2", "task", "Repository", child, dependsOn("blocks", "px-e1.1")),
		testIssue("px-e1.3", "task", "Endpoint", child, dependsOn("blocks", "px-e1.2")),
	}
}

// newLandHarness is a feature harness in which git can commit: the daemon's
// land makes merge commits as whoever runs it.
func newLandHarness(t *testing.T, issues ...beads.Issue) *featureHarness {
	t.Helper()
	for _, kv := range [][2]string{{"GIT_AUTHOR_NAME", "t"}, {"GIT_AUTHOR_EMAIL", "t@example.invalid"},
		{"GIT_COMMITTER_NAME", "t"}, {"GIT_COMMITTER_EMAIL", "t@example.invalid"}} {
		t.Setenv(kv[0], kv[1])
	}
	if len(issues) == 0 {
		issues = landFeature()
	}
	return newFeatureHarness(t, issues...)
}

var configWrites int

// setFeatureRuns writes the feature_runs block of project x into
// projects.json, which the daemon reads at once.
func (h *featureHarness) setFeatureRuns(cfg project.FeatureRunsConfig) {
	h.t.Helper()
	data, err := os.ReadFile(h.cfgPath)
	if err != nil {
		h.t.Fatal(err)
	}
	var all project.ProjectConfig
	if err := json.Unmarshal(data, &all); err != nil {
		h.t.Fatal(err)
	}
	def := all.Projects["x"]
	def.FeatureRuns = &cfg
	all.Projects["x"] = def
	if data, err = json.Marshal(all); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(h.cfgPath, data, 0o644); err != nil {
		h.t.Fatal(err)
	}
	// The loader sees a change by its time and size.
	configWrites++
	stamp := time.Now().Add(time.Duration(configWrites) * time.Second)
	if err := os.Chtimes(h.cfgPath, stamp, stamp); err != nil {
		h.t.Fatal(err)
	}
}

// commitIn writes a file in the worktree of a repo of run id and commits it.
func (h *featureHarness) commitIn(id, repo, file, body string) string {
	h.t.Helper()
	run, ok := h.runs.Get(id)
	if !ok {
		h.t.Fatalf("no run %s", id)
	}
	return commitFile(h.t, run.Repos[repo].Worktree, file, body)
}

// commitFile writes a file in dir and commits everything.
func commitFile(t *testing.T, dir, file, body string) string {
	t.Helper()
	path := filepath.Join(dir, file)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	commitAll(t, dir)
	return gitOut(t, dir, "rev-parse", "HEAD")
}

// markDone records beads of run id as done on its branch, as an accepted
// flow's commit step leaves them, with the HEAD of api as their commit.
func (h *featureHarness) markDone(id string, beadIDs ...string) {
	h.t.Helper()
	run, _ := h.runs.Get(id)
	head := gitOut(h.t, run.Repos["api"].Worktree, "rev-parse", "HEAD")
	for _, b := range beadIDs {
		entry := run.Beads[b]
		entry.State, entry.Flow, entry.Commits = "done_on_branch", "f0", map[string]string{"api": head}
		h.bd.Change(b, func(i *beads.Issue) {
			i.Labels = append(i.Labels, beads.LabelOnBranch)
			i.Metadata["singl.state"] = "done_on_branch"
			i.Metadata["singl.commits"] = "api@" + head
		})
	}
	if err := h.runs.Put(run); err != nil {
		h.t.Fatal(err)
	}
}

// readyToLand starts run fr1 on landFeature, commits a file in api, and
// marks every bead done: the run is ready_to_land.
func (h *featureHarness) readyToLand(args ...string) {
	h.t.Helper()
	h.start(args...)
	h.commitIn("fr1", "api", "feature.txt", "the feature\n")
	h.markDone("fr1", "px-e1.1", "px-e1.2", "px-e1.3")
	if got := h.status("fr1").Run.State; got != featurerun.StateReadyToLand {
		h.t.Fatalf("run state = %s", got)
	}
}

// land runs `feature land --json` and decodes the answer, whatever the
// exit.
func (h *featureHarness) land(wantCode int, args ...string) featurerun.LandResult {
	h.t.Helper()
	globals.json = true
	defer func() { globals.json = false }()
	code, out, errOut := h.feature(append([]string{"land", "--run", "fr1"}, args...)...)
	if code != wantCode {
		h.t.Fatalf("feature land %v: exit %d, want %d: %s\n%s", args, code, wantCode, errOut, out)
	}
	var res featurerun.LandResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		h.t.Fatalf("feature land: %v\n%s\n%s", err, out, errOut)
	}
	return res
}

func (h *featureHarness) run(id string) *featurerun.Run {
	h.t.Helper()
	run, ok := h.runs.Get(id)
	if !ok {
		h.t.Fatalf("no run %s", id)
	}
	return run
}

// tip is the commit a ref of repo names.
func tip(t *testing.T, repo, ref string) string {
	t.Helper()
	return gitOut(t, repo, "rev-parse", ref)
}

// parents are the parents of a commit.
func parents(t *testing.T, repo, commit string) []string {
	t.Helper()
	return strings.Fields(gitOut(t, repo, "rev-list", "--parents", "-n", "1", commit))[1:]
}

// assertClean wants a checkout with no change to a tracked file and no
// operation in progress.
func assertClean(t *testing.T, dir string) {
	t.Helper()
	if got := gitOut(t, dir, "status", "--porcelain", "--untracked-files=no"); got != "" {
		t.Errorf("%s is not clean:\n%s", dir, got)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "MERGE_HEAD")); err == nil {
		t.Errorf("%s has a merge in progress", dir)
	}
}

// closes are the bead IDs that bd was asked to close, in order.
func (h *featureHarness) closes() []string {
	var out []string
	for _, w := range h.bd.Writes() {
		if len(w) > 1 && w[0] == "close" {
			out = append(out, w[1])
		}
	}
	return out
}

// assertLanded wants each bead closed by the land, with its marks.
func (h *featureHarness) assertLanded(ids ...string) {
	h.t.Helper()
	for _, id := range ids {
		got := h.bd.Issue(id)
		if got.Status != "closed" || got.Metadata.String("singl.state") != "landed" ||
			slices.Contains(got.Labels, beads.LabelOnBranch) || !strings.HasPrefix(got.CloseReason, "landed ") {
			h.t.Errorf("%s = %s %v %v %q", id, got.Status, got.Labels, got.Metadata, got.CloseReason)
		}
	}
}

func gitMain(t *testing.T, dir string, args ...string) {
	t.Helper()
	beadstest.Git(t, dir, args...)
}

// gitCmd is git in dir, without the user's or the system's config.
func gitCmd(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	return cmd
}

type beadsIssue = beads.Issue
