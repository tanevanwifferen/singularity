package main

// `feature land` when it does not land at once: a conflict fixed by an update
// flow, a failed check, a default branch that moved during the land, and bd
// refusing a close. A partial land is in cmd_feature_land_partial_test.go.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
)

// A conflict changes nothing anywhere. An update flow resolves it: its agent
// merges, the reviewer accepts, the commit step commits the merge. Then the
// land lands.
func TestFeatureLandConflictAndUpdateFlow(t *testing.T) {
	h := newFlowHarness(t, newLandHarness(t))
	rules := filepath.Join(h.api, "docs", "RULES.md")
	if err := os.MkdirAll(filepath.Dir(rules), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rules, []byte("Rules from the file.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.setFeatureRuns(project.FeatureRunsConfig{Check: "true", MergeRules: "feature.txt: keep both lines.",
		HouseRules: "Rules of the project.", HouseRulesFile: "api/docs/RULES.md"})
	h.readyToLand("--rules-file", rulesFile(t, "Rules of the run.\n"))
	commitFile(t, h.api, "feature.txt", "main's line\n")
	mainBefore := tip(t, h.api, "main")
	run := h.run("fr1")
	wt := run.Repos["api"].Worktree
	branchBefore := tip(t, wt, "HEAD")

	if dry := h.land(1, "--dry-run"); dry.Outcome != featurerun.LandConflict ||
		strings.Join(dry.Repos["api"].Conflicts, ",") != "feature.txt" {
		t.Fatalf("dry run = %+v", dry)
	}
	res := h.land(1)
	if res.Outcome != featurerun.LandConflict || res.State != featurerun.StateLandFailed ||
		res.Repos["api"].Update != featurerun.UpdateConflict {
		t.Fatalf("land = %+v", res)
	}
	mustContain(t, "reason", res.Reason, "api: feature.txt", "Nothing was changed", "singl feature flow --run fr1 --update")
	if tip(t, wt, "HEAD") != branchBefore || tip(t, h.api, "main") != mainBefore || h.run("fr1").LastFlow == "land" {
		t.Error("a conflict changed a branch")
	}
	assertClean(t, wt)

	code, _, errOut := h.feature("flow", "--run", "fr1", "--update", "--beads", "px-e1.1")
	if code != 2 || !strings.Contains(errOut, "do not go together") {
		t.Errorf("--update with --beads: %d %s", code, errOut)
	}
	var f flow.Flow
	h.featureJSON(&f, "flow", "--run", "fr1", "--update", "--prompt", "Mind the changelog.")
	if f.RunID != "fr1" || len(f.BeadIDs) != 0 || f.Title != "fr1: update from the default branch" {
		t.Fatalf("update flow = %+v", f)
	}
	mustContain(t, "goal", f.Goal, "This is an update flow", "git merge --no-ff --no-commit <default>",
		"- api: `"+wt+"`, default branch `main`; this branch lacks 1 commit(s) of it",
		"## Merge rules\n\nfeature.txt: keep both lines.", "A land runs `true`", "It ended conflict",
		"Conflicts in api: feature.txt",
		"Rules of the project.\n\nRules from the file.\n\nRules of the run.", "## Extra instructions\n\nMind the changelog.")
	if got := h.run("fr1").State; got != featurerun.StateReadyToLand {
		t.Errorf("state with an update flow = %s", got)
	}
	h.refused([]string{"is live"}, "land", "--run", "fr1")

	h.round(f.ID, 1, func(task queue.Task) {
		_, _ = runGitIgnoring(wt, "merge", "--no-ff", "--no-commit", "main")
		if err := os.WriteFile(filepath.Join(wt, "feature.txt"), []byte("main's line\nthe feature\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitMain(t, wt, "add", "feature.txt")
	}, `{"verdict":"accept","summary":"resolved"}`)
	h.commitStep(f.ID, wt)
	h.sweepBeads()
	if got := h.wait(0); got.Outcome != "idle" || got.Run.State != featurerun.StateReadyToLand {
		t.Fatalf("wait = %+v", got.FeatureProgress)
	}
	if p := parents(t, wt, "HEAD"); len(p) != 2 || p[1] != mainBefore {
		t.Fatalf("the commit step did not commit the merge: %v", p)
	}

	res = h.land(0)
	if res.Outcome != featurerun.LandLanded || res.Repos["api"].Update != featurerun.UpdateUpToDate {
		t.Fatalf("land after the update flow = %+v", res)
	}
	if got := gitOut(t, h.api, "show", "main:feature.txt"); got != "main's line\nthe feature" {
		t.Errorf("main:feature.txt = %q", got)
	}
	h.assertLanded("px-e1.1", "px-e1.2", "px-e1.3", "px-e1")
}

func runGitIgnoring(dir string, args ...string) (string, error) {
	out, err := gitCmd(dir, args...).CombinedOutput()
	return string(out), err
}

// A failed check merges nothing; the update merge stays on the branch, and
// counts as the work of no flow. After a fix on the branch, the land lands.
func TestFeatureLandCheckFailure(t *testing.T) {
	h := newLandHarness(t)
	h.setFeatureRuns(project.FeatureRunsConfig{Check: "echo checking the tree; test -f api/ok.txt"})
	h.readyToLand()
	commitFile(t, h.api, "other.txt", "other\n")
	mainBefore := tip(t, h.api, "main")

	res := h.land(1)
	if res.Outcome != featurerun.LandCheckFailed || res.State != featurerun.StateLandFailed ||
		res.Check == nil || res.Check.Exit != 1 || res.Check.Output != "checking the tree" ||
		res.Repos["api"].Update != featurerun.UpdateMerged {
		t.Fatalf("land = %+v %+v", res, res.Check)
	}
	mustContain(t, "reason", res.Reason, "exited 1", "nothing was merged", "--update")
	run := h.run("fr1")
	if tip(t, h.api, "main") != mainBefore || run.LastFlow != featurerun.LandWorker || len(h.closes()) != 0 {
		t.Errorf("main %s, last flow %q, closes %v", tip(t, h.api, "main"), run.LastFlow, h.closes())
	}
	if p := parents(t, run.Repos["api"].Worktree, "HEAD"); len(p) != 2 || p[1] != mainBefore {
		t.Errorf("the update merge = %v", p)
	}
	if st := h.status("fr1"); st.Run.Land == nil || st.Run.Land.Outcome != featurerun.LandCheckFailed {
		t.Errorf("status shows no land: %+v", st.Run.Land)
	}
	h.refused([]string{"px-e1.1 is done_on_branch"}, "flow", "--run", "fr1", "--beads", "px-e1.1")

	h.commitIn("fr1", "api", "ok.txt", "ok\n")
	res = h.land(0)
	if res.Outcome != featurerun.LandLanded || res.Repos["api"].Update != featurerun.UpdateUpToDate ||
		res.Check.Exit != 0 {
		t.Fatalf("land again = %+v", res)
	}
}

// The default branch moves during the land (here: in the check). The merge
// sees it and stops before it moves anything; a new land takes the move in.
func TestFeatureLandDefaultMoved(t *testing.T) {
	h := newLandHarness(t)
	mark := filepath.Join(t.TempDir(), "moved")
	h.setFeatureRuns(project.FeatureRunsConfig{Check: "if [ ! -f " + mark + " ]; then touch " + mark +
		"; git -C " + h.api + " commit -q --allow-empty -m moved; fi"})
	h.readyToLand()
	mainBefore := tip(t, h.api, "main")

	res := h.land(1)
	if res.Outcome != featurerun.LandDefaultMoved || res.State != featurerun.StateLandFailed ||
		res.Repos["api"].Merge != nil {
		t.Fatalf("land = %+v", res)
	}
	moved := tip(t, h.api, "main")
	if moved == mainBefore || parents(t, h.api, moved)[0] != mainBefore {
		t.Fatalf("the check did not move main")
	}
	mustContain(t, "reason", res.Reason, "api:", "moved", "land again")
	assertClean(t, h.api)

	res = h.land(0)
	if res.Outcome != featurerun.LandLanded || res.Repos["api"].Update != featurerun.UpdateMerged {
		t.Fatalf("land again = %+v", res)
	}
	if p := parents(t, h.api, "main"); p[0] != moved {
		t.Errorf("the land is not on top of the move: %v", p)
	}
}

// bd refuses a close after the merge: the land stops there, and a new land
// closes the rest without merging again.
func TestFeatureLandCloseFailureResumes(t *testing.T) {
	h := newLandHarness(t)
	h.readyToLand()
	h.bd.FailWhen(false, "close", "px-e1.2")
	res := h.land(1)
	if res.Outcome != featurerun.LandCloseFailed || res.State != featurerun.StateLandFailed ||
		!res.Repos["api"].Merge.Merged {
		t.Fatalf("land = %+v", res)
	}
	sameIDs(t, "closed", res.Closed, "px-e1.1")
	merged := tip(t, h.api, "main")
	h.bd.Heal()
	res = h.land(0)
	if res.Outcome != featurerun.LandLanded || tip(t, h.api, "main") != merged {
		t.Fatalf("land again = %+v", res)
	}
	sameIDs(t, "closed", res.Closed, "px-e1.1", "px-e1.2", "px-e1.3", "px-e1")
	sameIDs(t, "bd closes", h.closes(), "px-e1.1", "px-e1.2", "px-e1.3", "px-e1")
	h.assertLanded("px-e1.1", "px-e1.2", "px-e1.3", "px-e1")
}

// A commit lands on the run's branch during the check (here: the check
// makes it). The merge sees that the branch is not at the commit the check
// ran on and stops before it moves anything; a new land checks and merges it.
func TestFeatureLandBranchMoved(t *testing.T) {
	h := newLandHarness(t)
	h.readyToLand()
	wt := h.run("fr1").Repos["api"].Worktree
	mark := filepath.Join(t.TempDir(), "moved")
	h.setFeatureRuns(project.FeatureRunsConfig{Check: "if [ ! -f " + mark + " ]; then touch " + mark +
		"; echo sneaky > " + wt + "/sneaky.txt; git -C " + wt + " add sneaky.txt; git -C " + wt + " commit -q -m sneaky; fi"})
	checked, mainBefore := tip(t, wt, "HEAD"), tip(t, h.api, "main")

	res := h.land(1)
	if res.Outcome != featurerun.LandBranchMoved || res.State != featurerun.StateLandFailed ||
		res.Repos["api"].Merge != nil || res.Repos["api"].Checked != checked {
		t.Fatalf("land = %+v %+v", res, res.Repos["api"])
	}
	sneaky := tip(t, wt, "HEAD")
	mustContain(t, "reason", res.Reason, "api:", "the check ran on "+checked[:12], "no bead accounts for it")
	if sneaky == checked || tip(t, h.api, "main") != mainBefore || len(h.closes()) != 0 {
		t.Fatalf("the check made no commit, or the land merged or closed: main %s, closes %v",
			tip(t, h.api, "main"), h.closes())
	}
	assertClean(t, h.api)

	res = h.land(0)
	if res.Outcome != featurerun.LandLanded || res.Repos["api"].Checked != sneaky ||
		res.Repos["api"].Merge.Feature != sneaky {
		t.Fatalf("land again = %+v %+v", res, res.Repos["api"])
	}
}

// An ignored file in the checked-out default branch that the merge would
// write: git refuses the fast-forward, the file stays, nothing moved.
func TestFeatureLandKeepsIgnoredFile(t *testing.T) {
	h := newLandHarness(t)
	commitFile(t, h.api, ".gitignore", "secret.env\n")
	h.start()
	wt := h.run("fr1").Repos["api"].Worktree
	if err := os.WriteFile(filepath.Join(wt, "secret.env"), []byte("FROM BRANCH\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitMain(t, wt, "add", "-f", "secret.env")
	gitMain(t, wt, "commit", "-q", "-m", "add secret.env")
	h.markDone("fr1", "px-e1.1", "px-e1.2", "px-e1.3")
	local := filepath.Join(h.api, "secret.env")
	if err := os.WriteFile(local, []byte("LOCAL SECRET\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainBefore := tip(t, h.api, "main")

	res := h.land(1)
	if res.Outcome != featurerun.LandMergeFailed || res.Repos["api"].Merge == nil || res.Repos["api"].Merge.Merged {
		t.Fatalf("land = %+v %+v", res, res.Repos["api"])
	}
	if body, _ := os.ReadFile(local); string(body) != "LOCAL SECRET\n" || tip(t, h.api, "main") != mainBefore ||
		len(h.closes()) != 0 {
		t.Fatalf("secret.env = %q, main %s, closes %v", body, tip(t, h.api, "main"), h.closes())
	}
	assertClean(t, h.api)
}
