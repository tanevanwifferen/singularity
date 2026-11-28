package beadsync

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	gitTimeout = 15 * time.Second
	repoDepth  = 4
)

// ErrNoNewCommit means the work directory holds no commit made by the work:
// there is no hash a close reason could truthfully name.
var ErrNoNewCommit = errors.New("no new commit")

// WorkSpan is what tells the commits of one piece of work from the others
// made in the same directory.
type WorkSpan struct {
	// Since is when the work was created, Until when it ended (zero: no
	// end known). Later commits in the directory are some other work's.
	Since, Until time.Time
	// Heads is SnapshotHeads from before the work ran; may be nil.
	Heads map[string]string
}

// covers reports whether a commit made at the Unix time secs can be the
// work's. Commit times have whole seconds.
func (w WorkSpan) covers(secs int64) bool {
	return secs >= w.Since.Unix() && (w.Until.IsZero() || secs <= w.Until.Unix())
}

// commitRef is the commit of the work in one repository.
type commitRef struct {
	rel  string
	hash string
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s in %s: %w", args[0], dir, err)
	}
	return strings.TrimSpace(string(out)), nil
}

func headOf(ctx context.Context, dir string) (string, error) {
	return runGit(ctx, dir, "log", "-1", "--format=%H")
}

// repoDirs lists the git repositories at and below dir. A work directory may
// be a repository, hold nested ones, or both: a workflow directory is a
// plain directory with one worktree per repo.
func repoDirs(dir string, depth int) []string {
	var out []string
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		out = append(out, dir)
	}
	if depth <= 0 {
		return out
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || e.Name() == "node_modules" || e.Name() == "vendor" {
			continue
		}
		out = append(out, repoDirs(filepath.Join(dir, e.Name()), depth-1)...)
	}
	return out
}

// workRepos is repoDirs, or dir itself when there is no repository at or
// below it: dir may be a directory inside one.
func workRepos(dir string) []string {
	if repos := repoDirs(dir, repoDepth); len(repos) > 0 {
		return repos
	}
	return []string{dir}
}

func relTo(dir, repo string) string {
	rel, err := filepath.Rel(dir, repo)
	if err != nil {
		return repo
	}
	return rel
}

// SnapshotHeads records the HEAD of every repository in dir, keyed by its
// path relative to dir, with "" for one without a readable commit. It is
// taken before an agent runs, and WorkDirCommits compares against it.
func SnapshotHeads(ctx context.Context, dir string) map[string]string {
	heads := map[string]string{}
	for _, repo := range workRepos(dir) {
		hash, err := headOf(ctx, repo)
		if err != nil {
			hash = ""
		}
		heads[relTo(dir, repo)] = hash
	}
	return heads
}

// historyDepth bounds the search for the work's commit when there is no
// recorded start to stop at.
const historyDepth = "--max-count=1000"

// lastCommitIn returns the newest commit of revs that the span covers, or ""
// when there is none.
func lastCommitIn(ctx context.Context, repo, revs string, span WorkSpan) (string, error) {
	out, err := runGit(ctx, repo, "log", historyDepth, "--format=%H %ct", revs)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(out, "\n") {
		hash, stamp, ok := strings.Cut(line, " ")
		secs, err := strconv.ParseInt(stamp, 10, 64)
		if ok && err == nil && span.covers(secs) {
			return hash, nil
		}
	}
	return "", nil
}

// newCommitOf is the commit of the work in one repository whose HEAD was
// before at the start ("" when it had none, or none is known), or "" when
// HEAD has no commit of the work.
func newCommitOf(ctx context.Context, repo, before string, span WorkSpan) (string, error) {
	head, err := headOf(ctx, repo)
	if err != nil {
		// A repository that had commits must still be readable.
		if before != "" || ctx.Err() != nil {
			return "", err
		}
		return "", nil // a repository without commits has nothing to name
	}
	revs := head
	if before != "" {
		if before == head {
			return "", nil
		}
		revs = before + ".." + head
	}
	return lastCommitIn(ctx, repo, revs, span)
}

// WorkDirCommits describes the commit the work in dir ended at, for a bead's
// close reason: "commit <hash>" for one repository, else one hash for each
// repository the work committed to.
//
// A repository counts only when HEAD has a commit, made within the span,
// that it did not have at the start; the newest such commit is named, which
// is HEAD unless something else was committed after the work ended. Moving
// HEAD to older work (a reset, a checkout) adds none. When no repository
// counts the answer is ErrNoNewCommit, never an unrelated hash. Any other
// error is worth retrying.
func WorkDirCommits(ctx context.Context, dir string, span WorkSpan) (string, error) {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%w: the work directory %s no longer exists", ErrNoNewCommit, dir)
	}
	repos := workRepos(dir)
	var made []commitRef
	for _, repo := range repos {
		rel := relTo(dir, repo)
		hash, err := newCommitOf(ctx, repo, span.Heads[rel], span)
		if err != nil {
			return "", err
		}
		if hash != "" {
			made = append(made, commitRef{rel: rel, hash: hash})
		}
	}
	switch {
	case len(made) == 0:
		return "", fmt.Errorf("%w in %s from the work", ErrNoNewCommit, dir)
	case len(made) == 1 && len(repos) == 1 && repos[0] == dir:
		return "commit " + made[0].hash, nil
	case len(made) == 1:
		return fmt.Sprintf("commit %s (%s)", made[0].hash, made[0].rel), nil
	}
	parts := make([]string, len(made))
	for i, c := range made {
		parts[i] = c.rel + " " + c.hash
	}
	return "commits " + strings.Join(parts, ", "), nil
}
