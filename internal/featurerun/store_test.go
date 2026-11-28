package featurerun

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func sampleRun(id string) *Run {
	at := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	slot := 1
	return &Run{
		ID: id, Project: "proj-x", Target: "px-e1", BeadsDir: "/r/.beads", Branch: "feat/e",
		WorkflowDir: "/w/feat-e",
		Repos:       map[string]Repo{"api": {Path: "/r", Worktree: "/w/feat-e/api", DefaultBranch: "main"}},
		Base:        map[string]Base{"api": {Ref: "main", Commit: "9f1c2e0"}},
		Slot:        &slot, State: StateActive,
		Beads: map[string]*Bead{
			"px-e1": {Prior: &Prior{Status: "open", Assignee: "alice"}, AddedAt: at, AddedBy: AddedByStart},
			"px-d1": {AddedAt: at, AddedBy: AddedBySweep, State: "done_on_branch", Flow: "f4",
				Commits: map[string]string{"api": "1a2"}, Note: NoteCarried, ClaimError: "no"},
		},
		Flows: []string{"f4"}, ScopeLog: []ScopeChange{{At: at, Bead: "px-d1", Change: ScopeAdded}},
		Rules: "be kind", ScopeError: "s", Releasing: true, ReleaseError: "r",
		Progress: Progress{Done: 1, Total: 2}, CreatedAt: at, EndedAt: &at,
	}
}

func TestStoreRoundTripAndRestore(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "runs"))
	if err != nil {
		t.Fatal(err)
	}
	registry := NewRegistry(store)
	for _, want := range []string{"fr1", "fr2", "fr3"} {
		if got := registry.NextID(); got != want {
			t.Fatalf("NextID = %s, want %s", got, want)
		}
	}
	want := sampleRun("fr2")
	if err := registry.Put(want); err != nil {
		t.Fatal(err)
	}
	if err := registry.Put(sampleRun("fr10")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(store.Dir, "fr2.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("record: %v %v", info, err)
	}
	// A record that cannot be read is skipped, and its ID is not reused.
	if err := os.WriteFile(filepath.Join(store.Dir, "fr12.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	restored := NewRegistry(store)
	restored.Restore()
	got, ok := restored.Get("fr2")
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("restored = %+v\nwant %+v", got, want)
	}
	if list := restored.List(); len(list) != 2 || list[0].ID != "fr2" || list[1].ID != "fr10" {
		t.Errorf("list = %v", list)
	}
	if id := restored.NextID(); id != "fr13" {
		t.Errorf("NextID after a restore = %s", id)
	}
	if err := restored.Delete("fr2"); err != nil {
		t.Fatal(err)
	}
	again := NewRegistry(store)
	again.Restore()
	if _, ok := again.Get("fr2"); ok {
		t.Error("a deleted run came back")
	}
}

func TestRegistryHandsOutCopies(t *testing.T) {
	registry := NewRegistry(nil)
	run := sampleRun("fr1")
	if err := registry.Put(run); err != nil {
		t.Fatal(err)
	}
	run.Beads["px-e1"].Prior.Assignee = "changed"
	got, _ := registry.Get("fr1")
	got.Beads["px-e1"].State = "failed"
	again, _ := registry.Get("fr1")
	if again.Beads["px-e1"].Prior.Assignee != "alice" || again.Beads["px-e1"].State != "" {
		t.Errorf("the registry shares its runs: %+v", again.Beads["px-e1"])
	}
}

func TestRegistryLookups(t *testing.T) {
	var none *Registry
	if _, ok := none.At("/w/feat-e"); ok {
		t.Error("a nil registry knows a run")
	}
	registry := NewRegistry(nil)
	run := sampleRun("fr1")
	run.Repos["web"] = Repo{Worktree: "/elsewhere/web"}
	if err := registry.Put(run); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]bool{
		"/w/feat-e": true, "/w/feat-e/api/pkg": true, "/w/feat-e/": true, "/elsewhere/web/x": true,
		"/w/feat-e-other": false, "/w": false, "/elsewhere": false, "": false, "/w/feat-e/..data": true,
	} {
		if _, ok := registry.At(dir); ok != want {
			t.Errorf("At(%q) = %v", dir, ok)
		}
	}
	if _, ok := registry.ForTarget("/r/.beads", "px-e1"); !ok {
		t.Error("ForTarget")
	}
	if _, ok := registry.Live("fr1", "/other/.beads"); ok {
		t.Error("Live in another database")
	}
	run.State = StateAbandoned
	if err := registry.Put(run); err != nil {
		t.Fatal(err)
	}
	if _, ok := registry.At("/w/feat-e"); ok {
		t.Error("an ended run still owns its dirs")
	}
}

// A run whose record cannot be written is not adopted.
func TestPutFailsWithoutARecord(t *testing.T) {
	registry := NewRegistry(&Store{Dir: filepath.Join(t.TempDir(), "missing")})
	if err := registry.Put(sampleRun("fr1")); err == nil {
		t.Fatal("no error")
	}
	if _, ok := registry.Get("fr1"); ok {
		t.Error("the run was adopted")
	}
}
