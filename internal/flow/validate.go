package flow

import (
	"fmt"
	"os"
	"strings"
)

// The two things a service needs of the manager around starting a flow from
// a bead: whether a request would be refused, and a place to record what
// the bead lifecycle has reported.

// ValidateStart reports why Start would refuse req, without recording
// anything. The service runs it before it claims a bead for a flow, so a
// request that was never going to start leaves the bead alone.
func ValidateStart(req StartRequest) error {
	if strings.TrimSpace(req.Goal) == "" {
		return fmt.Errorf("%w: no goal supplied", ErrInvalid)
	}
	workDir := strings.TrimSpace(req.WorkDir)
	if workDir == "" {
		return fmt.Errorf("%w: no work_dir supplied", ErrInvalid)
	}
	// The directory has to exist now, not when the first agent is
	// dispatched: a flow that starts against a missing path would error one
	// task failure later, with the message buried in an agent's output.
	info, err := os.Stat(workDir)
	if err != nil {
		return fmt.Errorf("%w: work_dir %s: %v", ErrInvalid, workDir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: work_dir %s is not a directory", ErrInvalid, workDir)
	}

	if req.MaxRounds < 0 || req.MaxRounds > maxRoundsCap {
		return fmt.Errorf("%w: max_rounds must be between 1 and %d, got %d",
			ErrInvalid, maxRoundsCap, req.MaxRounds)
	}

	// Refused rather than silently cleared, because the caller who asked
	// for isolation would otherwise get a flow that quietly did not have
	// it. Worktree isolation is wrong here twice over: the engine rewrites
	// an isolated agent's WorkDir to a private checkout, so the reviewer
	// would review a different tree than the implementer wrote, and each
	// isolated agent merges back on its own, so a rejected round's work
	// would already be merged (§2). Isolation is the caller's job, done
	// before the flow starts — point the flow at a workflow's worktree.
	if req.Opts.UseWorktree || req.ReviewOpts.UseWorktree || req.PlanOpts.UseWorktree {
		return fmt.Errorf("%w: use_worktree is not supported by flows: "+
			"every round must see the same tree, and an isolated agent both reviews a "+
			"private checkout and merges it back independently. Create the worktree first "+
			"and pass it as work_dir", ErrInvalid)
	}
	return nil
}

// MarkBeadSynced records that the bead lifecycle has reported the outcome
// sig for a flow. It works on a finished flow, which is when it is used.
func (m *Manager) MarkBeadSynced(flowID, sig string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.flows[flowID]
	if !ok {
		return ErrNotFound
	}
	f.BeadSynced = sig
	m.saveLocked(f)
	return nil
}
