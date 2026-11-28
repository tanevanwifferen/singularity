package featurerun

// The registry is the daemon's set of runs: the records in memory, written
// through to the store. It hands out copies. Whoever changes a run holds the
// daemon's lock for the run's beads database, so a copy that is put back
// does not overwrite another change.

import (
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Registry holds every feature run. The methods that only ask are safe on a
// nil *Registry, which knows no runs.
type Registry struct {
	store *Store

	mu   sync.RWMutex
	runs map[string]*Run
	seq  int
}

// NewRegistry builds an empty registry over store, which may be nil.
func NewRegistry(store *Store) *Registry {
	return &Registry{store: store, runs: map[string]*Run{}}
}

// Restore adopts every stored run and continues the fr<n> sequence.
func (g *Registry) Restore() {
	runs, names, problems := g.store.Load()
	for _, err := range problems {
		log.Printf("feature runs: %v", err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, r := range runs {
		g.runs[r.ID] = r
	}
	for _, name := range names {
		g.seq = max(g.seq, idSeq(name))
	}
}

// clone is a deep copy: a run is what its JSON says.
func clone(r *Run) *Run {
	data, err := json.Marshal(r)
	var out Run
	if err == nil {
		err = json.Unmarshal(data, &out)
	}
	if err != nil {
		panic(fmt.Sprintf("feature run %s does not survive JSON: %v", r.ID, err))
	}
	if out.Beads == nil {
		out.Beads = map[string]*Bead{}
	}
	return &out
}

// NextID mints a run ID.
func (g *Registry) NextID() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.seq++
	return idPrefix + strconv.Itoa(g.seq)
}

// Put stores a new or changed run. When it fails, the registry keeps what it
// had.
func (g *Registry) Put(r *Run) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.store.Save(r); err != nil {
		return err
	}
	g.runs[r.ID] = clone(r)
	return nil
}

// Delete forgets a run.
func (g *Registry) Delete(id string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.store.Delete(id); err != nil {
		return err
	}
	delete(g.runs, id)
	return nil
}

// Get returns a copy of one run.
func (g *Registry) Get(id string) (*Run, bool) {
	if g == nil {
		return nil, false
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	r, ok := g.runs[id]
	if !ok {
		return nil, false
	}
	return clone(r), true
}

// List returns a copy of every run, oldest first.
func (g *Registry) List() []*Run {
	if g == nil {
		return nil
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make([]*Run, 0, len(g.runs))
	for _, r := range g.runs {
		out = append(out, clone(r))
	}
	slices.SortFunc(out, func(a, b *Run) int { return idSeq(a.ID) - idSeq(b.ID) })
	return out
}

// live returns the oldest run that has not ended and fits.
func (g *Registry) live(fits func(*Run) bool) (*Run, bool) {
	for _, r := range g.List() {
		if !r.State.Terminal() && fits(r) {
			return r, true
		}
	}
	return nil, false
}

// ForTarget finds the live run of a target bead.
func (g *Registry) ForTarget(beadsDir, target string) (*Run, bool) {
	return g.live(func(r *Run) bool { return r.BeadsDir == beadsDir && r.Target == target })
}

// Live finds a run by ID that has not ended and works on beadsDir.
func (g *Registry) Live(id, beadsDir string) (*Run, bool) {
	return g.live(func(r *Run) bool { return r.ID == id && r.BeadsDir == beadsDir })
}

// At finds the live run whose workflow dir is dir or holds it. Symlinks are
// resolved on both sides.
func (g *Registry) At(dir string) (*Run, bool) {
	if dir == "" {
		return nil, false
	}
	path := resolved(dir)
	return g.live(func(r *Run) bool {
		for _, root := range r.Dirs() {
			if root != "" && Within(path, resolved(root)) {
				return true
			}
		}
		return false
	})
}

// Holds reports whether dir is the run's workflow dir or lies below it.
// Symlinks are resolved on both sides.
func (r *Run) Holds(dir string) bool {
	return dir != "" && r.WorkflowDir != "" && Within(resolved(dir), resolved(r.WorkflowDir))
}

// resolved is dir as an absolute path without symlinks. The part of it that
// does not exist stays as it is.
func resolved(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	rest := ""
	for current := filepath.Clean(dir); ; {
		if real, err := filepath.EvalSymlinks(current); err == nil {
			return filepath.Join(real, rest)
		}
		parent := filepath.Dir(current)
		if parent == current {
			return filepath.Clean(dir)
		}
		rest = filepath.Join(filepath.Base(current), rest)
		current = parent
	}
}

// Within reports whether path is dir or lies below it.
func Within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
