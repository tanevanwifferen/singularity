// Package beadsync reports on beads what happened to the work started from
// them (`flow start --bead`, `queue add --bead`). It runs in the daemon, so
// it happens whether or not any CLI is waiting:
//
//   - a flow accepted, once its commit step is done: the bead is closed with
//     the commit hash in the reason;
//   - work that should close its bead but made no new commit, or whose close
//     bd refuses (an open blocker, open children): the bead stays open and
//     gets one comment saying why;
//   - a flow rejected, errored or cancelled (or accepted with a commit step
//     that did not succeed): the bead stays in_progress and gets a comment
//     naming the flow and how it ended;
//   - a queued task done: closed with the commit hash; failed, cancelled or
//     skipped: a comment;
//   - the end of a flow of a feature run: nothing is closed; the feature
//     service marks its beads (run.go).
//
// It is a level-triggered sweep, not an event handler. Each outcome has a
// signature, and the one last reported is stored on the flow or task, so
// every outcome is reported once, across daemon restarts, and a continued
// flow or retried task is reported again when it ends again.
//
// It is its own package because it needs both flow and queue, which must not
// know about each other's bead handling.
package beadsync

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
)

// FlowSource is what the lifecycle needs of flow.Manager.
type FlowSource interface {
	List(states []flow.State) ([]flow.Flow, error)
	MarkBeadSynced(flowID, sig string) error
}

// TaskSource is what the lifecycle needs of queue.Manager.
type TaskSource interface {
	Get(taskID string) (queue.Task, error)
	List(queueID string, states []queue.State) ([]queue.Task, error)
	MarkBeadSynced(taskID, sig string) error
}

// Beads is what the lifecycle does to a bead. The writes act as the actor
// that claimed it and drop the daemon's cached beads state.
type Beads interface {
	ShowIn(ctx context.Context, beadsDir, id string) (*beads.Issue, error)
	CloseAsDaemon(ctx context.Context, beadsDir, id, reason string) error
	CommentAsDaemon(ctx context.Context, beadsDir, id, text string) error
}

const (
	sweepInterval = 30 * time.Second
	maxBackoff    = 30 * time.Minute
	stopTimeout   = 3 * time.Second
	// closedMark ends the signature of a bead this lifecycle closed. Such
	// work is finished with: removing its queue later changes nothing.
	closedMark = ":closed"
	// heldMark is in the signature of work whose bead should have closed
	// and could not: a comment on the bead says why.
	heldMark = ":held"
)

type retryState struct {
	failures int
	next     time.Time
}

// Lifecycle sweeps flows and tasks and writes their outcomes to beads.
type Lifecycle struct {
	flows FlowSource
	tasks TaskSource
	beads Beads
	// runs writes the ends of feature run flows; may be nil.
	runs RunSettler

	// commits describes the commit of a piece of work in its directory.
	commits func(ctx context.Context, dir string, span WorkSpan) (string, error)
	now     func() time.Time

	// retries backs off outcomes bd refused. Only the sweep touches it.
	retries map[string]*retryState

	wake    chan struct{}
	cancel  context.CancelFunc
	stopped chan struct{}
	once    sync.Once
}

// New builds a lifecycle. Either source may be nil.
func New(flows FlowSource, tasks TaskSource, b Beads) *Lifecycle {
	return &Lifecycle{
		flows: flows, tasks: tasks, beads: b,
		commits: WorkDirCommits, now: time.Now,
		retries: map[string]*retryState{},
		wake:    make(chan struct{}, 1),
	}
}

// Notify asks for a sweep soon. It never blocks, so it is safe as a change
// observer of the queue and the flow manager.
func (l *Lifecycle) Notify() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// Start runs the sweep loop: once now, on every Notify, and periodically.
func (l *Lifecycle) Start() {
	l.once.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		l.cancel, l.stopped = cancel, make(chan struct{})
		go func() {
			defer close(l.stopped)
			ticker := time.NewTicker(sweepInterval)
			defer ticker.Stop()
			for {
				l.Sweep(ctx)
				select {
				case <-ctx.Done():
					return
				case <-l.wake:
				case <-ticker.C:
				}
			}
		}()
	})
}

// Stop ends the loop, interrupting a bd call in flight. An outcome that was
// not marked is simply reported at the next start.
func (l *Lifecycle) Stop() {
	if l.cancel == nil {
		return
	}
	l.cancel()
	select {
	case <-l.stopped:
	case <-time.After(stopTimeout):
		log.Printf("beads: lifecycle did not stop in time")
	}
}

