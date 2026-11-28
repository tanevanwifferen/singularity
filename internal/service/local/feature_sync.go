package local

// Claims and their release (plan sections 2.6 and 2.7) and the live scope
// (section 2.3). Everything here runs under the lock of the run's beads
// database.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
)

const beadStatusInProgress = "in_progress"

// runMetadataKeys are the metadata keys a run writes on its beads.
var runMetadataKeys = []string{beads.MetaRun, beads.MetaBranch, beads.MetaState, beads.MetaCommits}

// listing reads every issue of a run's database. The index points into the
// slice, so a change made through it is seen by a later derivation.
func (s *localFeatureService) listing(ctx context.Context, beadsDir string) ([]beads.Issue, map[string]*beads.Issue, error) {
	issues, err := s.beads.runner.Every(ctx, workspaceAtBeadsDir(beadsDir))
	if err != nil {
		return nil, nil, mapBeadsErr(err)
	}
	index := make(map[string]*beads.Issue, len(issues))
	for i := range issues {
		index[issues[i].ID] = &issues[i]
	}
	return issues, index, nil
}

// claim sets one bead in_progress for the run. What the bead was is stored
// before bd is asked, so that no claim can exist that the record does not
// know. It stays stored when the claim fails, because bd may have written all
// the same; a release asks bd first.
func (s *localFeatureService) claim(ctx context.Context, run *featurerun.Run, issue *beads.Issue) error {
	entry := run.Beads[issue.ID]
	prior := &featurerun.Prior{Status: issue.Status, Assignee: issue.Assignee,
		Metadata: priorMetadata(run, entry, issue)}
	if prior.Assignee == beads.Actor {
		prior.Assignee = ""
	}
	entry.Prior, entry.ClaimError = prior, ""
	if err := s.runs.Put(run); err != nil {
		return fmt.Errorf("recording the claim of %s: %w", issue.ID, err)
	}
	update := beads.GuardedUpdate{
		IfStatus: issue.Status, IfAssignee: issue.Assignee,
		Status: beadStatusInProgress, Assignee: beads.Actor,
		Set: map[string]string{beads.MetaRun: run.ID, beads.MetaBranch: run.Branch, beads.MetaState: beads.MetaStateQueued},
	}
	// The commits an earlier run noted are not this run's.
	if _, ok := issue.Metadata[beads.MetaCommits]; ok {
		update.Unset = []string{beads.MetaCommits}
	}
	if err := s.guarded(ctx, run.BeadsDir, issue, update); err != nil {
		entry.ClaimError = err.Error()
		return fmt.Errorf("claiming %s: %w", issue.ID, err)
	}
	return nil
}

// priorMetadata is the singl.* metadata to give back at a release, such as
// the note of an abandoned run about where its work is. Metadata that this run
// wrote itself is not it: the claim before has it then.
func priorMetadata(run *featurerun.Run, entry *featurerun.Bead, issue *beads.Issue) map[string]string {
	if issue.Metadata.String(beads.MetaRun) == run.ID {
		if entry.Prior == nil {
			return nil
		}
		return entry.Prior.Metadata
	}
	var out map[string]string
	for _, key := range runMetadataKeys {
		if value, ok := issue.Metadata[key]; ok {
			if out == nil {
				out = map[string]string{}
			}
			out[key] = fmt.Sprint(value)
		}
	}
	return out
}

