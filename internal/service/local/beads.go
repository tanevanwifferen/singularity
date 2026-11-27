package local

// localBeadsService implements service.BeadsService: it maps a target to a
// project, applies the resolution rule of internal/beads, caches the probe
// and shells out to bd. This file is resolution and state; the operations
// on issues are in beads_ops.go.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

type localBeadsService struct {
	proj     *localProjectService
	runner   beads.Runner
	mainRepo beads.MainRepoFunc
	cache    *beadsCache
	version  bdVersionCache
	// runs are the feature runs, which hold beads. May be nil.
	runs *featurerun.Registry

	// writeMu serialises writes per beads directory.
	writeMu sync.Map
}

func newBeadsService(proj *localProjectService) *localBeadsService {
	return &localBeadsService{proj: proj, mainRepo: beads.MainRepoOf, cache: newBeadsCache()}
}

// projectRefs lists every configured project. It reads the config only, so
// it is cheap and never loads git state.
func (s *localBeadsService) projectRefs() []beads.ProjectRef {
	if s.proj == nil || s.proj.loader == nil {
		return nil
	}
	keys := s.proj.loader.ListProjectKeys() // also picks up config edits
	cfg := s.proj.loader.Config()
	out := make([]beads.ProjectRef, 0, len(keys))
	for _, key := range keys {
		def, ok := cfg.Projects[key]
		if !ok {
			continue
		}
		ref := beads.ProjectRef{Handle: handlePrefix + key, Name: def.Name, Root: def.Root}
		if ref.Name == "" {
			ref.Name = key
		}
		for _, r := range def.Repos {
			ref.Repos = append(ref.Repos, beads.RepoRef{Name: r.Name, Path: r.Path})
		}
		out = append(out, ref)
	}
	return out
}

// beadsScope is a target mapped onto configuration: a project or a bare
// repository.
type beadsScope struct {
	project *beads.ProjectRef
	// repo is the path the caller named, if any.
	repo   string
	owners []string
}

// key is the cache key of the scope.
func (sc beadsScope) key(mainRepo beads.MainRepoFunc) string {
	if sc.project != nil {
		return sc.project.Handle
	}
	return "repo:" + mainOf(sc.repo, mainRepo)
}

func mainOf(dir string, mainRepo beads.MainRepoFunc) string {
	if main, err := mainRepo(dir); err == nil && main != "" {
		return filepath.Clean(main)
	}
	return filepath.Clean(dir)
}

func invalidBeads(format string, args ...any) error {
	return fmt.Errorf("%w: %s", service.ErrInvalidRequest, fmt.Sprintf(format, args...))
}

// scope maps a target. A project may be named by handle or by key. A repo
// alone belongs to the best-matching project that contains it; a repo with
// a project must belong to that project.
func (s *localBeadsService) scope(target service.BeadsTarget) (beadsScope, error) {
	var sc beadsScope
	if target.Repo != "" {
		if !filepath.IsAbs(target.Repo) {
			return sc, invalidBeads("repo %q must be an absolute path", target.Repo)
		}
		if info, err := os.Stat(target.Repo); err != nil || !info.IsDir() {
			return sc, invalidBeads("repo %q is not a directory on the daemon host", target.Repo)
		}
		sc.repo = filepath.Clean(target.Repo)
	}
	if target.Project == "" && sc.repo == "" {
		return sc, invalidBeads("name a project or a repo")
	}

	refs := s.projectRefs()
	var owners []*beads.ProjectRef
	if sc.repo != "" {
		owners = beads.ProjectsForPath(refs, sc.repo, s.mainRepo)
		for _, o := range owners {
			sc.owners = append(sc.owners, o.Handle)
		}
	}
	if target.Project == "" {
		if len(owners) > 0 {
			sc.project = owners[0]
		}
		return sc, nil
	}

	if s.proj == nil || s.proj.loader == nil {
		return sc, service.ErrUnavailable
	}
	handle := handlePrefix + keyFromHandle(target.Project)
	for i := range refs {
		if refs[i].Handle == handle {
			sc.project = &refs[i]
		}
	}
	if sc.project == nil {
		return sc, fmt.Errorf("project %q: %w", target.Project, service.ErrNotFound)
	}
	if sc.repo != "" {
		for _, o := range sc.owners {
			if o == handle {
				return sc, nil
			}
		}
		belongs := "no project"
		if len(sc.owners) > 0 {
			belongs = strings.Join(sc.owners, ", ")
		}
		return sc, invalidBeads("project %s does not own %s (it belongs to %s)", handle, sc.repo, belongs)
	}
	return sc, nil
}