// outcome is one thing to report about one bead.
type outcome struct {
	// kind and id name the flow or task, for logs.
	kind, id         string
	beadsDir, beadID string
	sig              string
	// close closes the bead with text and the commit as the reason;
	// otherwise text is a comment and the bead is left as it is.
	close bool
	text  string
	// held is recorded instead of sig when a bead that should close cannot.
	held string
	// settle, when set, writes the whole outcome: that of a run flow.
	settle func(ctx context.Context) error
	// commit names the commit of the work. It runs git, so it is only
	// called when the bead is about to be closed.
	commit func(ctx context.Context) (string, error)
	mark   func(sig string) error
}

// Sweep reports every outcome not yet reported. It is not safe to run
// concurrently with itself; Start is the only caller in the daemon.
func (l *Lifecycle) Sweep(ctx context.Context) {
	if l.flows != nil {
		flows, err := l.flows.List(nil)
		if err != nil {
			log.Printf("beads: listing flows: %v", err)
		}
		for _, f := range flows {
			if ctx.Err() != nil {
				return
			}
			if f.RunID != "" {
				l.reportRun(ctx, f)
				continue
			}
			if o, ok := l.flowOutcome(f); ok {
				l.report(ctx, o, f.BeadSynced)
			}
		}
	}
	if l.tasks != nil {
		tasks, err := l.tasks.List("", nil)
		if err != nil {
			log.Printf("beads: listing tasks: %v", err)
		}
		for _, t := range tasks {
			if ctx.Err() != nil {
				return
			}
			if o, ok := l.taskOutcome(t); ok {
				l.report(ctx, o, t.BeadSynced)
			}
		}
	}
}

func endStamp(at *time.Time) int64 {
	if at == nil {
		return 0
	}
	return at.UnixNano()
}

func (l *Lifecycle) commitOf(workDir string, since time.Time, ended *time.Time,
	heads map[string]string) func(context.Context) (string, error) {
	span := WorkSpan{Since: since, Heads: heads}
	if ended != nil {
		span.Until = *ended
	}
	return func(ctx context.Context) (string, error) {
		return l.commits(ctx, workDir, span)
	}
}

func (l *Lifecycle) flowOutcome(f flow.Flow) (outcome, bool) {
	if f.BeadID == "" || f.BeadsDir == "" || !f.State.Terminal() {
		return outcome{}, false
	}
	o := outcome{
		kind: "flow", id: f.ID, beadsDir: f.BeadsDir, beadID: f.BeadID,
		mark: func(sig string) error { return l.flows.MarkBeadSynced(f.ID, sig) },
	}
	rounds := len(f.Rounds)

	if f.State != flow.StateAccepted {
		o.sig = fmt.Sprintf("%s:%d", f.State, endStamp(f.EndedAt))
		text := fmt.Sprintf("singularity flow %s ended %s after %d round(s); the bead is left in_progress. "+
			"Continue it with: singl flow continue --id %s", f.ID, f.State, rounds, f.ID)
		if f.Error != "" {
			text += "\nError: " + f.Error
		}
		o.text = text
		return o, true
	}

	// Accepted: the bead closes only once the work is committed.
	prefix := fmt.Sprintf("accepted:%s", f.CommitTaskID)
	if f.BeadSynced == prefix+closedMark {
		return outcome{}, false
	}
	stuck := func(what, sigSuffix string) (outcome, bool) {
		o.sig = prefix + ":" + sigSuffix
		o.text = fmt.Sprintf("singularity flow %s was accepted in round %d but %s; the bead is left in_progress.",
			f.ID, rounds, what)
		return o, true
	}
	if f.CommitTaskID == "" || l.tasks == nil {
		return stuck("no commit step was recorded for it", "none")
	}
	commit, err := l.tasks.Get(f.CommitTaskID)
	if errors.Is(err, queue.ErrNotFound) {
		if strings.HasPrefix(f.BeadSynced, prefix+heldMark) {
			return outcome{}, false // already explained on the bead
		}
		return stuck(fmt.Sprintf("its commit task %s is no longer in the queue", f.CommitTaskID), "gone")
	}
	if err != nil || !commit.State.Terminal() {
		return outcome{}, false
	}
	if commit.State != queue.StateDone {
		return stuck(fmt.Sprintf("its commit step %s ended %s (retry it with: singl queue retry --id %s)",
			commit.ID, commit.State, commit.ID), fmt.Sprintf("%s:%d", commit.State, endStamp(commit.EndedAt)))
	}
	o.sig, o.close = prefix+closedMark, true
	// A retry of the commit step ends again, at another time.
	o.held = fmt.Sprintf("%s%s:%d", prefix, heldMark, endStamp(commit.EndedAt))
	o.text = fmt.Sprintf("singularity flow %s accepted in round %d", f.ID, rounds)
	o.commit = l.commitOf(f.WorkDir, f.CreatedAt, commit.EndedAt, f.BeadHeads)
	return o, true
}

