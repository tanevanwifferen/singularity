package git

// The git steps of a feature run's land (docs/plans/beads-feature-runs.md,
// section 3.6). None of them touches a working tree except where it says so,
// and none of them moves a branch without checking where it was.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// ErrRefMoved means a branch was not where the caller saw it, so it was not
// moved.
var ErrRefMoved = errors.New("the branch moved")

// landGit runs git in dir and returns its trimmed stdout. The error carries
// git's stderr.
func landGit(ctx context.Context, dir string, stdin string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	out := strings.TrimSpace(stdout.String())
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = out
		}
		return out, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
	}
	return out, nil
}

func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

// IsAncestor reports whether commit a is an ancestor of commit b, or b
// itself.
func IsAncestor(ctx context.Context, repo, a, b string) (bool, error) {
	_, err := landGit(ctx, repo, "", "merge-base", "--is-ancestor", a, b)
	switch {
	case err == nil:
		return true, nil
	case exitCode(err) == 1:
		return false, nil
	}
	return false, err
}

// MergeTreeConflicts computes the merge of theirs into ours without a
// working tree (git merge-tree --write-tree, git 2.38 or later). It returns
// the files that would conflict; none means it merges cleanly.
func MergeTreeConflicts(ctx context.Context, repo, ours, theirs string) ([]string, error) {
	out, err := landGit(ctx, repo, "", "merge-tree", "--write-tree", "--name-only", "--no-messages", ours, theirs)
	if err != nil && exitCode(err) != 1 {
		return nil, err
	}
	if err == nil {
		return nil, nil
	}
	lines := strings.Split(out, "\n")
	var files []string
	for _, line := range lines[1:] {
		if line = strings.TrimSpace(line); line != "" {
			files = append(files, line)
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("git merge-tree %s %s reports a conflict and names no file", ours, theirs)
	}
	return files, nil
}

// CommitTree makes a commit with the tree of treeOf and the parents given,
// and returns its hash. No working tree, index or branch changes.
func CommitTree(ctx context.Context, repo, treeOf string, parents []string, message string) (string, error) {
	args := []string{"commit-tree", treeOf + "^{tree}"}
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	return landGit(ctx, repo, message, append(args, "-F", "-")...)
}

// UpdateRef moves ref from old to new, only while it is at old. A ref that
// moved meanwhile is ErrRefMoved, and is left alone.
func UpdateRef(ctx context.Context, repo, ref, newHash, old, reason string) error {
	_, err := landGit(ctx, repo, "", "update-ref", "-m", reason, ref, newHash, old)
	if err != nil {
		if now, rerr := ResolveCommit(repo, ref); rerr == nil && now != old {
			return fmt.Errorf("%w: %s is at %s, not at %s", ErrRefMoved, ref, now, old)
		}
	}
	return err
}

// CheckedOutAt is the worktree of repo that has the local branch checked
// out, or "" when none has.
func CheckedOutAt(ctx context.Context, repo, branch string) (string, error) {
	out, err := landGit(ctx, repo, "", "worktree", "list", "--porcelain")
	if err != nil {
		return "", err
	}
	path := ""
	for _, line := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			path = p
		}
		if line == "branch refs/heads/"+branch {
			return path, nil
		}
	}
	return "", nil
}

// TrackedChanges lists the staged and unstaged changes to tracked files in
// the worktree dir, as git status --porcelain does; untracked files are not
// listed. Empty means clean.
func TrackedChanges(ctx context.Context, dir string) (string, error) {
	return landGit(ctx, dir, "", "status", "--porcelain", "--untracked-files=no")
}

// OperationInProgress names a merge, rebase, cherry-pick, revert or bisect
// that is not finished in the worktree dir, or "".
func OperationInProgress(ctx context.Context, dir string) string {
	for _, op := range []struct{ path, name string }{
		{"MERGE_HEAD", "a merge"}, {"rebase-merge", "a rebase"}, {"rebase-apply", "a rebase or am"},
		{"CHERRY_PICK_HEAD", "a cherry-pick"}, {"REVERT_HEAD", "a revert"}, {"BISECT_LOG", "a bisect"},
	} {
		path, err := landGit(ctx, dir, "", "rev-parse", "--path-format=absolute", "--git-path", op.path)
		if err != nil {
			continue
		}
		if _, err := os.Stat(path); err == nil {
			return op.name
		}
	}
	return ""
}

// FastForwardCheckout moves the branch that the worktree dir has checked out
// from expect to to, with its index and files, as git merge --ff-only does.
// It refuses, and changes nothing, when HEAD is not at expect, when tracked
// files have changes, or when an operation is in progress. git itself
// refuses to overwrite an untracked file.
func FastForwardCheckout(ctx context.Context, dir, branch, expect, to string) error {
	head, err := landGit(ctx, dir, "", "symbolic-ref", "-q", "HEAD")
	if err != nil || head != "refs/heads/"+branch {
		return fmt.Errorf("%s no longer has %s checked out", dir, branch)
	}
	if tip, err := ResolveCommit(dir, "HEAD"); err != nil || tip != expect {
		return fmt.Errorf("%w: %s is at %s in %s, not at %s", ErrRefMoved, branch, tip, dir, expect)
	}
	if op := OperationInProgress(ctx, dir); op != "" {
		return fmt.Errorf("%s has %s in progress", dir, op)
	}
	if changes, err := TrackedChanges(ctx, dir); err != nil || changes != "" {
		return fmt.Errorf("%s has uncommitted changes to tracked files: %s", dir, oneLineList(changes, err))
	}
	if _, err := landGit(ctx, dir, "", "merge", "--ff-only", "--no-overwrite-ignore", "--no-edit", to); err != nil {
		return err
	}
	if tip, err := ResolveCommit(dir, "refs/heads/"+branch); err != nil || tip != to {
		return fmt.Errorf("after the fast-forward %s is at %s in %s, not at %s", branch, tip, dir, to)
	}
	return nil
}

func oneLineList(s string, err error) string {
	if err != nil {
		return err.Error()
	}
	return strings.ReplaceAll(s, "\n", "; ")
}

// MergeIntoWorktree merges ref into the branch checked out in worktree with
// a merge commit. On a failure it aborts the merge, so the worktree is as it
// was, and returns the files that conflicted, if any.
func MergeIntoWorktree(ctx context.Context, worktree, ref, message string) ([]string, error) {
	_, err := landGit(ctx, worktree, "", "merge", "--no-ff", "--no-edit", "-m", message, ref)
	if err == nil {
		return nil, nil
	}
	conflicts, _ := getConflictingFiles(worktree)
	if abortErr := AbortMerge(ctx, worktree); abortErr != nil {
		err = errors.Join(err, abortErr)
	}
	return conflicts, err
}

// AbortMerge aborts a merge that is in progress in the worktree, if any.
func AbortMerge(ctx context.Context, worktree string) error {
	if OperationInProgress(ctx, worktree) != "a merge" {
		return nil
	}
	_, err := landGit(ctx, worktree, "", "merge", "--abort")
	return err
}

// SymbolicHead is the branch the worktree dir has checked out, or "" when
// HEAD is detached.
func SymbolicHead(ctx context.Context, dir string) string {
	head, err := landGit(ctx, dir, "", "symbolic-ref", "-q", "--short", "HEAD")
	if err != nil {
		return ""
	}
	return head
}