// release gives a bead the run holds its prior status, assignee and singl.*
// metadata back. With keep set, the bead keeps what says where its work is:
// the run's metadata, with singl.state=abandoned.
func (s *localFeatureService) release(ctx context.Context, run *featurerun.Run, issue *beads.Issue, keep bool) error {
	prior := run.Beads[issue.ID].Prior
	update := beads.GuardedUpdate{
		IfStatus: issue.Status, IfAssignee: issue.Assignee,
		Status: prior.Status, Assignee: prior.Assignee,
	}
	if keep {
		update.Set = map[string]string{beads.MetaState: beads.MetaStateAbandoned}
		if slices.Contains(issue.Labels, beads.LabelOnBranch) {
			update.RemoveLabels = []string{beads.LabelOnBranch}
		}
	} else {
		update.Set = maps.Clone(prior.Metadata)
		for _, key := range runMetadataKeys {
			_, restored := prior.Metadata[key]
			if _, set := issue.Metadata[key]; set && !restored {
				update.Unset = append(update.Unset, key)
			}
		}
	}
	if err := s.guarded(ctx, run.BeadsDir, issue, update); err != nil {
		return fmt.Errorf("releasing %s: %w", issue.ID, err)
	}
	return nil
}

// guarded does one guarded update and, when it succeeds, makes the listed
// issue say the same.
func (s *localFeatureService) guarded(ctx context.Context, beadsDir string, issue *beads.Issue, u beads.GuardedUpdate) error {
	ws := workspaceAtBeadsDir(beadsDir)
	err := s.beads.write(ws, func() error {
		return s.beads.runner.UpdateGuarded(ctx, ws, issue.ID, u, beads.Actor)
	})
	if err != nil {
		return err
	}
	issue.Status, issue.Assignee = u.Status, u.Assignee
	metadata := beads.Metadata{}
	maps.Copy(metadata, issue.Metadata)
	for k, v := range u.Set {
		metadata[k] = v
	}
	for _, k := range u.Unset {
		delete(metadata, k)
	}
	issue.Metadata = metadata
	labels := slices.DeleteFunc(slices.Clone(issue.Labels), func(l string) bool {
		return slices.Contains(u.RemoveLabels, l)
	})
	for _, label := range u.AddLabels {
		if !slices.Contains(labels, label) {
			labels = append(labels, label)
		}
	}
	issue.Labels = labels
	return nil
}

// scopeProblem reports whether err means that the scope of a run cannot be
// computed from the data bd gave, as opposed to bd failing.
func scopeProblem(err error) bool {
	var cycle *beads.CycleError
	return errors.As(err, &cycle) || errors.Is(err, beads.ErrIssueNotFound)
}

// sync brings a run up to date with bd: it computes the scope again, claims
// what joined or became claimable, releases what left, and stores the run.
// An ended run is only looked at. When the scope cannot be computed, the run
// records why in ScopeError, nothing is claimed or released, and the view is
// nil.
func (s *localFeatureService) sync(ctx context.Context, run *featurerun.Run) (*featurerun.View, error) {
	view, _, err := s.syncListing(ctx, run)
	return view, err
}

// syncListing is sync that also returns the listing the view is of, with the
// claims and releases made here in it.
func (s *localFeatureService) syncListing(ctx context.Context, run *featurerun.Run) (*featurerun.View, []beads.Issue, error) {
	issues, index, err := s.listing(ctx, run.BeadsDir)
	if err != nil {
		return nil, nil, err
	}
	if !run.State.Terminal() {
		s.adoptFlows(run)
	}
	view, err := featurerun.Derive(run, issues)
	switch {
	case err != nil && !scopeProblem(err):
		return nil, nil, mapBeadsErr(err)
	case run.State.Terminal():
		if err != nil {
			run.ScopeError = err.Error()
		}
		return view, issues, nil
	case err != nil:
		run.ScopeError = err.Error()
		return nil, issues, s.runs.Put(run)
	}
	run.ScopeError = ""
	if !run.Releasing {
		s.followScope(ctx, run, view, index)
		if view, err = featurerun.Derive(run, issues); err != nil {
			return nil, nil, mapBeadsErr(err)
		}
	}
	run.State, run.Progress = view.State, view.Progress
	return view, issues, s.runs.Put(run)
}

