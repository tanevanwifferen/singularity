package local

// The operations on issues. Reads merge the target's workspaces and never
// merge two issues: each keeps the repo it came from. Writes go to exactly
// one workspace, are serialised per database and drop the cached state.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// lockWrites serialises writes to one database.
func (s *localBeadsService) lockWrites(beadsDir string) (unlock func()) {
	v, _ := s.writeMu.LoadOrStore(beadsDir, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// write runs fn as the one writer of ws and drops the cached state whether
// or not it succeeded: a failed bd command may still have changed things.
func (s *localBeadsService) write(ws beads.Workspace, fn func() error) error {
	unlock := s.lockWrites(ws.BeadsDir)
	defer unlock()
	defer s.InvalidateDir(ws.BeadsDir)
	return fn()
}

func (s *localBeadsService) merged(ctx context.Context, target service.BeadsTarget, limit int,
	fetch func(beads.Workspace) ([]beads.Issue, error)) (*service.BeadsResult, error) {
	res, err := s.ready(ctx, target)
	if err != nil {
		return nil, err
	}
	issues := []beads.Issue{}
	for _, ws := range res.Workspaces {
		found, err := fetch(ws)
		if err != nil {
			if ws.Repo != "" {
				err = fmt.Errorf("repo %s: %w", ws.Repo, err)
			}
			return nil, mapBeadsErr(err)
		}
		for i := range found {
			found[i].Repo = ws.Repo
		}
		issues = append(issues, found...)
	}
	if len(res.Workspaces) > 1 {
		sort.SliceStable(issues, func(i, j int) bool {
			if issues[i].Priority != issues[j].Priority {
				return issues[i].Priority < issues[j].Priority
			}
			return issues[i].ID < issues[j].ID
		})
		if limit > 0 && len(issues) > limit {
			issues = issues[:limit]
		}
	}
	out := beads.NewResult(res)
	out.Issues = issues
	return out, nil
}

// List lists issues across the target's workspaces.
func (s *localBeadsService) List(ctx context.Context, target service.BeadsTarget, filter service.BeadsListFilter) (*service.BeadsResult, error) {
	return s.merged(ctx, target, filter.Limit, func(ws beads.Workspace) ([]beads.Issue, error) {
		return s.runner.List(ctx, ws, filter)
	})
}

// Ready lists the issues that can be started now.
func (s *localBeadsService) Ready(ctx context.Context, target service.BeadsTarget, filter service.BeadsListFilter) (*service.BeadsResult, error) {
	return s.merged(ctx, target, filter.Limit, func(ws beads.Workspace) ([]beads.Issue, error) {
		return s.runner.Ready(ctx, ws, filter)
	})
}

// pickWorkspace chooses the workspace an issue ID belongs to: with several,
// by prefix. When two share a prefix, the workspace of a repo the caller
// named wins and otherwise the ambiguity is reported.
func pickWorkspace(res *beads.Resolution, id string, namedRepo bool) (beads.Workspace, error) {
	if !beads.ValidID(id) {
		return beads.Workspace{}, invalidBeads("invalid issue id %q", id)
	}
	if len(res.Workspaces) == 1 {
		return res.Workspaces[0], nil
	}
	var matches []beads.Workspace
	longest := 0
	for _, ws := range res.Workspaces {
		if ws.Prefix == "" || !strings.HasPrefix(id, ws.Prefix+"-") {
			continue
		}
		if len(ws.Prefix) > longest {
			matches, longest = nil, len(ws.Prefix)
		}
		if len(ws.Prefix) == longest {
			matches = append(matches, ws)
		}
	}
	switch {
	case len(matches) == 1:
		return matches[0], nil
	case len(matches) > 1 && namedRepo && matches[0].BeadsDir == res.Workspaces[0].BeadsDir:
		return matches[0], nil
	case len(matches) > 1:
		return beads.Workspace{}, invalidBeads("issue %s matches several workspaces with prefix %q; pass --repo <path> to pick one", id, matches[0].Prefix)
	}
	return beads.Workspace{}, fmt.Errorf("%w: issue %s matches no workspace of this project (prefixes: %s)",
		service.ErrNotFound, id, strings.Join(res.Prefixes(), ", "))
}

// one resolves the workspace of an issue.
func (s *localBeadsService) one(ctx context.Context, target service.BeadsTarget, id string) (*beads.Resolution, beads.Workspace, error) {
	res, err := s.ready(ctx, target)
	if err != nil {
		return nil, beads.Workspace{}, err
	}
	ws, err := pickWorkspace(res, id, target.Repo != "")
	if err != nil {
		return nil, beads.Workspace{}, err
	}
	return res, ws, nil
}

func issueResult(res *beads.Resolution, ws beads.Workspace, issue *beads.Issue) *beads.Result {
	out := beads.NewResult(res, ws)
	if issue != nil {
		issue.Repo = ws.Repo
		out.Issue = issue
	}
	return out
}

// Show returns one issue.
func (s *localBeadsService) Show(ctx context.Context, target service.BeadsTarget, id string) (*service.BeadsResult, error) {
	res, ws, err := s.one(ctx, target, id)
	if err != nil {
		return nil, err
	}
	issue, err := s.runner.Show(ctx, ws, id)
	if err != nil {
		return nil, mapBeadsErr(err)
	}
	return issueResult(res, ws, issue), nil
}

// workspaceNamed picks the workspace for an operation that has no issue ID.
func workspaceNamed(res *beads.Resolution, repoName string, namedRepo string, mainRepo beads.MainRepoFunc) (beads.Workspace, error) {
	var names []string
	for _, ws := range res.Workspaces {
		if repoName != "" && ws.Repo == repoName {
			return ws, nil
		}
		names = append(names, ws.Repo)
	}
	if repoName != "" {
		if len(res.Workspaces) == 1 && res.Workspaces[0].Repo == "" {
			return beads.Workspace{}, invalidBeads("this target has one shared beads workspace; drop the repo name %q", repoName)
		}
		return beads.Workspace{}, invalidBeads("no beads workspace in repo %q (have: %s)", repoName, strings.Join(names, ", "))
	}
	if len(res.Workspaces) == 1 {
		return res.Workspaces[0], nil
	}
	// A named path picks its own repo's workspace, which resolution has
	// put first.
	if namedRepo != "" && res.Primary().Dir == mainOf(namedRepo, mainRepo) {
		return res.Primary(), nil
	}
	return beads.Workspace{}, invalidBeads("several repos have their own beads (%s); say which one with --repo-name or --repo <path>", strings.Join(names, ", "))
}

// Create files a new issue.
func (s *localBeadsService) Create(ctx context.Context, target service.BeadsTarget, spec service.BeadsCreateSpec, repoName string) (*service.BeadsResult, error) {
	if strings.TrimSpace(spec.Title) == "" {
		return nil, invalidBeads("title is required")
	}
	res, err := s.ready(ctx, target)
	if err != nil {
		return nil, err
	}
	ws, err := workspaceNamed(res, repoName, target.Repo, s.mainRepo)
	if err != nil {
		return nil, err
	}
	var issue *beads.Issue
	if err := s.write(ws, func() (err error) {
		issue, err = s.runner.Create(ctx, ws, spec, "")
		return err
	}); err != nil {
		return nil, mapBeadsErr(err)
	}
	return issueResult(res, ws, issue), nil
}

// issueWrite is the shared body of the writes on one issue.
func (s *localBeadsService) issueWrite(ctx context.Context, target service.BeadsTarget, id string,
	fn func(ws beads.Workspace, out *beads.Result) error) (*service.BeadsResult, error) {
	res, ws, err := s.one(ctx, target, id)
	if err != nil {
		return nil, err
	}
	out := beads.NewResult(res, ws)
	if err := s.write(ws, func() error { return fn(ws, out) }); err != nil {
		return nil, mapBeadsErr(err)
	}
	if out.Issue != nil {
		out.Issue.Repo = ws.Repo
	}
	return out, nil
}

// Update changes an issue.
func (s *localBeadsService) Update(ctx context.Context, target service.BeadsTarget, id string, spec service.BeadsUpdateSpec) (*service.BeadsResult, error) {
	if spec.Empty() {
		return nil, invalidBeads("nothing to update")
	}
	return s.issueWrite(ctx, target, id, func(ws beads.Workspace, out *beads.Result) (err error) {
		out.Issue, err = s.runner.Update(ctx, ws, id, spec, "")
		return err
	})
}

// Close closes an issue.
func (s *localBeadsService) Close(ctx context.Context, target service.BeadsTarget, id, reason string, force bool) (*service.BeadsResult, error) {
	return s.issueWrite(ctx, target, id, func(ws beads.Workspace, out *beads.Result) (err error) {
		out.Issue, err = s.runner.Close(ctx, ws, id, reason, "", force)
		return err
	})
}

// Comment adds a comment.
func (s *localBeadsService) Comment(ctx context.Context, target service.BeadsTarget, id, body string) (*service.BeadsResult, error) {
	if strings.TrimSpace(body) == "" {
		return nil, invalidBeads("comment body is required")
	}
	return s.issueWrite(ctx, target, id, func(ws beads.Workspace, out *beads.Result) (err error) {
		out.Comment, err = s.runner.Comment(ctx, ws, id, body, "")
		return err
	})
}

// DepAdd makes id depend on dependsOn.
func (s *localBeadsService) DepAdd(ctx context.Context, target service.BeadsTarget, id, dependsOn, kind string) (*service.BeadsResult, error) {
	if !beads.ValidID(dependsOn) {
		return nil, invalidBeads("invalid issue id %q", dependsOn)
	}
	return s.issueWrite(ctx, target, id, func(ws beads.Workspace, _ *beads.Result) error {
		return s.runner.DepAdd(ctx, ws, id, dependsOn, kind)
	})
}

// DepRemove drops a dependency.
func (s *localBeadsService) DepRemove(ctx context.Context, target service.BeadsTarget, id, dependsOn string) (*service.BeadsResult, error) {
	if !beads.ValidID(dependsOn) {
		return nil, invalidBeads("invalid issue id %q", dependsOn)
	}
	return s.issueWrite(ctx, target, id, func(ws beads.Workspace, _ *beads.Result) error {
		return s.runner.DepRemove(ctx, ws, id, dependsOn)
	})
}

// Export writes .beads/issues.jsonl, the file bv reads. bv writes the same
// untracked file itself, so this adds nothing to the repository that
// running bv would not, and it changes no bd configuration.
func (s *localBeadsService) Export(ctx context.Context, target service.BeadsTarget, repoName string) (*service.BeadsResult, error) {
	res, err := s.ready(ctx, target)
	if err != nil {
		return nil, err
	}
	ws, err := workspaceNamed(res, repoName, target.Repo, s.mainRepo)
	if err != nil {
		return nil, err
	}
	unlock := s.lockWrites(ws.BeadsDir)
	defer unlock()
	if err := s.runner.Export(ctx, ws, filepath.Join(ws.BeadsDir, "issues.jsonl")); err != nil {
		return nil, mapBeadsErr(err)
	}
	return beads.NewResult(res, ws), nil
}

var prefixPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

// initDir is the directory `bd init` runs in for a scope: always a main
// repository root. bd init in a directory that is not a git repository
// would run `git init` there, so that is refused.
func (s *localBeadsService) initDir(sc beadsScope) (string, error) {
	isRepo := func(dir string) bool {
		_, err := os.Stat(filepath.Join(dir, ".git"))
		return err == nil
	}
	if sc.repo != "" {
		dir := mainOf(sc.repo, s.mainRepo)
		if !isRepo(dir) {
			return "", invalidBeads("%s is not a git repository", dir)
		}
		return dir, nil
	}
	if root := beads.ProjectRoot(*sc.project); root != "" && isRepo(root) {
		return mainOf(root, s.mainRepo), nil
	}
	if len(sc.project.Repos) == 1 {
		dir := mainOf(sc.project.Repos[0].Path, s.mainRepo)
		if isRepo(dir) {
			return dir, nil
		}
	}
	var paths []string
	for _, r := range sc.project.Repos {
		paths = append(paths, r.Path)
	}
	return "", invalidBeads("project %s has %d repos and its root is not a git repository; pick one with --repo <path>: %s",
		sc.project.Handle, len(paths), strings.Join(paths, ", "))
}

// Init plans, and with run executes, `bd init` for the target.
func (s *localBeadsService) Init(ctx context.Context, target service.BeadsTarget, prefix string, run bool) (*service.BeadsInitResult, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if prefix != "" && !prefixPattern.MatchString(prefix) {
		return nil, invalidBeads("invalid prefix %q: use letters, digits, - and _ (max 32)", prefix)
	}
	sc, err := s.scope(target)
	if err != nil {
		return nil, err
	}
	res := s.resolveScope(ctx, sc, true)
	if res.State == beads.StateNotInstalled {
		return nil, notReadyError(res)
	}
	dir, err := s.initDir(sc)
	if err != nil {
		// A project that is already ready needs no directory picked.
		if res.State == beads.StateReady && sc.repo == "" {
			return nil, alreadyInitialised(res.Primary().BeadsDir)
		}
		return nil, err
	}
	beadsDir := filepath.Join(dir, beads.DirName)
	for _, ws := range res.Workspaces {
		// With --project, any ready workspace means there is nothing to
		// do. With --repo, only a workspace that is this repo's, or the
		// project-root one that already serves it, does.
		if sc.repo == "" || ws.BeadsDir == beadsDir || ws.Repo == "" {
			return nil, alreadyInitialised(ws.BeadsDir)
		}
	}

	out := &service.BeadsInitResult{
		Project: res.Project, ProjectName: res.ProjectName, BeadsDir: beadsDir,
		Plan: beads.PlanInit(dir, prefix), State: res.State,
	}
	if !run {
		return out, nil
	}
	unlock := s.lockWrites(beadsDir)
	out.Output, err = s.runner.Init(ctx, dir, prefix)
	unlock()
	s.cache.clear()
	if err != nil {
		return nil, mapBeadsErr(err)
	}
	after := s.resolveScope(ctx, sc, true)
	out.Ran, out.State = true, after.State
	for _, ws := range after.Workspaces {
		if ws.BeadsDir == beadsDir {
			out.Prefix = ws.Prefix
		}
	}
	return out, nil
}

func alreadyInitialised(beadsDir string) error {
	return errFromSentinel{sentinel: service.ErrConflict,
		original: errors.New("beads is already initialised at " + beadsDir)}
}
