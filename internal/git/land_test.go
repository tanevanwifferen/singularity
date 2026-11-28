package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// landRepo is a repo on main with a branch feat that has one commit more.
func landRepo(t *testing.T) (dir, main, feat string) {
	t.Helper()
	for _, kv := range [][2]string{{"GIT_AUTHOR_NAME", "t"}, {"GIT_AUTHOR_EMAIL", "t@example.invalid"},
		{"GIT_COMMITTER_NAME", "t"}, {"GIT_COMMITTER_EMAIL", "t@example.invalid"}, {"GIT_CONFIG_GLOBAL", "/dev/null"}} {
		t.Setenv(kv[0], kv[1])
	}
	dir = t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	createFile(t, dir, "a.txt", "a\n")
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "a")
	runGit(t, dir, "branch", "feat")
	runGit(t, dir, "checkout", "-q", "feat")
	createFile(t, dir, "b.txt", "b\n")
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "b")
	runGit(t, dir, "checkout", "-q", "main")
	main, _ = ResolveCommit(dir, "main")
	feat, _ = ResolveCommit(dir, "feat")
	return dir, main, feat
}

func TestMergeTreeConflicts(t *testing.T) {
	ctx := context.Background()
	dir, _, _ := landRepo(t)
	if files, err := MergeTreeConflicts(ctx, dir, "feat", "main"); err != nil || files != nil {
		t.Fatalf("clean merge: %v %v", files, err)
	}
	createFile(t, dir, "b.txt", "other\n")
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "conflict")
	files, err := MergeTreeConflicts(ctx, dir, "feat", "main")
	if err != nil || strings.Join(files, ",") != "b.txt" {
		t.Fatalf("conflict: %v %v", files, err)
	}
}

func TestUpdateRefIsACompareAndSwap(t *testing.T) {
	ctx := context.Background()
	dir, main, feat := landRepo(t)
	runGit(t, dir, "checkout", "-q", "--detach")
	err := UpdateRef(ctx, dir, "refs/heads/main", feat, feat, "test")
	if !errors.Is(err, ErrRefMoved) {
		t.Fatalf("a wrong old value: %v", err)
	}
	if now, _ := ResolveCommit(dir, "main"); now != main {
		t.Fatalf("main moved to %s", now)
	}
	if err := UpdateRef(ctx, dir, "refs/heads/main", feat, main, "test"); err != nil {
		t.Fatal(err)
	}
	if where, err := CheckedOutAt(ctx, dir, "main"); err != nil || where != "" {
		t.Errorf("checked out at %q %v", where, err)
	}
}

// A fast-forward of a checked-out branch moves its files and index, and
// refuses, changing nothing, when tracked files have changes, when HEAD is
// not where the caller saw it, or when an untracked file is in the way.
func TestFastForwardCheckout(t *testing.T) {
	ctx := context.Background()
	dir, main, feat := landRepo(t)
	resolved, _ := filepath.EvalSymlinks(dir)
	if where, _ := CheckedOutAt(ctx, dir, "main"); where != resolved && where != dir {
		t.Fatalf("checked out at %q", where)
	}
	createFile(t, dir, "a.txt", "changed\n")
	if err := FastForwardCheckout(ctx, dir, "main", main, feat); err == nil ||
		!strings.Contains(err.Error(), "uncommitted changes") {
		t.Fatalf("dirty: %v", err)
	}
	runGit(t, dir, "checkout", "--", "a.txt")
	if err := FastForwardCheckout(ctx, dir, "main", feat, feat); !errors.Is(err, ErrRefMoved) {
		t.Fatalf("HEAD elsewhere: %v", err)
	}
	createFile(t, dir, "b.txt", "mine\n")
	if err := FastForwardCheckout(ctx, dir, "main", main, feat); err == nil {
		t.Fatal("an untracked file in the way was overwritten")
	}
	if body, _ := os.ReadFile(filepath.Join(dir, "b.txt")); string(body) != "mine\n" {
		t.Fatalf("b.txt = %q", body)
	}
	if now, _ := ResolveCommit(dir, "main"); now != main {
		t.Fatal("main moved on a refusal")
	}
	// An ignored file in the way: git merge overwrites it by default.
	exclude := filepath.Join(dir, ".git", "info", "exclude")
	if err := os.WriteFile(exclude, []byte("b.txt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	createFile(t, dir, "b.txt", "secret\n")
	if err := FastForwardCheckout(ctx, dir, "main", main, feat); err == nil {
		t.Fatal("an ignored file in the way was overwritten")
	}
	if body, _ := os.ReadFile(filepath.Join(dir, "b.txt")); string(body) != "secret\n" {
		t.Fatalf("ignored b.txt = %q", body)
	}
	if now, _ := ResolveCommit(dir, "main"); now != main {
		t.Fatal("main moved on a refusal")
	}
	os.Remove(exclude)
	os.Remove(filepath.Join(dir, "b.txt"))
	if err := FastForwardCheckout(ctx, dir, "main", main, feat); err != nil {
		t.Fatal(err)
	}
	if body, _ := os.ReadFile(filepath.Join(dir, "b.txt")); string(body) != "b\n" {
		t.Errorf("the files did not move: %q", body)
	}
	if out, _ := landGit(ctx, dir, "", "status", "--porcelain"); out != "" {
		t.Errorf("not clean: %s", out)
	}
}
