package main

// `feature land`: the merge styles, with the default branch checked out in
// the main checkout or not, a repo with no commits, the close order, the
// cleanup and the dry run.

import (
	"os"
	"slices"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
)

// Each merge style, into a default branch that the main checkout has
// checked out (its files and index move with it, as a fast-forward) or not
// (only the ref moves, by compare-and-swap; the checkout is not touched).
// web has no commits in the run: it is skipped. Each style lands once, and
// each of the two ways twice: a case costs seconds under -race.
func TestFeatureLandMergeStyles(t *testing.T) {
	for _, tc := range []struct {
		style      string
		checkedOut bool
	}{
		{project.MergeStyleMerge, true}, {project.MergeStyleMerge, false},
		{project.MergeStyleSquash, false}, {project.MergeStyleFF, true},
	} {
		name := tc.style + "/checked-out"
		if !tc.checkedOut {
			name = tc.style + "/detached"
		}
		t.Run(name, func(t *testing.T) {
			h := newLandHarness(t)
			h.setFeatureRuns(project.FeatureRunsConfig{Check: "test -f api/feature.txt",
				Land: &project.LandConfig{MergeStyle: tc.style}})
			// main moved since the start, without a conflict: the update
			// merges it into the branch.
			h.readyToLand()
			commitFile(t, h.api, "other.txt", "other\n")
			if !tc.checkedOut {
				gitMain(t, h.api, "checkout", "-q", "--detach")
			}
			mainBefore := tip(t, h.api, "main")
			webBefore := tip(t, h.web, "main")
			run := h.run("fr1")

			dry := h.land(0, "--dry-run")
			if dry.Outcome != featurerun.LandWouldLand || !dry.DryRun || dry.MergeStyle != tc.style ||
				dry.Repos["api"].Update != featurerun.UpdateWouldMerge || dry.Repos["web"].Update != featurerun.UpdateNone ||
				dry.Check == nil || dry.Check.Command != "test -f api/feature.txt" || !dry.Check.Planned {
				t.Fatalf("dry run = %+v", dry)
			}
			sameIDs(t, "close order", dry.CloseOrder, "px-e1.1", "px-e1.2", "px-e1.3", "px-e1")
			if tip(t, h.api, "main") != mainBefore || tip(t, h.api, run.Branch) == "" || len(h.closes()) != 0 {
				t.Fatal("the dry run changed something")
			}

			res := h.land(0)
			if res.Outcome != featurerun.LandLanded || res.State != featurerun.StateLanded || res.DryRun ||
				res.Check == nil || res.Check.Exit != 0 || res.Check.Planned || !res.WorkflowRemoved {
				t.Fatalf("land = %+v", res)
			}
			api := res.Repos["api"]
			if api.Update != featurerun.UpdateMerged || api.Merge == nil || !api.Merge.Merged ||
				api.Merge.DefaultBefore != mainBefore || api.Merge.Style != tc.style {
				t.Fatalf("api = %+v %+v", api, api.Merge)
			}
			if res.Repos["web"].Update != featurerun.UpdateNone || res.Repos["web"].Merge != nil ||
				tip(t, h.web, "main") != webBefore {
				t.Errorf("web, which has no commits, = %+v", res.Repos["web"])
			}
			newMain := tip(t, h.api, "main")
			if newMain != api.Merge.Commit {
				t.Errorf("main = %s, record %s", newMain, api.Merge.Commit)
			}
			// The tree of main is the feature on top of what main had.
			for _, file := range []string{"feature.txt", "other.txt"} {
				if gitOut(t, h.api, "cat-file", "-t", "main:"+file) != "blob" {
					t.Errorf("main lacks %s", file)
				}
			}
			switch tc.style {
			case project.MergeStyleMerge:
				if p := parents(t, h.api, newMain); len(p) != 2 || p[0] != mainBefore || p[1] != api.Merge.Feature {
					t.Errorf("merge commit parents = %v", p)
				}
				mustContain(t, "message", gitOut(t, h.api, "log", "-1", "--format=%B", newMain),
					"Merge branch '"+run.Branch+"' into main", "Feature run fr1")
			case project.MergeStyleSquash:
				if p := parents(t, h.api, newMain); len(p) != 1 || p[0] != mainBefore {
					t.Errorf("squash parents = %v", p)
				}
			case project.MergeStyleFF:
				if newMain != api.Merge.Feature || api.UpdateCommit != newMain {
					t.Errorf("ff: main %s, feature %s, update %s", newMain, api.Merge.Feature, api.UpdateCommit)
				}
			}
			if tc.checkedOut {
				if api.Merge.CheckedOut != h.api || tip(t, h.api, "HEAD") != newMain {
					t.Errorf("checked out = %q, HEAD %s", api.Merge.CheckedOut, tip(t, h.api, "HEAD"))
				}
				if body, err := os.ReadFile(h.api + "/feature.txt"); err != nil || string(body) != "the feature\n" {
					t.Errorf("the checkout's files did not move: %q %v", body, err)
				}
			} else if api.Merge.CheckedOut != "" || tip(t, h.api, "HEAD") != mainBefore {
				t.Errorf("detached: %q, HEAD %s", api.Merge.CheckedOut, tip(t, h.api, "HEAD"))
			}
			assertClean(t, h.api)

			sameIDs(t, "closed", res.Closed, "px-e1.1", "px-e1.2", "px-e1.3", "px-e1")
			sameIDs(t, "bd closes", h.closes(), "px-e1.1", "px-e1.2", "px-e1.3", "px-e1")
			h.assertLanded("px-e1.1", "px-e1.2", "px-e1.3", "px-e1")
			mustContain(t, "reason", h.bd.Issue("px-e1.2").CloseReason, "landed in api main at "+newMain[:12],
				"feature run fr1", "bead commits api@")
			if got := gitOut(t, h.api, "for-each-ref", "--format=%(refname:short)", "refs/heads"); got != "main" {
				t.Errorf("branches = %q", got)
			}
			if _, err := os.Stat(run.WorkflowDir); !os.IsNotExist(err) {
				t.Errorf("workflow dir: %v", err)
			}
			if got := h.run("fr1"); got.State != featurerun.StateLanded || got.EndedAt == nil ||
				got.Land.Phase != featurerun.LandPhaseDone || got.Beads["px-e1.2"].State != "landed" {
				t.Errorf("record = %s %+v", got.State, got.Land)
			}
			// A landed run lands no more.
			if again := h.land(1); again.Outcome != featurerun.LandRefused {
				t.Errorf("again = %+v", again)
			}
		})
	}
}

