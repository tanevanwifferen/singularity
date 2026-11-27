package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/config"
	"gitlab.com/tanevanwifferen1/singularity/internal/engine"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/oneshot"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
	"gitlab.com/tanevanwifferen1/singularity/internal/server"
	"gitlab.com/tanevanwifferen1/singularity/internal/service/local"
)

// RunOptions controls Run's behaviour. Zero value is the default: foreground
// daemon listening on the default unix socket.
type RunOptions struct {
	// Listen overrides the listen spec ("", "unix", "unix:///path",
	// "tcp://host:port", "host:port"). Empty means use the default unix
	// socket at Paths.Socket.
	Listen string

	// ProjectConfig is an optional path to a project config file. If empty,
	// the daemon's config file (daemon.json) may supply a default; failing
	// that, no project is auto-loaded.
	ProjectConfig string

	// MaxAgents caps the agent engine. 0 = use config default (16 if no
	// config either).
	MaxAgents int
}

// fileConfig is the on-disk daemon.json schema. YAML is deferred (spec §9
// allows it as future work; the daemon command itself doesn't need it
// today, and pulling in a YAML dep is not worth it for one file).
type fileConfig struct {
	Listen        string `json:"listen,omitempty"`
	ProjectConfig string `json:"default_project_config,omitempty"`
	MaxAgents     int    `json:"max_agents,omitempty"`
}

// loadFileConfig reads daemon.json if present. Missing file is not an
// error. Unknown keys are tolerated (JSON Decoder).
func loadFileConfig(path string) (fileConfig, error) {
	var c fileConfig
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return c, nil
		}
		return c, err
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, fmt.Errorf("parse %s: %w", path, err)
	}
	return c, nil
}

