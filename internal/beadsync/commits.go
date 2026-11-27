package beadsync

import (
	"context"
	"fmt"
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

// head is one repository's HEAD commit.
type head struct {
	rel  string
	hash string
	at   time.Time
}

func headOf(ctx context.Context, dir string) (string, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "log", "-1", "--format=%H %ct").Output()
	if err != nil {
		return "", time.Time{}, fmt.Errorf("git log in %s: %w", dir, err)
	}
	hash, stamp, ok := strings.Cut(strings.TrimSpace(string(out)), " ")
	secs, err := strconv.ParseInt(stamp, 10, 64)
	if !ok || err != nil {
		return "", time.Time{}, fmt.Errorf("unexpected git log output in %s", dir)
	}
	return hash, time.Unix(secs, 0), nil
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

// WorkDirCommits describes the commit the work in dir ended at, for a bead's
// close reason: "commit <hash>" for one repository. With several, it names
// the HEAD of each one committed to since the work started.
//
// It reads HEADs. When the commit step found nothing to commit, that is the
// commit the directory already was at.
func WorkDirCommits(ctx context.Context, dir string, since time.Time) (string, error) {
	repos := repoDirs(dir, repoDepth)
	if len(repos) == 0 || (len(repos) == 1 && repos[0] == dir) {
		hash, _, err := headOf(ctx, dir)
		if err != nil {
			return "", err
		}
		return "commit " + hash, nil
	}
	var all, fresh []head
	for _, repo := range repos {
		hash, at, err := headOf(ctx, repo)
		if err != nil {
			continue // a repository without commits has nothing to name
		}
		rel, rerr := filepath.Rel(dir, repo)
		if rerr != nil {
			rel = repo
		}
		h := head{rel: rel, hash: hash, at: at}
		all = append(all, h)
		// Commit times have whole seconds.
		if !at.Before(since.Truncate(time.Second)) {
			fresh = append(fresh, h)
		}
	}
	if len(fresh) == 0 {
		fresh = all
	}
	switch len(fresh) {
	case 0:
		return "", fmt.Errorf("no commit found below %s", dir)
	case 1:
		return fmt.Sprintf("commit %s (%s)", fresh[0].hash, fresh[0].rel), nil
	}
	parts := make([]string, len(fresh))
	for i, h := range fresh {
		parts[i] = h.rel + " " + h.hash
	}
	return "commits " + strings.Join(parts, ", "), nil
}
