package local

// localFeatureService implements service.FeatureService over the daemon's
// run registry (internal/featurerun). This file has the verbs that read;
// feature_start.go and feature_abandon.go begin and end a run, and
// feature_sync.go keeps a run's claims in step with its scope. The flows of a
// run are in feature_flow.go (starting and reviving one), feature_settle.go
// (writing how one ended) and feature_flows.go (what they are doing).

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/git"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

type localFeatureService struct {
	// runs is nil when the daemon could not open its run state directory.
	// Every method then answers ErrUnavailable: a run that a restart would
	// forget must not claim anything.
	runs  *featurerun.Registry
	beads *localBeadsService
	proj  *localProjectService
	flows *flow.Manager
	// queue has the tasks of the flows; may be nil.
	queue *queue.Manager
	now   func() time.Time

	// locks has one mutex per beads database. Its holder is the only one
	// that claims, releases or changes a run of that database. All runs
	// claim as the actor singularity, so bd does not keep them apart.
	locks sync.Map
	// swept is the last error the sweep logged for each run.
	swept sync.Map
	// unsettled is why the last end of a flow could not be written.
	unsettled sync.Map
	// landLocks has one land lock per project, a channel of one; landing
	// has the runs that this daemon is landing now.
	landLocks sync.Map
	landing   sync.Map
	// exclusiveLocks has, per project, the lock of the steps that run one
	// at a time; slotLocks, per project, the lock of a slot's choice.
	exclusiveLocks sync.Map
	slotLocks      sync.Map
	// commands has the setups and teardowns that run now ("<run>/<which>");
	// ending has the runs that an abandon ends now.
	commands sync.Map
	ending   sync.Map
	// autoLogged is the last reason, per run, why the sweep did not land
	// it by itself; autoBusy has the projects whose auto lands run now.
	// background has the goroutines that a sweep starts: auto lands and
	// the teardowns that a stop left undone.
	autoLogged sync.Map
	autoBusy   sync.Map
	background sync.WaitGroup
	// shells has the project commands that run now, to kill them when
	// the daemon stops (feature_shell.go).
	shells shellGroups
}

func (s *localFeatureService) lock(beadsDir string) (unlock func()) {
	v, _ := s.locks.LoadOrStore(beadsDir, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (s *localFeatureService) available(ctx context.Context) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	if s.runs == nil {
		return service.ErrUnavailable
	}
	return nil
}

func unknownRun(id string) error {
	return fmt.Errorf("feature run %q: %w", id, service.ErrNotFound)
}

func conflictf(format string, args ...any) error {
	return errFromSentinel{sentinel: service.ErrConflict, original: fmt.Errorf(format, args...)}
}

// withRun calls fn on the run id while it holds the run's lock. A target
// that names another project than the run's is refused.
func (s *localFeatureService) withRun(target service.BeadsTarget, id string, fn func(*featurerun.Run) error) error {
	run, ok := s.runs.Get(id)
	if !ok {
		return unknownRun(id)
	}
	if target.Project != "" || target.Repo != "" {
		owners, err := s.ownersOf(target)
		if err != nil {
			return err
		}
		if !slices.Contains(owners, run.Project) {
			return invalidBeads("feature run %s belongs to project %s, which is not the one named", id, run.Project)
		}
	}
	defer s.lock(run.BeadsDir)()
	// Again: it may have changed while the lock was waited for.
	if run, ok = s.runs.Get(id); !ok {
		return unknownRun(id)
	}
	return fn(run)
}

// ownersOf are the projects a target names: the project, or every project
// that owns the repo. It reads configuration only.
func (s *localFeatureService) ownersOf(target service.BeadsTarget) ([]string, error) {
	scope, err := s.beads.scope(target)
	if err != nil {
		return nil, err
	}
	if target.Project != "" {
		return []string{scope.project.Handle}, nil
	}
	return scope.owners, nil
}

// Status brings the run up to date and returns its graph.
func (s *localFeatureService) Status(ctx context.Context, target service.BeadsTarget, id string) (*service.FeatureStatus, error) {
	if err := s.available(ctx); err != nil {
		return nil, err
	}
	var out *service.FeatureStatus
	err := s.withRun(target, id, func(run *featurerun.Run) error {
		view, err := s.sync(context.WithoutCancel(ctx), run)
		if err != nil {
			return err
		}
		out = statusOf(run, view)
		out.Flows = s.flowInfos(run)
		return nil
	})
	return out, err
}

// statusOf builds the answer. view is nil when the scope cannot be computed;
// the run then says why in scope_error.
func statusOf(run *featurerun.Run, view *featurerun.View) *service.FeatureStatus {
	out := &service.FeatureStatus{
		Project: run.Project, BeadsDir: run.BeadsDir, Target: run.Target, Run: run.Info(),
		Beads: []featurerun.StatusBead{}, Layers: [][]string{}, Edges: []beads.GraphEdge{},
		Overlaps: []beads.GraphOverlap{}, Warnings: []beads.GraphWarning{},
		Flows: []featurerun.FlowInfo{},
		Next: featurerun.Next{Ready: []string{}, NeedsDecision: []string{}, BlockedByRun: []string{},
			Failed: []string{}},
		ScopeLog: append([]featurerun.ScopeChange{}, run.ScopeLog...),
		Progress: run.Progress,
	}
	out.Run.DefaultMoved = defaultMoved(run)
	if view != nil {
		g := view.Graph
		out.Beads = append(out.Beads, view.Beads...)
		out.Layers, out.Edges, out.Overlaps, out.Warnings = g.Layers, g.Edges, g.Overlaps, g.Warnings
		out.Counts, out.Next, out.Progress = g.Counts, view.Next, view.Progress
	}
	return out
}

// defaultMoved counts, per repo, the commits of the local default branch
// that the run's branch lacks. A repo whose branches are gone is left out.
func defaultMoved(run *featurerun.Run) map[string]int {
	out := map[string]int{}
	for name, repo := range run.Repos {
		n, err := git.CountCommits(repo.Path, "refs/heads/"+run.Branch, "refs/heads/"+repo.DefaultBranch)
		if err == nil {
			out[name] = n
		}
	}
	return out
}

// List returns the runs from their records.
func (s *localFeatureService) List(ctx context.Context, target service.BeadsTarget,
	states []service.FeatureRunState) (*service.FeatureList, error) {
	if err := s.available(ctx); err != nil {
		return nil, err
	}
	for _, state := range states {
		if !state.Valid() {
			return nil, invalidBeads("unknown run state %q", state)
		}
	}
	out := &service.FeatureList{Runs: []featurerun.ListEntry{}}
	filtered := target.Project != "" || target.Repo != ""
	var owners []string
	if filtered {
		var err error
		if owners, err = s.ownersOf(target); err != nil {
			return nil, err
		}
		if target.Project != "" {
			out.Project = owners[0]
		}
	}
	dirs := map[string]bool{}
	for _, run := range s.runs.List() {
		if filtered && !slices.Contains(owners, run.Project) ||
			len(states) > 0 && !slices.Contains(states, run.State) {
			continue
		}
		dirs[run.BeadsDir] = true
		out.BeadsDir = run.BeadsDir
		out.Runs = append(out.Runs, featurerun.ListEntry{
			ID: run.ID, Project: run.Project, Target: run.Target, State: run.State,
			Branch: run.Branch, Progress: run.Progress, Counts: run.Counts, LiveFlow: s.liveFlow(run),
		})
	}
	if len(dirs) != 1 {
		out.BeadsDir = ""
	}
	return out, nil
}