// resolveScope probes a scope through the cache. fresh bypasses it.
func (s *localBeadsService) resolveScope(ctx context.Context, sc beadsScope, fresh bool) *beads.Resolution {
	key := sc.key(s.mainRepo)
	if fresh {
		s.cache.invalidate(key)
		s.version.clear()
	}
	state, workspaces := s.cache.probe(key, func() (beads.State, []beads.Workspace) {
		repo := ""
		if sc.project == nil {
			repo = sc.repo
		}
		// A probe cut short by the caller's own cancellation would be
		// cached as an answer, so it runs on its own timeouts.
		return s.runner.Probe(context.WithoutCancel(ctx), beads.Resolve(sc.project, repo, s.mainRepo))
	})
	if state == beads.StateNotInstalled {
		workspaces = nil
	}

	res := &beads.Resolution{State: state, Workspaces: workspaces, Owners: sc.owners}
	if sc.project != nil {
		res.Project, res.ProjectName = sc.project.Handle, sc.project.Name
		res.Root = beads.ProjectRoot(*sc.project)
		// The workspace of the repo the caller named goes first.
		if sc.repo != "" && len(workspaces) > 1 {
			main := mainOf(sc.repo, s.mainRepo)
			for i, ws := range workspaces {
				if ws.Dir == main {
					res.Workspaces = append([]beads.Workspace{ws},
						append(append([]beads.Workspace(nil), workspaces[:i]...), workspaces[i+1:]...)...)
					break
				}
			}
		}
	} else {
		res.Repo = mainOf(sc.repo, s.mainRepo)
		res.Root = res.Repo
	}
	if state != beads.StateNotInstalled {
		tool := s.version.get(ctx, s.cache.now)
		res.BdPath, res.BdVersion = tool.Path, tool.Version
	}
	return res
}

// Resolve says where the target's beads are.
func (s *localBeadsService) Resolve(ctx context.Context, target service.BeadsTarget) (*service.BeadsResolution, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	sc, err := s.scope(target)
	if err != nil {
		return nil, err
	}
	return s.resolveScope(ctx, sc, false), nil
}

// ResolvePath maps a directory to its project's beads.
func (s *localBeadsService) ResolvePath(ctx context.Context, path string) (*service.BeadsResolution, error) {
	return s.Resolve(ctx, service.BeadsTarget{Repo: path})
}

// installCommand and initCommand are the exact next commands the errors of
// a not-ready target carry.
const installCommand = "singl beads install"

func initCommand(res *beads.Resolution) string {
	if res.Project != "" {
		return "singl beads init --project " + res.Project + " --run"
	}
	return "singl beads init --repo " + res.Repo + " --run"
}

func notReadyError(res *beads.Resolution) error {
	if res.State == beads.StateNotInstalled {
		return errFromSentinel{sentinel: service.ErrBeadsNotInstalled, original: fmt.Errorf(
			"bd is not installed on the daemon host — run `%s` (it prints the plan; add --run to execute it)", installCommand)}
	}
	subject := "project " + res.Project
	if res.Project == "" {
		subject = "repository " + res.Repo
	}
	return errFromSentinel{sentinel: service.ErrBeadsNotInitialized, original: fmt.Errorf(
		"%s has no .beads database (bd init has not run) — run `%s`", subject, initCommand(res))}
}

// ready resolves a target for an operation on issues. A cached "not ready"
// is probed again first, so a `bd init` or install that just happened is
// seen at once.
func (s *localBeadsService) ready(ctx context.Context, target service.BeadsTarget) (*beads.Resolution, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	sc, err := s.scope(target)
	if err != nil {
		return nil, err
	}
	res := s.resolveScope(ctx, sc, false)
	if res.State != beads.StateReady {
		res = s.resolveScope(ctx, sc, true)
	}
	if res.State != beads.StateReady {
		return nil, notReadyError(res)
	}
	return res, nil
}

