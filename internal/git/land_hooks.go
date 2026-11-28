package git

// What the pre-land hooks and the push of a feature run's land need
// (docs/plans/beads-feature-runs.md, sections 3.6 and 6c). Nothing here
// changes a working tree.

import (
	"context"
	"strconv"
	"strings"
	"time"
)

// TreeEntries are the names of the entries (files and directories) directly
// in dir at commit; none when dir is not there.
func TreeEntries(ctx context.Context, repo, commit, dir string) ([]string, error) {
	dir = strings.TrimSuffix(dir, "/") + "/"
	out, err := landGit(ctx, repo, "", "ls-tree", "--name-only", "-z", commit, "--", dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, path := range strings.Split(out, "\x00") {
		if name, ok := strings.CutPrefix(path, dir); ok && name != "" {
			names = append(names, name)
		}
	}
	return names, nil
}

// AddedFiles are the paths that to has and from has not, without rename
// detection: a renamed file counts as added.
func AddedFiles(ctx context.Context, repo, from, to string) ([]string, error) {
	out, err := landGit(ctx, repo, "", "diff", "--name-only", "--no-renames", "--diff-filter=A", "-z", from, to)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// MergeBase is the best common ancestor of a and b.
func MergeBase(ctx context.Context, repo, a, b string) (string, error) {
	return landGit(ctx, repo, "", "merge-base", a, b)
}

// PushCommit pushes commit to branch on remote, never by force: a remote
// branch that has commits that commit lacks refuses it. It never prompts
// for credentials and gives up after timeout.
func PushCommit(ctx context.Context, repo, remote, commit, branch string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, err := landGit(ctx, repo, "", "push", "--porcelain", remote, commit+":refs/heads/"+branch)
	return err
}

// WorktreeHead is what the worktree dir has checked out: the branch (empty
// when HEAD is detached) and the commit.
func WorktreeHead(ctx context.Context, dir string) (branch, commit string, err error) {
	commit, err = landGit(ctx, dir, "", "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", "", err
	}
	return SymbolicHead(ctx, dir), commit, nil
}

// CommitsBetween are the commits that to has and from has not, newest
// first, at most limit of them.
func CommitsBetween(ctx context.Context, repo, from, to string, limit int) ([]string, error) {
	out, err := landGit(ctx, repo, "", "rev-list", "--max-count="+strconv.Itoa(limit), to, "^"+from)
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}
