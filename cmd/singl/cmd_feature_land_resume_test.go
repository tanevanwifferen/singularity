package main

// A land that goes on with the close and the cleanup of a merged run (after
// close_failed, or a restart): the cleanup force-removes the worktrees and
// the branch, so it must not remove work made there after the merge.

import (
	"os"
	"path/filepath"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
)

// closeFailed lands run fr1 with bd refusing to close px-e1.2, then heals
// bd: everything is merged, the close is left. It answers the api worktree
// and the commit that was merged.
func closeFailed(h *featureHarness) (wt, merged string) {
	h.t.Helper()
	h.readyToLand()
	h.bd.FailWhen(false, "close", "px-e1.2")
	if res := h.land(1); res.Outcome != featurerun.LandCloseFailed || !res.Repos["api"].Merge.Merged {
		h.t.Fatalf("land = %+v", res)
	}
	h.bd.Heal()
	return h.run("fr1").Repos["api"].Worktree, h.run("fr1").Land.Repos["api"].Merge.Feature
}

// A commit and an uncommitted change in the worktree after the merge: the
// dry run and the land refuse; taken off, the change still refuses, and a
// land with --keep-workflow (this call's flag) closes the rest and keeps it.
func TestFeatureLandResumeKeepsLaterWork(t *testing.T) {
	h := newLandHarness(t)
	wt, merged := closeFailed(h)
	later := commitFile(t, wt, "later.txt", "later\n")
	edited := filepath.Join(wt, "feature.txt")
	if err := os.WriteFile(edited, []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{{"--dry-run"}, nil} {
		res := h.land(1, args...)
		if res.Outcome != featurerun.LandRefused {
			t.Fatalf("land %v with a later commit = %+v", args, res)
		}
		mustContain(t, "reason", res.Reason, "only the close and the cleanup are left",
			"an earlier land merged api at "+merged[:12], "is at "+later[:12])
	}
	if tip(t, wt, "HEAD") != later || h.run("fr1").State != featurerun.StateLandFailed || len(h.closes()) != 1 {
		t.Fatal("a refused land changed something")
	}

	gitMain(t, wt, "reset", "-q", "--keep", merged)
	for _, args := range [][]string{{"--dry-run"}, nil} {
		res := h.land(1, args...)
		mustContain(t, "dirty "+args0(args), res.Reason, "uncommitted changes", "in: api",
			"--keep-workflow")
	}

	res := h.land(0, "--keep-workflow")
	if res.Outcome != featurerun.LandLanded || res.WorkflowRemoved || res.WorkflowError != "" {
		t.Fatalf("land --keep-workflow = %+v", res)
	}
	sameIDs(t, "closed", res.Closed, "px-e1.1", "px-e1.2", "px-e1.3", "px-e1")
	if body, _ := os.ReadFile(edited); string(body) != "edited\n" {
		t.Errorf("the uncommitted change is gone: %q", body)
	}
}

func args0(args []string) string {
	if len(args) == 0 {
		return "land"
	}
	return args[0]
}

// A clean worktree at the merged commit: the land goes on and removes the
// workflow, as before.
func TestFeatureLandResumeRemovesCleanWorkflow(t *testing.T) {
	h := newLandHarness(t)
	wt, _ := closeFailed(h)
	if dry := h.land(0, "--dry-run"); dry.Outcome != featurerun.LandWouldLand {
		t.Fatalf("dry run = %+v", dry)
	}
	res := h.land(0)
	if res.Outcome != featurerun.LandLanded || !res.WorkflowRemoved {
		t.Fatalf("land = %+v", res)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Errorf("the worktree is still there: %v", err)
	}
}

// A restart in the close finishes the land unattended; work
// made after the merge keeps the workflow, with the reason.
func TestFeatureLandRestartKeepsLaterWork(t *testing.T) {
	restart := func(t *testing.T, change func(h *featureHarness, wt string)) *featurerun.Run {
		h := newLandHarness(t)
		wt, _ := closeFailed(h)
		change(h, wt)
		run := h.run("fr1")
		h.crash(run.Land) // in the close step, as close_failed left it
		sameIDs(t, "bd closes", h.closes(), "px-e1.1", "px-e1.2", "px-e1.3", "px-e1")
		run = h.run("fr1")
		if run.State != featurerun.StateLanded || run.Land.WorkflowRemoved {
			t.Fatalf("after the restart: %s %+v", run.State, run.Land)
		}
		if _, err := os.Stat(wt); err != nil {
			t.Fatalf("the worktree is gone: %v", err)
		}
		return run
	}
	t.Run("a commit on the branch", func(t *testing.T) {
		run := restart(t, func(h *featureHarness, wt string) { commitFile(t, wt, "later.txt", "later\n") })
		mustContain(t, "workflow error", run.Land.WorkflowError, "the workflow is kept",
			"an earlier land merged api")
	})
	t.Run("an untracked file", func(t *testing.T) {
		run := restart(t, func(h *featureHarness, wt string) {
			if err := os.WriteFile(filepath.Join(wt, "notes.txt"), []byte("mine\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		})
		mustContain(t, "workflow error", run.Land.WorkflowError, "the workflow is kept", "uncommitted changes",
			"in: api")
	})
	t.Run("a commit in a repo with nothing to land", func(t *testing.T) {
		run := restart(t, func(h *featureHarness, _ string) { h.commitIn("fr1", "web", "later.txt", "later\n") })
		mustContain(t, "workflow error", run.Land.WorkflowError, "web had nothing to land")
	})
}
