package beads

// This file is THE resolution rule: which .beads directory belongs to a
// project, a repository or a path. The daemon runs it, and the CLI and the
// TUI reach it through the daemon, so there is one answer everywhere.
//
//   - A project's workspace is <project root>/.beads when that exists.
//   - Otherwise every project repo with its own .beads contributes one
//     workspace, tagged with the repo name.
//   - A repository outside any project resolves to its main checkout.
//   - A worktree always resolves to its main repository. It never uses a
//     .beads of its own: .beads/config.yaml is normally committed, so every
//     worktree HAS a .beads directory, one with no database in it.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/git"
)

// DirName is the beads directory inside a repository or project root.
const DirName = ".beads"

// RepoRef is the part of a project repo the resolution rule needs.
type RepoRef struct {
	Name string
	Path string
}

// ProjectRef is the part of a configured project the resolution rule needs.
type ProjectRef struct {
	Handle string
	Name   string
	// Root is the configured scan root, empty for a hand-written project.
	Root  string
	Repos []RepoRef
}

// MainRepoFunc maps a directory inside a git repository or worktree to the
// root of the main checkout. It fails for a directory outside git.
type MainRepoFunc func(dir string) (string, error)

// gitTimeout bounds the git calls of MainRepoOf, which runs inside daemon
// requests and agent dispatch.
const gitTimeout = 10 * time.Second

// MainRepoOf is the production MainRepoFunc.
func MainRepoOf(dir string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	common, err := git.MainRepoOfContext(ctx, dir)
	if err != nil {
		return "", err
	}
	// git.MainRepoOf answers the parent of the common git dir. That is the
	// main checkout for an ordinary repository, but not for a submodule or
	// a separate git dir, where the parent holds no .git entry. Those have
	// no worktree indirection to undo, so their own top level is right.
	if _, err := os.Stat(filepath.Join(common, ".git")); err == nil {
		return common, nil
	}
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--show-toplevel")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// mainOrSelf maps dir to its main checkout, or returns dir cleaned when it
// is not in a git repository.
func mainOrSelf(dir string, mainRepoOf MainRepoFunc) string {
	if mainRepoOf != nil {
		if main, err := mainRepoOf(dir); err == nil && main != "" {
			return filepath.Clean(main)
		}
	}
	return filepath.Clean(dir)
}

func hasBeadsDir(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, DirName))
	return err == nil && info.IsDir()
}

func workspaceAt(repo, dir string) Workspace {
	return Workspace{Repo: repo, Dir: dir, BeadsDir: filepath.Join(dir, DirName)}
}

// ProjectRoot is the directory whose .beads, if present, is the whole
// project's workspace: the configured scan root, else the single repo, else
// the deepest directory that contains every repo. It never answers the
// filesystem root or the user's home directory — bd keeps global state in
// ~/.beads, which is not any project's issue database.
func ProjectRoot(p ProjectRef) string {
	if p.Root != "" {
		return safeRoot(filepath.Clean(p.Root))
	}
	var paths []string
	for _, r := range p.Repos {
		if r.Path != "" {
			paths = append(paths, filepath.Clean(r.Path))
		}
	}
	switch len(paths) {
	case 0:
		return ""
	case 1:
		return safeRoot(paths[0])
	}
	root := filepath.Dir(paths[0])
	for _, path := range paths[1:] {
		for !within(path, root) {
			parent := filepath.Dir(root)
			if parent == root {
				break
			}
			root = parent
		}
	}
	return safeRoot(root)
}

func safeRoot(root string) string {
	if root == string(filepath.Separator) || root == "." {
		return ""
	}
	if home, err := os.UserHomeDir(); err == nil && root == filepath.Clean(home) {
		return ""
	}
	return root
}

// within reports whether path is dir or lies below it.
func within(path, dir string) bool {
	if dir == "" {
		return false
	}
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
}