// projectState is a resolution plus its counts.
func (s *localBeadsService) projectState(ctx context.Context, sc beadsScope) beads.ProjectState {
	res := s.resolveScope(ctx, sc, false)
	st := beads.ProjectState{
		Project: res.Project, ProjectName: res.ProjectName, State: res.State, Workspaces: res.Workspaces,
	}
	if res.State == beads.StateReady {
		primary := res.Primary()
		st.Prefix, st.BeadsDir = primary.Prefix, primary.BeadsDir
		st.Counts, st.Error = s.counts(ctx, sc.key(s.mainRepo), res.Workspaces)
	}
	return st
}

func (s *localBeadsService) counts(ctx context.Context, key string, workspaces []beads.Workspace) (*beads.Counts, string) {
	return s.cache.countsFor(key, func() (*beads.Counts, string) {
		total := &beads.Counts{}
		for _, ws := range workspaces {
			summary, err := s.runner.Status(context.WithoutCancel(ctx), ws)
			if err != nil {
				return nil, err.Error()
			}
			total.Add(summary)
		}
		return total, ""
	})
}

// stateOf is the state of one project, for `project status|info`.
func (s *localBeadsService) stateOf(ctx context.Context, handle service.ProjectHandle) (*beads.ProjectState, error) {
	sc, err := s.scope(service.BeadsTarget{Project: handle})
	if err != nil {
		return nil, err
	}
	st := s.projectState(ctx, sc)
	return &st, nil
}

// statesParallelism bounds the concurrent probes of States.
const statesParallelism = 6

// States reports every configured project.
func (s *localBeadsService) States(ctx context.Context) ([]service.BeadsProjectState, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	refs := s.projectRefs()
	out := make([]service.BeadsProjectState, len(refs))
	var wg sync.WaitGroup
	slots := make(chan struct{}, statesParallelism)
	for i := range refs {
		wg.Add(1)
		slots <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-slots }()
			out[i] = s.projectState(ctx, beadsScope{project: &refs[i]})
		}(i)
	}
	wg.Wait()
	return out, nil
}

// Status reports the installations, the workspaces and the counts.
func (s *localBeadsService) Status(ctx context.Context, target service.BeadsTarget) (*service.BeadsStatus, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	sc, err := s.scope(target)
	if err != nil {
		return nil, err
	}
	res := s.resolveScope(ctx, sc, true)
	out := &service.BeadsStatus{
		Resolution: *res,
		Bd:         s.version.get(ctx, s.cache.now),
		Bv:         beads.ProbeTool(ctx, beads.ToolBv),
	}
	if res.State == beads.StateReady {
		out.Counts, out.Error = s.counts(ctx, sc.key(s.mainRepo), res.Workspaces)
	}
	return out, nil
}

// Refresh drops cached probes.
func (s *localBeadsService) Refresh(ctx context.Context, target service.BeadsTarget) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.version.clear()
	if target.Project == "" && target.Repo == "" {
		s.cache.clear()
		return nil
	}
	sc, err := s.scope(target)
	if err != nil {
		return err
	}
	s.cache.invalidate(sc.key(s.mainRepo))
	return nil
}

// invalidateProject is the hook `project refresh|update` call.
func (s *localBeadsService) invalidateProject(handle service.ProjectHandle) {
	s.cache.invalidate(handlePrefix + keyFromHandle(handle))
}

// InvalidateDir drops every cached target that uses this workspace.
func (s *localBeadsService) InvalidateDir(beadsDir string) {
	s.cache.invalidateDir(beadsDir)
}

// mapBeadsErr translates internal/beads errors into service sentinels. It
// keeps bd's own message.
func mapBeadsErr(err error) error {
	if err == nil {
		return nil
	}
	var bdErr *beads.BdError
	switch {
	case errors.Is(err, beads.ErrNotInstalled):
		return errFromSentinel{sentinel: service.ErrBeadsNotInstalled, original: fmt.Errorf("%w — run `%s`", err, installCommand)}
	case errors.Is(err, beads.ErrNotInitialized):
		return errFromSentinel{sentinel: service.ErrBeadsNotInitialized, original: fmt.Errorf("%w — run `singl beads init` for this project (add --run to execute)", err)}
	case errors.Is(err, beads.ErrIssueNotFound):
		return errFromSentinel{sentinel: service.ErrNotFound, original: err}
	case errors.As(err, &bdErr):
		return errFromSentinel{sentinel: service.ErrBeadsFailed, original: err}
	}
	return wrapErr(err)
}
