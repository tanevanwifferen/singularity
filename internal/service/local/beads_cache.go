package local

// The beads probe cache. Probing runs bd, so results are kept per target:
// the project handle, or "repo:<main checkout>" for a bare repository.
// There is no notion of a current repository.
//
// An entry is dropped after any write through singularity (including a
// --bead lifecycle transition), on `project refresh|update`, and on an
// explicit Refresh. The TTLs cover what happens behind the daemon's back:
// someone installs bd or runs `bd init`, and agents write with raw bd all
// the time.

import (
	"context"
	"sync"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
)

const (
	beadsProbeTTL  = 60 * time.Second
	beadsCountsTTL = 15 * time.Second
)

type beadsEntry struct {
	probed     bool
	probedAt   time.Time
	state      beads.State
	workspaces []beads.Workspace

	counts    *beads.Counts
	countsErr string
	countsAt  time.Time

	// gen increases on every invalidation, so a probe that was already
	// running cannot store what it saw before the change.
	gen uint64
}

type beadsCache struct {
	mu      sync.Mutex
	entries map[string]*beadsEntry
	now     func() time.Time
}

func newBeadsCache() *beadsCache {
	return &beadsCache{entries: map[string]*beadsEntry{}, now: time.Now}
}

// entry returns the entry for key, creating it. Caller holds c.mu.
func (c *beadsCache) entry(key string) *beadsEntry {
	e := c.entries[key]
	if e == nil {
		e = &beadsEntry{}
		c.entries[key] = e
	}
	return e
}

// probe returns the cached state of key, or runs fn and caches its answer.
// The returned slice is a copy.
func (c *beadsCache) probe(key string, fn func() (beads.State, []beads.Workspace)) (beads.State, []beads.Workspace) {
	c.mu.Lock()
	e := c.entry(key)
	if e.probed && c.now().Sub(e.probedAt) < beadsProbeTTL {
		state, ws := e.state, append([]beads.Workspace(nil), e.workspaces...)
		c.mu.Unlock()
		return state, ws
	}
	gen := e.gen
	c.mu.Unlock()

	state, ws := fn()

	c.mu.Lock()
	if e.gen == gen {
		e.probed, e.probedAt = true, c.now()
		e.state, e.workspaces = state, append([]beads.Workspace(nil), ws...)
	}
	c.mu.Unlock()
	return state, ws
}

// countsFor returns the cached issue counts of key, or runs fn.
func (c *beadsCache) countsFor(key string, fn func() (*beads.Counts, string)) (*beads.Counts, string) {
	c.mu.Lock()
	e := c.entry(key)
	if !e.countsAt.IsZero() && c.now().Sub(e.countsAt) < beadsCountsTTL {
		counts, msg := e.counts, e.countsErr
		c.mu.Unlock()
		return counts, msg
	}
	gen := e.gen
	c.mu.Unlock()

	counts, msg := fn()

	c.mu.Lock()
	if e.gen == gen {
		e.counts, e.countsErr, e.countsAt = counts, msg, c.now()
	}
	c.mu.Unlock()
	return counts, msg
}

func (e *beadsEntry) drop() {
	e.probed, e.countsAt = false, time.Time{}
	e.workspaces, e.counts, e.countsErr = nil, nil, ""
	e.gen++
}

// invalidate drops one target.
func (c *beadsCache) invalidate(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[key]; e != nil {
		e.drop()
	}
}

// invalidateDir drops every target that includes the workspace beadsDir.
// One database can serve several targets (a repo in two projects). An entry
// with a probe in flight has no workspaces yet, so it is dropped too.
func (c *beadsCache) invalidateDir(beadsDir string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range c.entries {
		if !e.probed {
			e.drop()
			continue
		}
		for _, ws := range e.workspaces {
			if ws.BeadsDir == beadsDir {
				e.drop()
				break
			}
		}
	}
}

func (c *beadsCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range c.entries {
		e.drop()
	}
}

// bdVersion caches `bd --version` per executable path.
type bdVersionCache struct {
	mu    sync.Mutex
	tool  beads.Tool
	until time.Time
}

func (v *bdVersionCache) get(ctx context.Context, now func() time.Time) beads.Tool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.tool.Installed && now().Before(v.until) {
		return v.tool
	}
	v.tool = beads.ProbeTool(ctx, beads.ToolBd)
	v.until = now().Add(beadsProbeTTL)
	return v.tool
}

func (v *bdVersionCache) clear() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.tool = beads.Tool{}
}
