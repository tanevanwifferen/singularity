package beadsync

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
)

func headHash(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// commitAt adds an empty commit dated at.
func commitAt(t *testing.T, dir string, at time.Time) string {
	t.Helper()
	t.Setenv("GIT_COMMITTER_DATE", fmt.Sprintf("@%d +0000", at.Unix()))
	beadstest.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid",
		"commit", "-q", "--allow-empty", "-m", "work")
	return headHash(t, dir)
}

func noNewCommit(t *testing.T, what, got string, err error) {
	t.Helper()
	if !errors.Is(err, ErrNoNewCommit) || got != "" {
		t.Errorf("%s: %q, %v; want ErrNoNewCommit and no hash", what, got, err)
	}
}

func TestWorkDirCommitsSingleRepo(t *testing.T) {
	ctx := context.Background()
	repo := filepath.Join(t.TempDir(), "repo")
	beadstest.GitRepo(t, repo)
	old := headHash(t, repo)

	// The commit there before the work is not the work's, even when it was
	// made in the very second the work was created.
	since := time.Now()
	start := SnapshotHeads(ctx, repo)
	if start["."] != old {
		t.Fatalf("snapshot = %v", start)
	}
	got, err := WorkDirCommits(ctx, repo, WorkSpan{Since: since, Heads: start})
	noNewCommit(t, "HEAD unchanged", got, err)
	// Without a snapshot the commit time decides.
	got, err = WorkDirCommits(ctx, repo, WorkSpan{Since: since.Add(time.Hour)})
	noNewCommit(t, "HEAD older than the work", got, err)

	fresh := commitAt(t, repo, since.Add(time.Minute))
	for name, snapshot := range map[string]map[string]string{"snapshot": start, "no snapshot": nil} {
		if got, err = WorkDirCommits(ctx, repo, WorkSpan{Since: since, Heads: snapshot}); err != nil || got != "commit "+fresh {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}

	// Moving HEAD to other, older work is not a new commit.
	later := SnapshotHeads(ctx, repo)
	beadstest.Git(t, repo, "reset", "-q", "--hard", old)
	got, err = WorkDirCommits(ctx, repo, WorkSpan{Since: since, Heads: later})
	noNewCommit(t, "HEAD moved back", got, err)

	// A directory inside a repository is read through it.
	sub := filepath.Join(repo, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	inner := SnapshotHeads(ctx, sub)
	fresh = commitAt(t, repo, since.Add(time.Minute))
	if got, err = WorkDirCommits(ctx, sub, WorkSpan{Since: since, Heads: inner}); err != nil || got != "commit "+fresh {
		t.Errorf("subdirectory: %q, %v", got, err)
	}
}

// The sweep can run after other work has committed in the directory: after a
// restart, a bd retry, or the next task of a queue. Those commits are not
// the work's.
func TestWorkDirCommitsIgnoresLaterWork(t *testing.T) {
	ctx := context.Background()
	repo := filepath.Join(t.TempDir(), "repo")
	beadstest.GitRepo(t, repo)
	since := time.Now()
	span := WorkSpan{Since: since, Until: since.Add(time.Minute), Heads: SnapshotHeads(ctx, repo)}

	// The work committed nothing; somebody else did, after it ended.
	commitAt(t, repo, since.Add(time.Hour))
	for name, s := range map[string]WorkSpan{"snapshot": span, "no snapshot": {Since: since.Add(time.Second), Until: span.Until}} {
		got, err := WorkDirCommits(ctx, repo, s)
		noNewCommit(t, "only later work, "+name, got, err)
	}

	// The work did commit, below the later commit.
	beadstest.Git(t, repo, "reset", "-q", "--hard", span.Heads["."])
	mine := commitAt(t, repo, since.Add(30*time.Second))
	commitAt(t, repo, since.Add(time.Hour))
	if got, err := WorkDirCommits(ctx, repo, span); err != nil || got != "commit "+mine {
		t.Errorf("work below later work: %q, %v; want %s", got, err, mine)
	}
}

// A workflow directory: only the repos committed to by the work are named.
func TestWorkDirCommitsWorkflowDir(t *testing.T) {
	ctx := context.Background()
	wf := t.TempDir()
	api, web := filepath.Join(wf, "api"), filepath.Join(wf, "group", "web")
	beadstest.GitRepo(t, api)
	beadstest.GitRepo(t, web)
	since := time.Now()
	start := SnapshotHeads(ctx, wf)

	got, err := WorkDirCommits(ctx, wf, WorkSpan{Since: since, Heads: start})
	noNewCommit(t, "nothing new", got, err)

	webHead := commitAt(t, web, since.Add(time.Minute))
	got, err = WorkDirCommits(ctx, wf, WorkSpan{Since: since, Heads: start})
	if err != nil || got != fmt.Sprintf("commit %s (%s)", webHead, filepath.Join("group", "web")) {
		t.Errorf("one new commit: %q, %v", got, err)
	}
	apiHead := commitAt(t, api, since.Add(time.Minute))
	got, err = WorkDirCommits(ctx, wf, WorkSpan{Since: since, Heads: start})
	if err != nil || !strings.HasPrefix(got, "commits ") || !strings.Contains(got, apiHead) || !strings.Contains(got, webHead) {
		t.Errorf("two new commits: %q, %v", got, err)
	}
}

func TestWorkDirCommitsWithNothingToRead(t *testing.T) {
	ctx := context.Background()
	got, err := WorkDirCommits(ctx, filepath.Join(t.TempDir(), "gone"), WorkSpan{Since: time.Now()})
	noNewCommit(t, "missing directory", got, err)
	got, err = WorkDirCommits(ctx, t.TempDir(), WorkSpan{Since: time.Now()})
	noNewCommit(t, "not a repository", got, err)

	// A repository that had commits and cannot be read now is worth another
	// try, not a verdict on the work.
	repo := filepath.Join(t.TempDir(), "repo")
	beadstest.GitRepo(t, repo)
	start := SnapshotHeads(ctx, repo)
	if err := os.RemoveAll(filepath.Join(repo, ".git")); err != nil {
		t.Fatal(err)
	}
	if _, err := WorkDirCommits(ctx, repo, WorkSpan{Since: time.Now(), Heads: start}); err == nil || errors.Is(err, ErrNoNewCommit) {
		t.Errorf("unreadable repository: %v", err)
	}
}
