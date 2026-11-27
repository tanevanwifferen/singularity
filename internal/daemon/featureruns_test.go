package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
	"gitlab.com/tanevanwifferen1/singularity/internal/service/fake"
)

func TestRestoreFeatureRuns(t *testing.T) {
	paths := PathsFor(t.TempDir())
	if paths.Runs != filepath.Join(paths.Dir, "runs") {
		t.Fatalf("Runs = %s", paths.Runs)
	}
	first := restoreFeatureRuns(paths.Runs)
	if err := first.Put(&featurerun.Run{ID: "fr4", State: featurerun.StateActive}); err != nil {
		t.Fatal(err)
	}
	restored := restoreFeatureRuns(paths.Runs)
	if _, ok := restored.Get("fr4"); !ok || restored.NextID() != "fr5" {
		t.Error("the run did not survive")
	}

	// A state dir that cannot be used turns the feature off.
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if restoreFeatureRuns(blocked) != nil {
		t.Error("runs would be kept in memory only")
	}
}

type countingSweeper struct {
	service.FeatureService
	swept chan struct{}
}

func (c countingSweeper) SweepFeatureRuns(context.Context) { c.swept <- struct{}{} }

func TestRunSweeperSweepsAtOnceAndStops(t *testing.T) {
	services := fake.New()
	sweeper := countingSweeper{FeatureService: services.Feature, swept: make(chan struct{}, 1)}
	services.Feature = sweeper
	stop := startRunSweeper(services)
	select {
	case <-sweeper.swept:
	case <-time.After(5 * time.Second):
		t.Fatal("no sweep at the start")
	}
	stop()
}
