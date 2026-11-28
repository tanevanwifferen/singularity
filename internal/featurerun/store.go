package featurerun

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Store persists runs as JSON files under Dir, one file per run, the way
// flows are kept. A zero Store (Dir == "") stores nothing, which is what a
// test without a state directory wants.
type Store struct {
	Dir string
}

// NewStore returns a Store rooted at dir, creating the directory if needed.
// An empty dir yields a no-op store.
func NewStore(dir string) (*Store, error) {
	if dir == "" {
		return &Store{}, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create feature run state dir %s: %w", dir, err)
	}
	return &Store{Dir: dir}, nil
}

func (s *Store) enabled() bool { return s != nil && s.Dir != "" }

func (s *Store) path(id string) string {
	return filepath.Join(s.Dir, filepath.Base(id)+".json")
}

// Save writes one run atomically: a temp file in the same directory, synced
// and then renamed. A claim is recorded here before bd hears of it, so a
// record that is lost would leave a bead held by nobody.
func (s *Store) Save(r *Run) error {
	if !s.enabled() {
		return nil
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal feature run %s: %w", r.ID, err)
	}
	tmp, err := os.CreateTemp(s.Dir, ".run-*.tmp") // mode 0600
	if err != nil {
		return fmt.Errorf("temp file for feature run %s: %w", r.ID, err)
	}
	// Only removes the temp path if the rename never happened.
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), s.path(r.ID))
	}
	if err != nil {
		return fmt.Errorf("save feature run %s: %w", r.ID, err)
	}
	return nil
}

// Delete removes a run's file. A missing one is not an error.
func (s *Store) Delete(id string) error {
	if !s.enabled() {
		return nil
	}
	if err := os.Remove(s.path(id)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Load reads every stored run. A file that cannot be read is reported and
// skipped. names lists the IDs of every record file, the bad ones included,
// so that no new run is given the ID of one of them.
func (s *Store) Load() (runs []*Run, names []string, problems []error) {
	if !s.enabled() {
		return nil, nil, nil
	}
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, []error{fmt.Errorf("read feature run state dir: %w", err)}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		names = append(names, id)
		data, err := os.ReadFile(filepath.Join(s.Dir, name))
		var run Run
		if err == nil {
			err = json.Unmarshal(data, &run)
		}
		if err == nil && run.ID != id {
			err = fmt.Errorf("it holds run %q", run.ID)
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("feature run record %s: %w", name, err))
			continue
		}
		runs = append(runs, &run)
	}
	return runs, names, problems
}