// The style a run lands with is the one of its start; --keep-workflow keeps
// the branch; --no-check needs the project's leave.
func TestFeatureLandSettingsAndFlags(t *testing.T) {
	h := newLandHarness(t)
	h.setFeatureRuns(project.FeatureRunsConfig{Check: "false", BranchTemplate: "work/{target}",
		Land: &project.LandConfig{MergeStyle: project.MergeStyleSquash, Push: true}})
	h.readyToLand()
	run := h.run("fr1")
	if run.Branch != "work/px-e1" || run.Settings == nil || run.Settings.MergeStyle != project.MergeStyleSquash {
		t.Fatalf("start: branch %s, settings %+v", run.Branch, run.Settings)
	}
	h.setFeatureRuns(project.FeatureRunsConfig{Check: "false", Land: &project.LandConfig{MergeStyle: project.MergeStyleFF}})
	code, _, errOut := h.feature("land", "--run", "fr1", "--no-check")
	if code != 1 || !strings.Contains(errOut, "allow_skip_check") {
		t.Errorf("--no-check: %d %s", code, errOut)
	}
	h.setFeatureRuns(project.FeatureRunsConfig{Check: "false", Land: &project.LandConfig{MergeStyle: project.MergeStyleFF,
		AllowSkipCheck: true, AfterLand: "deploy"}})
	res := h.land(0, "--no-check", "--keep-workflow")
	if res.MergeStyle != project.MergeStyleSquash || res.Check == nil || !res.Check.Skipped || res.WorkflowRemoved {
		t.Errorf("land = %+v", res)
	}
	if !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, "land.after_land") }) {
		t.Errorf("warnings = %v", res.Warnings)
	}
	if p := parents(t, h.api, "main"); len(p) != 1 {
		t.Errorf("not a squash: %v", p)
	}
	if !strings.Contains(branches(t, h.api), "work/px-e1") {
		t.Errorf("--keep-workflow: branches %q", branches(t, h.api))
	}
	if _, err := os.Stat(run.WorkflowDir); err != nil {
		t.Errorf("--keep-workflow: %v", err)
	}
	// A wrong value in projects.json is a bad request, not a guess.
	h.setFeatureRuns(project.FeatureRunsConfig{Land: &project.LandConfig{MergeStyle: "rebase"}})
	code, _, errOut = h.feature("land", "--run", "fr1")
	if code != 1 || !strings.Contains(errOut, `land.merge_style "rebase"`) {
		t.Errorf("bad config: %d %s", code, errOut)
	}
}

