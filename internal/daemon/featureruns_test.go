package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/config"
	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
	"gitlab.com/tanevanwifferen1/singularity/internal/service/fake"
	"gitlab.com/tanevanwifferen1/singularity/internal/service/local"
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

// stoppingSweeper records its sweeps and the call of StopCommands.
type stoppingSweeper struct {
	countingSweeper
	stopped chan struct{}
}

func (s stoppingSweeper) StopCommands() { close(s.stopped) }

// The stop of the run sweeper kills the project commands of feature runs:
// it calls StopCommands, with a sweeper and without one (M6 review,
// finding e).
func TestRunSweeperStopCallsStopCommands(t *testing.T) {
	services := fake.New()
	sweeper := stoppingSweeper{countingSweeper: countingSweeper{FeatureService: services.Feature,
		swept: make(chan struct{}, 1)}, stopped: make(chan struct{})}
	services.Feature = sweeper
	stop := startRunSweeper(services)
	<-sweeper.swept
	select {
	case <-sweeper.stopped:
		t.Fatal("StopCommands before the stop")
	default:
	}
	stop()
	select {
	case <-sweeper.stopped:
	default:
		t.Fatal("the stop did not call StopCommands")
	}

	// A feature service that does not sweep still has its commands killed.
	only := struct {
		service.FeatureService
		commandStopper
	}{services.Feature, stopperFunc(make(chan struct{}))}
	services.Feature = only
	startRunSweeper(services)()
	select {
	case <-only.commandStopper.(stopperFunc):
	default:
		t.Fatal("the stop without a sweeper did not call StopCommands")
	}
}

type stopperFunc chan struct{}

func (s stopperFunc) StopCommands() { close(s) }

// The daemon's feature service is a runSweeper and a commandStopper, so the
// type assertions of startRunSweeper do not silently find nothing.
func TestLocalFeatureServiceIsSweptAndStopped(t *testing.T) {
	services := local.New(nil, nil, config.JiraConfig{}, nil, nil)
	if _, ok := services.Feature.(runSweeper); !ok {
		t.Error("the local feature service has no SweepFeatureRuns")
	}
	if _, ok := services.Feature.(commandStopper); !ok {
		t.Error("the local feature service has no StopCommands")
	}
}
