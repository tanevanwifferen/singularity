package local

// A pre-land hook that commits (M5 review, finding a). A hook only detects
// (open question 5), so a hook that moves HEAD in a worktree of the run (a
// commit, a reset, a checkout) fails, also with exit 0 and a clean `git
// status`. Its commits are not taken off: the daemon removes nothing that
// it cannot tell is whose. Instead a land refuses to merge them while the
// branch has them, because no review saw them; an update flow brings a
// change that is wanted back, under review.

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/git"
)

// worktreeHead is what a worktree has checked out.
type worktreeHead struct {
	branch, commit string
}

func (h worktreeHead) String() string {
	branch := h.branch
	if branch == "" {
		branch = "(detached)"
	}
	return branch + "@" + short(h.commit)
}

// runHeads is, per repo of the run, what its worktree has checked out.
func runHeads(ctx context.Context, run *featurerun.Run) (map[string]worktreeHead, error) {
	out := map[string]worktreeHead{}
	for name, repo := range run.Repos {
		branch, commit, err := git.WorktreeHead(ctx, repo.Worktree)
		if err != nil {
			return nil, fmt.Errorf("the HEAD of the worktree of %s (%s): %w", name, repo.Worktree, err)
		}
		out[name] = worktreeHead{branch: branch, commit: commit}
	}
	return out, nil
}

// headMoves are the worktrees whose HEAD is not what it was before a hook,
// with the commits that HEAD has now and had not then. When HEAD cannot be
// read after the hook, or its commits not listed, it fails closed: the
// move names what is known, and the commit HEAD is at counts as the hook's.
func headMoves(ctx context.Context, run *featurerun.Run, before map[string]worktreeHead) []featurerun.HeadMove {
	var out []featurerun.HeadMove
	for _, name := range slices.Sorted(maps.Keys(before)) {
		was := before[name]
		move := featurerun.HeadMove{Repo: name, Before: was.String(), BeforeCommit: was.commit}
		branch, commit, err := git.WorktreeHead(ctx, run.Repos[name].Worktree)
		if err != nil {
			move.After = "unknown (" + err.Error() + ")"
			out = append(out, move)
			continue
		}
		now := worktreeHead{branch: branch, commit: commit}
		if now == was {
			continue
		}
		move.After = now.String()
		commits, err := git.CommitsBetween(ctx, run.Repos[name].Worktree, was.commit, now.commit, maxChangedShown)
		if err != nil {
			commits = []string{now.commit}
		}
		move.Commits = commits
		out = append(out, move)
	}
	return out
}

// movesText is a line per move, for a hook's output.
func movesText(moves []featurerun.HeadMove) string {
	lines := make([]string, len(moves))
	for i, m := range moves {
		lines[i] = fmt.Sprintf("%s: %s -> %s", m.Repo, m.Before, m.After)
		if len(m.Commits) > 0 {
			shorts := make([]string, len(m.Commits))
			for j, c := range m.Commits {
				shorts[j] = short(c)
			}
			lines[i] += fmt.Sprintf(", new commit(s): %s", strings.Join(shorts, ", "))
		}
	}
	return strings.Join(lines, "\n")
}

// hookCommitsRefusal is why a land must not merge the run's branch, or "":
// a hook of the last land made commits that the branch still has. A commit
// that git does not know any more is not on the branch.
func hookCommitsRefusal(ctx context.Context, run *featurerun.Run) string {
	if run.Land == nil {
		return ""
	}
	for _, name := range slices.Sorted(maps.Keys(run.Land.Repos)) {
		for _, h := range run.Land.Repos[name].Hooks {
			for _, m := range h.Moved {
				repo, ok := run.Repos[m.Repo]
				if !ok {
					continue
				}
				var still []string
				for _, c := range m.Commits {
					if in, err := git.IsAncestor(ctx, repo.Path, c, "refs/heads/"+run.Branch); err == nil && in {
						still = append(still, short(c))
					}
				}
				if len(still) == 0 {
					continue
				}
				return fmt.Sprintf("the pre-land hook %s of land attempt %d (run for %s) made commits on the "+
					"run's branch in %s that no review saw: %s. A hook only detects, and a land does not merge "+
					"them. Look at them (git log %s..%s in %s) and take them off the branch (git reset --keep %s "+
					"in that worktree, when nothing came after them); a change that is wanted comes back with "+
					"`singl feature flow --run %s --update`, under review", h.Name, run.Land.Attempt, name, m.Repo,
					strings.Join(still, ", "), short(m.BeforeCommit), run.Branch, repo.Worktree,
					short(m.BeforeCommit), run.ID)
			}
		}
	}
	return ""
}