// What a land refuses, before it changes anything.
func TestFeatureLandRefusals(t *testing.T) {
	h := newLandHarness(t)
	h.start()
	h.commitIn("fr1", "api", "feature.txt", "x\n")
	h.markDone("fr1", "px-e1.1")
	res := h.land(1)
	if res.Outcome != featurerun.LandRefused || !strings.Contains(res.Reason, "is active") {
		t.Errorf("active run = %+v", res)
	}
	h.markDone("fr1", "px-e1.2", "px-e1.3")
	// A dirty worktree of the run.
	run := h.run("fr1")
	if err := os.WriteFile(run.Repos["web"].Worktree+"/stray.txt", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = h.land(1)
	mustContain(t, "dirty run", res.Reason, "uncommitted changes in: web")
	os.Remove(run.Repos["web"].Worktree + "/stray.txt")
	// The main checkout has main checked out with a change to a tracked
	// file: the land refuses, because it would move that checkout's files.
	commitFile(t, h.api, "tracked.txt", "a\n")
	if err := os.WriteFile(h.api+"/tracked.txt", []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainBefore := tip(t, h.api, "main")
	res = h.land(1)
	mustContain(t, "dirty checkout", res.Reason, "has main checked out in "+h.api, "uncommitted changes to tracked files")
	if tip(t, h.api, "main") != mainBefore || h.run("fr1").State != featurerun.StateReadyToLand {
		t.Error("a refused land changed something")
	}
	if body, _ := os.ReadFile(h.api + "/tracked.txt"); string(body) != "changed\n" {
		t.Errorf("the checkout's change is gone: %q", body)
	}
	gitMain(t, h.api, "checkout", "--", "tracked.txt")

	// An untracked file in the main checkout where the feature adds one:
	// git refuses the fast-forward, nothing moves, the file stays.
	if err := os.WriteFile(h.api+"/feature.txt", []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = h.land(1)
	if res.Outcome != featurerun.LandMergeFailed || res.State != featurerun.StateLandFailed ||
		res.Repos["api"].Merge == nil || res.Repos["api"].Merge.Merged {
		t.Fatalf("untracked in the way = %+v", res)
	}
	if tip(t, h.api, "main") != mainBefore || len(h.closes()) != 0 {
		t.Error("main moved or beads closed")
	}
	if body, _ := os.ReadFile(h.api + "/feature.txt"); string(body) != "mine\n" {
		t.Errorf("the untracked file was overwritten: %q", body)
	}
	if code, _, errOut := h.feature("abandon", "--run", "fr1"); code != 0 {
		t.Errorf("abandon after a land that merged nothing: %s", errOut)
	}
}
