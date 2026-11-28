package main

// The beads CLI tests run the real layers — CLI, client, daemon API,
// service — over a unix socket in a temp directory, with a fake bd on PATH.
// No running daemon is touched.

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
	"gitlab.com/tanevanwifferen1/singularity/internal/config"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
	"gitlab.com/tanevanwifferen1/singularity/internal/server"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
	"gitlab.com/tanevanwifferen1/singularity/internal/service/local"
)

type beadsHarness struct {
	t    *testing.T
	fake *beadstest.Fake
	// root holds the repos of project "x" (api, web) and of project "y"
	// (other).
	root, api, web, other string
	queue                 *queue.Manager
	// agents run the queue's tasks, once a test starts the scheduler.
	agents    *scriptedAgents
	flows     *flow.Manager
	flowStore *flow.Store
	// services builds the daemon's services again, over the same state.
	services func(...local.Option) *service.Services
	server   *server.Server
	// cfgPath is the projects.json the daemon reads.
	cfgPath string
}

func newBeadsHarness(t *testing.T) *beadsHarness {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(tmp, "home"))
	// The workflow state files live here, and os/user ignores HOME.
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmp, "config"))
	h := &beadsHarness{t: t, fake: beadstest.New(t), root: filepath.Join(tmp, "x")}
	h.api, h.web = filepath.Join(h.root, "api"), filepath.Join(h.root, "web")
	h.other = filepath.Join(tmp, "y", "other")
	for _, dir := range []string{h.api, h.web, h.other} {
		beadstest.GitRepo(t, dir)
	}

	def := func(name string, repos ...string) project.ProjectDef {
		d := project.ProjectDef{Name: name}
		for _, r := range repos {
			d.Repos = append(d.Repos, project.RepoDef{Name: filepath.Base(r), Path: r, DefaultBranch: "main"})
		}
		return d
	}
	cfg := project.ProjectConfig{Projects: map[string]project.ProjectDef{
		"x": def("Ex", h.api, h.web),
		"y": def("Why", h.other),
	}}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(tmp, "projects.json")
	if err := os.WriteFile(cfgPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	h.cfgPath = cfgPath
	loader, err := project.NewLoaderFromFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	// A queue whose scheduler is not started records tasks and never
	// dispatches them.
	h.agents = newScriptedAgents()
	h.queue = queue.NewManager(h.agents, nil)
	srv := server.New("unix", "")
	srv.SetUnixListener(true)
	store, err := flow.NewStore(filepath.Join(tmp, "flows"))
	if err != nil {
		t.Fatal(err)
	}
	// No reconciler runs: a started flow stays pending.
	h.flowStore = store
	h.flows = flow.NewManager(h.queue, store)
	h.server = srv
	h.services = func(opts ...local.Option) *service.Services {
		return local.New(srv.Engine(), loader, config.JiraConfig{}, h.queue, h.flows, opts...)
	}
	srv.SetServices(h.services())

	// Unix socket paths are limited to about 100 bytes.
	sockDir, err := os.MkdirTemp("", "bd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		_ = ln.Close()
	})

	oldGlobals, oldTTY := globals, isTTY
	t.Cleanup(func() { globals, isTTY = oldGlobals, oldTTY })
	globals.server, globals.json, globals.repo, globals.repoSource = "unix://"+sock, false, "", ""
	isTTY = false
	return h
}

// capture runs fn with stdout and stderr redirected and returns both.
func capture(t *testing.T, fn func() int) (code int, stdout, stderr string) {
	t.Helper()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	outCh, errCh := make(chan string), make(chan string)
	go func() { b, _ := io.ReadAll(outR); outCh <- string(b) }()
	go func() { b, _ := io.ReadAll(errR); errCh <- string(b) }()
	func() {
		defer func() { os.Stdout, os.Stderr = oldOut, oldErr; _ = outW.Close(); _ = errW.Close() }()
		code = fn()
	}()
	return code, <-outCh, <-errCh
}

// beads runs `singl beads <args>`.
func (h *beadsHarness) beads(args ...string) (int, string, string) {
	h.t.Helper()
	verb, rest := args[0], args[1:]
	return capture(h.t, func() int { return cmdBeads(context.Background(), verb, rest) })
}

// jsonOf runs a command with --json and decodes its stdout.
func (h *beadsHarness) jsonOf(args ...string) map[string]any {
	h.t.Helper()
	globals.json = true
	defer func() { globals.json = false }()
	code, out, errOut := h.beads(args...)
	if code != 0 {
		h.t.Fatalf("%v: exit %d: %s", args, code, errOut)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		h.t.Fatalf("%v: not JSON: %v\n%s", args, err, out)
	}
	return m
}

func mustContain(t *testing.T, label, got string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("%s lacks %q:\n%s", label, want, got)
		}
	}
}