// Resolve applies the rule and returns the candidate workspaces. With a
// project, repoPath is optional and only orders the result: the workspace of
// that repo comes first. Without a project, repoPath names a bare repo.
func Resolve(p *ProjectRef, repoPath string, mainRepoOf MainRepoFunc) []Workspace {
	if p == nil {
		if repoPath == "" {
			return nil
		}
		main := mainOrSelf(repoPath, mainRepoOf)
		if !hasBeadsDir(main) {
			return nil
		}
		return []Workspace{workspaceAt("", main)}
	}

	if root := ProjectRoot(*p); root != "" {
		// A project root that is itself a worktree follows the same rule
		// as any other worktree. A root that merely sits inside some
		// unrelated git checkout is left as it is.
		if isWorktree(root) {
			root = mainOrSelf(root, mainRepoOf)
		}
		if hasBeadsDir(root) {
			return []Workspace{workspaceAt("", root)}
		}
	}

	var out []Workspace
	seen := map[string]bool{}
	for _, r := range p.Repos {
		if r.Path == "" {
			continue
		}
		dir := filepath.Clean(r.Path)
		if isWorktree(dir) {
			dir = mainOrSelf(dir, mainRepoOf)
		}
		if seen[dir] || !hasBeadsDir(dir) {
			continue
		}
		seen[dir] = true
		out = append(out, workspaceAt(r.Name, dir))
	}
	if repoPath != "" && len(out) > 1 {
		main := mainOrSelf(repoPath, mainRepoOf)
		sort.SliceStable(out, func(i, j int) bool {
			return within(main, out[i].Dir) && !within(main, out[j].Dir)
		})
	}
	return out
}

// isWorktree reports whether dir is the top of a linked worktree, which has
// a .git FILE pointing into <main>/.git/worktrees/.
func isWorktree(dir string) bool {
	data, err := os.ReadFile(filepath.Join(dir, ".git"))
	if err != nil {
		return false
	}
	return strings.Contains(filepath.ToSlash(string(data)), "/worktrees/")
}

// match scores how strongly one project owns a path.
type match struct {
	project *ProjectRef
	// rank is 0 for a path inside a repo, 1 for a path that is only under
	// the project root.
	rank  int
	depth int
}

// ProjectsForPath returns every project that owns path, best first. A path
// inside a git worktree is judged as its main repository. A workflow
// directory (<base>/<branch>, not a repository itself) is owned through the
// repo worktrees below it.
//
// Order: a repo match beats a root match, then the longer (more specific)
// path, then the project with fewer repos, then the handle.
func ProjectsForPath(projects []ProjectRef, path string, mainRepoOf MainRepoFunc) []*ProjectRef {
	if path == "" {
		return nil
	}
	clean := filepath.Clean(path)
	target := mainOrSelf(clean, mainRepoOf)
	matches := matchProjects(projects, target)
	if len(matches) == 0 {
		budget := maxWalkedDirs
		for _, child := range childRepos(clean, 3, &budget) {
			matches = append(matches, matchProjects(projects, mainOrSelf(child, mainRepoOf))...)
		}
	}
	sort.SliceStable(matches, func(i, j int) bool {
		a, b := matches[i], matches[j]
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		if a.depth != b.depth {
			return a.depth > b.depth
		}
		if len(a.project.Repos) != len(b.project.Repos) {
			return len(a.project.Repos) < len(b.project.Repos)
		}
		return a.project.Handle < b.project.Handle
	})
	var out []*ProjectRef
	seen := map[string]bool{}
	for _, m := range matches {
		if !seen[m.project.Handle] {
			seen[m.project.Handle] = true
			out = append(out, m.project)
		}
	}
	return out
}

func matchProjects(projects []ProjectRef, target string) []match {
	var out []match
	for i := range projects {
		p := &projects[i]
		best := -1
		for _, r := range p.Repos {
			if r.Path == "" {
				continue
			}
			dir := filepath.Clean(r.Path)
			if within(target, dir) && len(dir) > best {
				best = len(dir)
			}
		}
		if best >= 0 {
			out = append(out, match{project: p, rank: 0, depth: best})
			continue
		}
		// A computed common parent of scattered repos can be very high up
		// and would claim unrelated paths, so a root only owns a path when
		// somebody configured it or it holds the project's .beads.
		if root := ProjectRoot(*p); within(target, root) && (p.Root != "" || hasBeadsDir(root)) {
			out = append(out, match{project: p, rank: 1, depth: len(root)})
		}
	}
	return out
}

// maxWalkedDirs bounds the search for repositories below a path, which may
// be any directory a caller named.
const maxWalkedDirs = 500

// childRepos finds git repositories and worktrees below dir, which is how a
// workflow directory is recognised. It stops at each repository, at hidden
// directories, at maxDepth and when budget directories have been read.
func childRepos(dir string, maxDepth int, budget *int) []string {
	if maxDepth <= 0 || *budget <= 0 {
		return nil
	}
	*budget--
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		return nil // dir is a repository itself; it was judged directly
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) > 200 {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		child := filepath.Join(dir, e.Name())
		if _, err := os.Stat(filepath.Join(child, ".git")); err == nil {
			out = append(out, child)
			continue
		}
		out = append(out, childRepos(child, maxDepth-1, budget)...)
	}
	return out
}