func (l *Lifecycle) taskOutcome(t queue.Task) (outcome, bool) {
	if t.BeadID == "" || t.BeadsDir == "" || !t.State.Terminal() || strings.HasSuffix(t.BeadSynced, closedMark) {
		return outcome{}, false
	}
	o := outcome{
		kind: "task", id: t.ID, beadsDir: t.BeadsDir, beadID: t.BeadID,
		sig:  fmt.Sprintf("%s:%d", t.State, endStamp(t.EndedAt)),
		mark: func(sig string) error { return l.tasks.MarkBeadSynced(t.ID, sig) },
	}
	if t.State == queue.StateDone {
		o.held = o.sig + heldMark
		o.sig, o.close = o.sig+closedMark, true
		o.text = fmt.Sprintf("singularity queue task %s done", t.ID)
		o.commit = l.commitOf(t.WorkDir, t.CreatedAt, t.EndedAt, t.BeadHeads)
		return o, true
	}
	text := fmt.Sprintf("singularity queue task %s ended %s; the bead is left in_progress. "+
		"Retry it with: singl queue retry --id %s", t.ID, t.State, t.ID)
	if t.Error != "" {
		text += "\nError: " + t.Error
	}
	o.text = text
	return o, true
}

// report writes one outcome unless it was already written, and marks it.
// A bd failure leaves it unmarked, to be tried again with a growing delay.
func (l *Lifecycle) report(ctx context.Context, o outcome, synced string) {
	if o.sig == synced || (o.held != "" && o.held == synced) {
		return
	}
	key := o.kind + " " + o.id + " " + o.sig
	if r := l.retries[key]; r != nil && l.now().Before(r.next) {
		return
	}
	sig, err := l.apply(ctx, o)
	switch {
	case errors.Is(err, ErrRunEndMoved):
		delete(l.retries, key)
		return
	case errors.Is(err, beads.ErrIssueNotFound):
		log.Printf("beads: %s %s: bead %s no longer exists; nothing to report", o.kind, o.id, o.beadID)
		sig = o.sig
	case err != nil:
		if ctx.Err() != nil {
			return
		}
		r := l.retries[key]
		if r == nil {
			r = &retryState{}
			l.retries[key] = r
		}
		r.failures++
		delay := sweepInterval << min(r.failures-1, 10)
		r.next = l.now().Add(min(delay, maxBackoff))
		log.Printf("beads: %s %s: updating bead %s (attempt %d, retrying in %s): %v",
			o.kind, o.id, o.beadID, r.failures, min(delay, maxBackoff), err)
		return
	}
	delete(l.retries, key)
	if err := o.mark(sig); err != nil {
		log.Printf("beads: %s %s: recording that bead %s was updated: %v", o.kind, o.id, o.beadID, err)
	}
}

// apply writes one outcome to its bead and returns the signature to record
// for what it did.
func (l *Lifecycle) apply(ctx context.Context, o outcome) (string, error) {
	if o.settle != nil {
		return o.sig, o.settle(ctx)
	}
	if !o.close {
		return o.sig, l.beads.CommentAsDaemon(ctx, o.beadsDir, o.beadID, o.text)
	}
	// Already closed: by hand, by another flow on the same bead, or by this
	// lifecycle just before the daemon died. Nothing more to do.
	issue, err := l.beads.ShowIn(ctx, o.beadsDir, o.beadID)
	if err != nil {
		return "", err
	}
	if issue.Status == "closed" {
		return o.sig, nil
	}
	commit, err := o.commit(ctx)
	if errors.Is(err, ErrNoNewCommit) {
		return o.held, l.hold(ctx, o, fmt.Sprintf("%s, but there is %v", o.text, err),
			"Commit the work, then close the bead", "<what was done, with the commit hash>")
	}
	if err != nil {
		return "", fmt.Errorf("reading the commit of the work: %w", err)
	}
	reason := o.text + "; " + commit
	err = l.beads.CloseAsDaemon(ctx, o.beadsDir, o.beadID, reason)
	if why, refused := beads.CloseRefusal(err); refused {
		return o.held, l.hold(ctx, o, fmt.Sprintf("%s, but bd refused to close the bead: %s", reason, why),
			"singularity will not try again by itself. Once this is resolved, close the bead", reason)
	}
	return o.sig, err
}

// hold leaves a bead open that should have closed, and says why on it.
// --force is part of the command because singularity holds the bead.
func (l *Lifecycle) hold(ctx context.Context, o outcome, why, advice, reason string) error {
	log.Printf("beads: %s %s: leaving bead %s open: %s", o.kind, o.id, o.beadID, why)
	return l.beads.CommentAsDaemon(ctx, o.beadsDir, o.beadID, fmt.Sprintf(
		"%s. The bead is left in_progress. %s with: singl beads close --repo %s --id %s --force --reason %q",
		why, advice, filepath.Dir(o.beadsDir), o.beadID, reason))
}
