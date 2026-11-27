package queue

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/engine"
)

// TestHelperHerdrDriver is not a test: it is the `singularity herdr-driver`
// that the stub `singularity` of TestDecoratorReachesEveryBackend runs.
func TestHelperHerdrDriver(t *testing.T) {
	if os.Getenv("SINGL_TEST_HERDR_DRIVER") != "1" {
		return
	}
	args := os.Args[slices.Index(os.Args, "--")+1:]
	if len(args) == 0 || args[0] != "herdr-driver" {
		os.Exit(1)
	}
	os.Exit(engine.RunHerdrDriver(args[1:]))
}

// The decorator's paragraph and environment must reach the agent whatever
// backend runs it. Every program is a stub, hc included: claude and pi are
// children of the engine, but herdr's claude runs in an hc terminal, which
// gets only what terminal.run carries.
func TestDecoratorReachesEveryBackend(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stubs are shell scripts")
	}
	const paragraph = "bead-paragraph-marker"
	const beadsDir = "/pinned/.beads"

	for _, backend := range []string{"claude", "pi", "herdr"} {
		t.Run(backend, func(t *testing.T) {
			dir := t.TempDir()
			stub := func(name, script string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range []string{"claude", "pi"} {
				stub(name, `printf %s "$BEADS_DIR" > '`+dir+`/agent.env'; exec cat > '`+dir+`/agent.stdin'`)
			}
			stub("singularity", `SINGL_TEST_HERDR_DRIVER=1 exec '`+os.Args[0]+
				`' -test.run='^TestHelperHerdrDriver$' -- "$@"`)
			fixtures, err := filepath.Abs("../engine/testdata/hc")
			if err != nil {
				t.Fatal(err)
			}
			stub("hc", `IFS= read -r req
printf '%s\n' "$req" >> '`+dir+`/hc.log'
case "$req" in
*'"method":"hello"'*) f=hello ;;
*'"method":"terminal.run"'*) f=run.claude ;;
*'"method":"terminal.wait"'*) f=wait.done ;;
*'"method":"terminal.get"'*) f=get.idle ;;
*'"method":"terminal.send"'*) f=send.wait_done ;;
*'"method":"terminal.kill"'*) f=kill.claude ;;
*'"method":"terminal.rm"'*) f=rm.ok ;;
*'"method":"terminal.list"'*) echo '{"id":1,"jsonrpc":"2.0","result":{"terminals":[]}}'; exit 0 ;;
*) f=read.plain ;;
esac
cat '`+fixtures+`'/$f.json
`)
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			// Nothing of the developer's: no ai.herdr_binary, no claude config.
			t.Setenv("HOME", t.TempDir())
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
			t.Setenv("BEADS_DIR", "/inherited/.beads")

			eng := engine.New(1)
			t.Cleanup(eng.Shutdown)
			r := NewEngineRunner(eng)
			r.SetTaskDecorator(func(context.Context, Task) (string, []string) {
				return paragraph, []string{"BEADS_DIR=" + beadsDir}
			})
			task := Task{ID: "t1", QueueID: "q1", Title: "title", Prompt: "do the work", WorkDir: t.TempDir(),
				Opts: TaskOptions{Backend: backend, Model: "haiku", Effort: "low"}}
			if _, err := r.StartTask(context.Background(), task); err != nil {
				t.Fatalf("StartTask: %v", err)
			}

			var prompt, env string
			deadline := time.Now().Add(20 * time.Second)
			for {
				if backend == "herdr" {
					prompt, env = hcDelivery(dir)
				} else {
					in, _ := os.ReadFile(filepath.Join(dir, "agent.stdin"))
					got, _ := os.ReadFile(filepath.Join(dir, "agent.env"))
					prompt, env = string(in), string(got)
				}
				if strings.Contains(prompt, paragraph) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("the paragraph never reached the agent; prompt so far: %q", prompt)
				}
				time.Sleep(20 * time.Millisecond)
			}
			if !strings.Contains(prompt, "do the work") {
				t.Errorf("prompt lost the task: %q", prompt)
			}
			if env != beadsDir {
				t.Errorf("agent BEADS_DIR = %q, want %q", env, beadsDir)
			}
		})
	}
}

// hcDelivery is what the stub hc was told: the text typed into the terminal
// and the BEADS_DIR the terminal was created with.
func hcDelivery(dir string) (prompt, beadsDir string) {
	data, _ := os.ReadFile(filepath.Join(dir, "hc.log"))
	for _, line := range strings.Split(string(data), "\n") {
		var req struct {
			Method string `json:"method"`
			Params struct {
				Text string            `json:"text"`
				Env  map[string]string `json:"env"`
			} `json:"params"`
		}
		if json.Unmarshal([]byte(line), &req) != nil {
			continue
		}
		switch req.Method {
		case "terminal.run":
			beadsDir = req.Params.Env["BEADS_DIR"]
		case "terminal.send":
			prompt += req.Params.Text
		}
	}
	return prompt, beadsDir
}
