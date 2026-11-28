package daemon

import (
	"context"
	"log"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// runSweepInterval is how often the scope of every feature run is computed
// again, the cadence of the bead lifecycle.
const runSweepInterval = 30 * time.Second

// restoreFeatureRuns loads the stored feature runs. When the directory cannot
// be used it returns nil, which turns the feature verbs off: unlike a flow, a
// run must not live in memory only, because its claims in bd outlive the
// daemon.
func restoreFeatureRuns(dir string) *featurerun.Registry {
	store, err := featurerun.NewStore(dir)
	if err != nil {
		log.Printf("feature runs: off, because they could not be stored: %v", err)
		return nil
	}
	runs := featurerun.NewRegistry(store)
	runs.Restore()
	return runs
}

type runSweeper interface {
	SweepFeatureRuns(ctx context.Context)
}

// commandStopper kills the project commands of feature runs (setup,
// teardown, hooks, check) that run now, and starts none after.
type commandStopper interface {
	StopCommands()
}

// startRunSweeper sweeps the feature runs now and then on a timer. stop ends
// the loop, kills the project commands of feature runs that run now (a
// command of a daemon that is gone must not run on: the next daemon does
// not know it), and waits a short time for a sweep that is running.
func startRunSweeper(services *service.Services) (stop func()) {
	stopCommands := func() {}
	if stopper, ok := services.Feature.(commandStopper); ok {
		stopCommands = stopper.StopCommands
	}
	sweeper, ok := services.Feature.(runSweeper)
	if !ok {
		return stopCommands
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(runSweepInterval)
		defer ticker.Stop()
		for {
			sweeper.SweepFeatureRuns(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		cancel()
		stopCommands()
		select {
		case <-done:
		case <-time.After(time.Second):
			log.Printf("feature runs: the sweep did not stop in time")
		}
	}
}