// Run starts the daemon: acquires the pidfile, binds the listener, builds
// the server with local services, installs signal handlers, and blocks
// until shutdown. Returns nil on clean shutdown.
func Run(opts RunOptions) error {
	// A daemon spawned from a shell that had a beads override set would
	// otherwise hand that one database to every agent it ever starts.
	for _, name := range []string{"BEADS_DIR", "BEADS_DB", "BD_DB"} {
		_ = os.Unsetenv(name)
	}

	paths := DefaultPaths()
	if err := os.MkdirAll(paths.Dir, 0o700); err != nil {
		return fmt.Errorf("mkdir state dir: %w", err)
	}

	// Load optional file config; flags-in-opts override.
	fc, err := loadFileConfig(paths.Config)
	if err != nil {
		return err
	}
	listenSpec := firstNonEmpty(opts.Listen, fc.Listen)
	projCfgPath := firstNonEmpty(opts.ProjectConfig, fc.ProjectConfig)
	// If no project config was explicitly provided, fall back to the default
	// path (~/.config/singularity/projects.json). This ensures that auto-spawned
	// daemons pick up the user's project config without requiring daemon.json.
	if projCfgPath == "" {
		defaultCfg := project.GetDefaultConfigPath()
		if _, ferr := os.Stat(defaultCfg); ferr == nil {
			projCfgPath = defaultCfg
			log.Printf("auto-loading default project config: %s", projCfgPath)
		}
	}
	maxAgents := opts.MaxAgents
	if maxAgents == 0 {
		maxAgents = fc.MaxAgents
	}
	if maxAgents == 0 {
		maxAgents = 16
	}

	// Spawn lock: O_CREAT|O_EXCL on the pidfile.
	release, err := Acquire(paths.Pidfile)
	if err != nil {
		return err
	}
	defer release()

	// Bind listener.
	ln, listenURL, err := Listen(listenSpec)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	// Track whether the listener is unix (for socket file cleanup on exit).
	unixSocketPath := ""
	if ua, ok := ln.Addr().(*net.UnixAddr); ok {
		unixSocketPath = ua.Name
	}

	// Build server + local services.
	srv := server.New(listenURL, "")

	// For TCP listeners, require a pre-provisioned bearer token. Unix
	// sockets rely on filesystem permissions (0600) and skip token auth.
	// We deliberately read the token file directly (rather than via
	// EnsureToken, which would silently mint one) so an operator who
	// forgot to run `daemon init` sees a hard failure instead of starting
	// a daemon with a freshly generated token they don't have.
	if unixSocketPath == "" {
		data, terr := os.ReadFile(paths.Token)
		if terr != nil {
			_ = ln.Close()
			if os.IsNotExist(terr) {
				return fmt.Errorf("TCP listener requires a bearer token at %s — run `singularity daemon init` first", paths.Token)
			}
			return fmt.Errorf("read token for TCP listener: %w", terr)
		}
		tok := strings.TrimSpace(string(data))
		if tok == "" {
			_ = ln.Close()
			return fmt.Errorf("token file %s is empty — run `singularity daemon init` to regenerate", paths.Token)
		}
		srv.SetAuthToken(tok)
		log.Printf("TCP listener: bearer-token auth enabled (token loaded from %s)", paths.Token)
	} else {
		srv.SetUnixListener(true)
	}

	var loader *project.Loader
	if projCfgPath != "" {
		l, err := project.NewLoaderFromFile(projCfgPath)
		if err != nil {
			_ = ln.Close()
			return fmt.Errorf("load project config: %w", err)
		}
		loader = l
		srv.SetProjectLoader(loader)
	}

	// The engine is owned by the server (constructed in server.New); apply
	// the configured cap on the shared instance before any agent starts.
	srv.Engine().SetMaxAgents(maxAgents)

	// Give agents the ask_questions MCP tool: its server is this binary,
	// talking back to this listener.
	srv.Engine().SetQuestionBridge(engine.QuestionBridge{Binary: engine.SingularityBinary(), Server: listenURL})

	// Model aliases and classifier models live in models.json next to
	// config.json; the file is created with the defaults when absent.
	engine.SetModels(config.LoadDefaultModelsConfig())

	var jiraCfg config.JiraConfig
	herdrChecked := false
	if cfg, lerr := config.LoadDefaultConfig(); lerr == nil && cfg != nil {
		jiraCfg = cfg.Jira
		// Apply backend from AI provider config ("claude", "pi" or "herdr").
		if b := engine.BackendByName(cfg.AI.Provider); b != nil {
			srv.Engine().SetDefaultBackend(b)
			log.Printf("agent backend: %s (from config AI.Provider)", cfg.AI.Provider)
			// A backend that cannot run unattended sessions returns an
			// error from this call — surface that now, at startup, instead
			// of letting the operator find out only when automatic
			// rebase-conflict resolution (worktree.go) needs it and fails.
			if _, _, err := b.UnattendedSessionCommand(""); err != nil {
				log.Printf("WARNING: agent backend %q cannot run unattended sessions (%v) — "+
					"automatic rebase-conflict resolution will fail; configure claude or pi "+
					"for that path", cfg.AI.Provider, err)
			}
			// Same reasoning for the backend's external prerequisites (the
			// herdr backend needs herdr core, its server and claude):
			// without this the first spawn is the first hint.
			if pre, ok := b.(engine.PreflightChecker); ok {
				if err := pre.Preflight(); err != nil {
					log.Printf("WARNING: agent backend %q is not ready: %v — agents will fail to start",
						cfg.AI.Provider, err)
				}
			}
			herdrChecked = cfg.AI.Provider == "herdr"
		}
	}
	// herdr can be requested per agent with --backend herdr regardless of
	// the configured default provider, which the check above misses
	// whenever that default is claude or pi — exactly the case this warning
	// exists for. Check it here too, unless the block above already did.
	if !herdrChecked {
		if pre, ok := engine.NewHerdrBackend().(engine.PreflightChecker); ok {
			if err := pre.Preflight(); err != nil {
				log.Printf("WARNING: herdr backend is not ready (only matters if an agent is spawned "+
					"with --backend herdr): %v", err)
			}
		}
	}
	// Terminals a previous daemon's drivers left behind still run claude.
	// Not tied to the preflight: this needs hc only, not claude.
	go reapHerdrOrphans()

	// Install the same backend for one-shot prompt calls (commit messages, MR
	// descriptions). Packages outside the engine — internal/git — read this
	// process-wide default instead of importing the engine.
	oneshot.SetDefault(srv.Engine().DefaultBackend())

	// Task queue. A store that cannot open its directory is not fatal: the
	// daemon keeps serving, the queue just runs in memory for this lifetime
	// (NewStore("") is a valid no-op store) and says so in the log.
	store, serr := queue.NewStore(paths.Queues)
	if serr != nil {
		log.Printf("queue: persistence disabled: %v", serr)
		store, _ = queue.NewStore("")
	}
	runner := queue.NewEngineRunner(srv.Engine())
	taskQueue := queue.NewManager(runner, store)
	taskQueue.OnChange(srv.QueueChangeHook())
	// The scheduler needs to hear about agent state changes, but
	// OnAgentUpdate is a single slot the server already owns for its WS
	// broadcasts — hence the additive observer hook.
	srv.Engine().AddAgentObserver(taskQueue.Notify)
	taskQueue.Restore()

	// Flow store + manager, on the queue's terms above: a store that cannot
	// open its directory is not fatal either (flow.NewStore("") is a valid
	// no-op store), the daemon keeps serving and flows just run in memory
	// for this lifetime.
	flowStore, fserr := flow.NewStore(paths.Flows)
	if fserr != nil {
		log.Printf("flow: persistence disabled: %v", fserr)
		flowStore, _ = flow.NewStore("")
	}
	flowMgr := flow.NewManager(taskQueue, flowStore)
	flowMgr.OnFlowChange(srv.FlowChangeHook())
	// AddChangeObserver, not OnChange: the single OnChange slot belongs to
	// the WS broadcast wired above, and the two would starve each other.
	// This only wakes the reconciler sooner than its own tick would; losing
	// a frame costs latency, never a transition.
	taskQueue.AddChangeObserver(flowMgr.Notify)
	// Restore strictly before StartReconciler. Nothing orders this against
	// taskQueue.Start() — a pass re-derives every flow's position from its
	// tasks, so it is correct whenever the queue catches up (§5) — but a
	// reconciler running over a manager that has not adopted its records yet
	// would see no flows at all, and each record adopted afterwards would
	// look like a fresh flow with no rounds and get round 1 submitted a
	// second time.
	flowMgr.Restore()

	services := local.New(srv.Engine(), loader, jiraCfg, taskQueue, flowMgr,
		local.WithFeatureRuns(restoreFeatureRuns(paths.Runs)))
	srv.SetServices(services)

	// Beads. Installed before the scheduler and the reconciler start, so
	// no agent is dispatched without it and no flow transition is missed.
	lifecycle := wireBeads(services, runner, taskQueue, flowMgr, srv.FlowChangeHook())

	taskQueue.Start()
	flowMgr.StartReconciler()
	lifecycle.Start()
	stopRunSweeper := startRunSweeper(services)

	log.Printf("singularity daemon listening at %s (pid %d)", listenURL, os.Getpid())

	// Serve in a goroutine; the main goroutine waits on signals.
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	// Signal handling. Per spec, SIGHUP is ignored.
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	signal.Ignore(syscall.SIGHUP)
	defer signal.Stop(sigCh)

	select {
	case sig := <-sigCh:
		log.Printf("received %s, shutting down", sig)
	case err := <-serveErr:
		// Server exited on its own (e.g., listener closed).
		if err != nil {
			cleanupSocket(unixSocketPath)
			return fmt.Errorf("serve: %w", err)
		}
	}

	// Graceful shutdown: HTTP first (3s) so in-flight requests drain, then
	// the flow reconciler, then the scheduler (stopDrainTimeout, see
	// queue.Manager.Stop and flow.Manager.StopReconciler), then the
	// engine (which kills every agent and, for worktree-isolated ones, runs
	// git cleanup synchronously — not free), then socket file, then pidfile
	// (via the deferred release closure).
	//
	// `singularity daemon stop` SIGTERMs and SIGKILLs 10s later (see
	// cmd/singularity's Stop). This drain and the scheduler's stopDrainTimeout
	// are what is actually subtracted from that budget before eng.Shutdown
	// gets to run: 3s here plus the reconciler's and the scheduler's drains
	// (both bounded, and in practice both immediate) leaves eng.Shutdown the
	// remainder, currently a few seconds — sized for tearing down an
	// ordinary number of agents, not a guarantee under an unbounded number
	// of worktree-isolated ones. The listener wait below runs after
	// eng.Shutdown and is not part of that budget: skipping it only delays
	// socket cleanup, which the next startup sweeps regardless.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		log.Printf("http shutdown: %v", err)
	}
	// The reconciler stops before the scheduler, one level up from the same
	// rule: a pass that ran after Stop could Add round N+1 into a scheduler
	// that will never dispatch it. It is bounded by the queue's own budget
	// (flow.stopDrainTimeout, 3s) and a pass only does file reads and queue
	// calls, so the wait is short; when it does not complete we carry on
	// deliberately, because the record of every transition is already on
	// disk and the next startup re-derives the rest.
	// The bead lifecycle stops first. Whatever it had not reported yet is
	// reported after the next start.
	lifecycle.Stop()
	stopRunSweeper()
	if !flowMgr.StopReconciler() {
		log.Printf("flow: reconciler did not drain in time; continuing shutdown")
	}
	// The scheduler stops before the engine so it cannot dispatch a task
	// into an engine that is already tearing its agents down. Stop normally
	// returns at once (it cancels the run context first, so every pending
	// spawn is refused) and waits at most stopDrainTimeout for one spawn
	// already in flight. Being SIGKILLed here would skip eng.Shutdown and
	// the socket cleanup entirely, so when the drain does not complete we
	// carry on deliberately: the overlap risk is one in-flight StartTask,
	// and the alternative is orphaning every agent.
	if !taskQueue.Stop() {
		log.Printf("queue: scheduler did not drain in time; continuing shutdown")
	}
	if eng := srv.Engine(); eng != nil {
		eng.Shutdown()
	}
	// Wait briefly for Serve to return so the listener is closed. Not
	// counted against the SIGKILL budget above: eng.Shutdown has already
	// run by this point, so the worst this loses is the socket-file cleanup
	// a couple of lines down, which the next startup sweeps regardless.
	select {
	case <-serveErr:
	case <-time.After(2 * time.Second):
	}
	cleanupSocket(unixSocketPath)
	return nil
}

func cleanupSocket(path string) {
	if path == "" {
		return
	}
	_ = os.Remove(path)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// reapHerdrOrphans removes the hc terminals singularity created whose driver
// is gone, and no others (engine.ReapHerdrOrphans).
func reapHerdrOrphans() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	n, err := engine.ReapHerdrOrphans(ctx)
	if n > 0 {
		log.Printf("herdr: reaped %d orphaned hc terminal(s)", n)
	}
	if err != nil {
		log.Printf("WARNING: herdr: reaping orphaned hc terminals: %v", err)
	}
}
