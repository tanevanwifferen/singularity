package project

import (
	"fmt"
	"sort"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/git"
)

// Where a workflow's new branch is cut from. The empty value is the usual
// start: the freshly fetched origin/<default>.
const (
	BaseOrigin = "origin"
	// BaseLocal cuts from the local default branch, which may hold commits
	// origin does not have. A feature run does this, because it lands into
	// that branch.
	BaseLocal = "local"
)

// CheckBase verifies that a branch can be cut as fw.Base asks in every repo.
// It changes nothing.
func (fw *FeatureWorkflow) CheckBase() error {
	switch fw.Base {
	case "", BaseOrigin:
		return nil
	case BaseLocal:
	default:
		return fmt.Errorf("unknown base %q (use %s or %s)", fw.Base, BaseOrigin, BaseLocal)
	}
	var missing []string
	for _, wr := range fw.repoSnapshot() {
		if branch := resolveDefaultBranch(wr); !git.BranchExists(wr.OriginalPath, branch) {
			missing = append(missing, fmt.Sprintf("%s (%s)", wr.RepoName, branch))
		}
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Strings(missing)
	return &NoLocalBaseError{Repos: missing}
}

// NoLocalBaseError names the repos that have no local default branch to cut
// from.
type NoLocalBaseError struct{ Repos []string }

func (e *NoLocalBaseError) Error() string {
	return "no local default branch to cut from in: " + strings.Join(e.Repos, ", ") +
		"; create it (git branch <default> origin/<default>) or fix the project's default_branch"
}

// dropOrphanBranch removes the branch that a failed `git worktree add -b`
// leaves behind: git creates it before it finds that it cannot use the path.
// The branch did not exist before the call, and it is removed only while it
// is still at the start point; git itself refuses one that is checked out.
func dropOrphanBranch(repoPath, branch, startPoint string) {
	if startPoint == "" {
		startPoint = "HEAD"
	}
	tip, tipErr := git.ResolveCommit(repoPath, "refs/heads/"+branch)
	start, startErr := git.ResolveCommit(repoPath, startPoint)
	if tipErr == nil && startErr == nil && tip == start {
		_ = git.DeleteBranch(repoPath, branch, true)
	}
}

// localStart is the start point of a branch cut from the local default
// branch, and what is worth a warning about it. fetchWarning is set when
// origin could not be refreshed.
func localStart(repoPath, defaultBranch, fetchWarning string) (startPoint, warning string) {
	startPoint = "refs/heads/" + defaultBranch
	var warnings []string
	if fetchWarning != "" {
		warnings = append(warnings, fetchWarning)
	}
	if upstream := "refs/remotes/origin/" + defaultBranch; git.RefExists(repoPath, upstream) {
		if behind, err := git.CountCommits(repoPath, startPoint, upstream); err == nil && behind > 0 {
			warnings = append(warnings, fmt.Sprintf("local %s is %d commit(s) behind origin/%s; "+
				"the branch starts from local %s", defaultBranch, behind, defaultBranch, defaultBranch))
		}
	}
	return startPoint, strings.Join(warnings, "; ")
}

// Discard undoes a create of fw: it removes the worktrees this workflow
// created and its local branch in those repos. Unlike RemoveAllWorktrees it
// never touches a remote, because a branch that was just cut was never
// pushed, so an unreachable remote cannot make the undo fail.
func (fw *FeatureWorkflow) Discard() error {
	var repos []*WorkflowRepo
	for _, wr := range fw.repoSnapshot() {
		if wr.WorktreeCreated {
			repos = append(repos, wr)
		}
	}
	var failed []string
	forEachRepoByDepth(repos, true, func(wr *WorkflowRepo) {
		err := git.RemoveWorktree(wr.OriginalPath, wr.WorktreePath, true)
		if err == nil {
			err = git.DeleteBranch(wr.OriginalPath, fw.BranchName, true)
		}
		fw.mu.Lock()
		defer fw.mu.Unlock()
		if err != nil {
			wr.Error = fmt.Sprintf("discard: %v", err)
			failed = append(failed, wr.RepoName+": "+err.Error())
			return
		}
		wr.WorktreeCreated = false
	})
	fw.removeWorkflowDirs()
	if len(failed) > 0 {
		sort.Strings(failed)
		return fmt.Errorf("discard workflow %s: %s", fw.BranchName, strings.Join(failed, "; "))
	}
	return nil
}