// followScope applies section 2.3. A bd call that fails is recorded or
// logged, and tried again by the next sweep.
func (s *localFeatureService) followScope(ctx context.Context, run *featurerun.Run, view *featurerun.View,
	index map[string]*beads.Issue) {
	now := s.now()
	logChange := func(id, change string) {
		run.ScopeLog = append(run.ScopeLog, featurerun.ScopeChange{At: now, Bead: id, Change: change})
	}
	var scope []string
	for _, b := range view.Graph.Beads {
		scope = append(scope, b.ID)
	}
	slices.SortFunc(scope, beads.CompareIDs)

	for _, id := range scope {
		switch entry := run.Beads[id]; {
		case entry == nil:
			run.Beads[id] = &featurerun.Bead{AddedAt: now, AddedBy: featurerun.AddedBySweep}
			logChange(id, featurerun.ScopeAdded)
		case entry.Note == featurerun.NoteCarried:
			entry.Note = ""
			logChange(id, featurerun.ScopeAdded)
		}
	}

	inScope := make(map[string]bool, len(scope))
	for _, id := range scope {
		inScope[id] = true
	}
	for _, id := range slices.SortedFunc(maps.Keys(run.Beads), beads.CompareIDs) {
		entry := run.Beads[id]
		switch {
		case inScope[id]:
		case entry.Done():
			// Its commit is on the branch, so it lands with the branch.
			if entry.Note != featurerun.NoteCarried {
				entry.Note = featurerun.NoteCarried
				logChange(id, featurerun.ScopeRemoved)
			}
		case entry.State != "":
			// A started bead stays: its flow keeps the set it started with.
		default:
			if issue := index[id]; issue != nil && run.Owns(issue) {
				if err := s.release(ctx, run, issue, false); err != nil {
					log.Printf("feature runs: %s: %v", run.ID, err)
					continue
				}
			}
			delete(run.Beads, id)
			logChange(id, featurerun.ScopeRemoved)
		}
	}

	for _, id := range scope {
		entry, issue := run.Beads[id], index[id]
		if entry.State != "" {
			continue
		}
		if ok, _ := beads.Claimable(issue); !ok {
			entry.ClaimError = ""
			continue
		}
		before := entry.ClaimError
		// Logged when it changes; the run's view shows it all along.
		if err := s.claim(ctx, run, issue); err != nil && entry.ClaimError != before {
			log.Printf("feature runs: %s: %v", run.ID, err)
		}
	}
}

// SweepFeatureRuns syncs every run that has not ended, finishes what a
// stopped daemon left of a land, and starts, in goroutines of their own, the
// teardowns that it left and the lands of the runs that ask for it
// (land.auto). The daemon calls
// it on a timer.
func (s *localFeatureService) SweepFeatureRuns(ctx context.Context) {
	// A land that a stopped daemon left is ended, or finished when all is
	// merged, before the run is looked at.
	s.recoverLands(context.WithoutCancel(ctx))
	for _, listed := range s.runs.List() {
		if ctx.Err() != nil {
			return
		}
		if listed.State.Terminal() || listed.Releasing {
			continue
		}
		// A shutdown must not kill bd in the middle of a write.
		problem := s.sweepOne(context.WithoutCancel(ctx), listed)
		// Logged when it changes, not every 30 seconds.
		if previous, _ := s.swept.Swap(listed.ID, problem); problem != "" && previous != problem {
			log.Printf("feature runs: sweep of %s: %s", listed.ID, problem)
		}
	}
	// The teardowns that a stop left undone, then the lands that the
	// projects ask the daemon to start by itself: both in goroutines.
	s.recoverRuntimes(context.WithoutCancel(ctx))
	s.autoLands(ctx)
}

func (s *localFeatureService) sweepOne(ctx context.Context, listed *featurerun.Run) (problem string) {
	defer s.lock(listed.BeadsDir)()
	run, ok := s.runs.Get(listed.ID)
	if !ok || run.State.Terminal() || run.Releasing {
		return ""
	}
	if _, err := s.sync(ctx, run); err != nil {
		return err.Error()
	}
	return run.ScopeError
}
