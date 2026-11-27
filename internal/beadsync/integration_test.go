package beadsync

// The lifecycle behind the real engine, queue and flow manager: what the
// engine and the flow decide about a step has to arrive on the bead. Only
// the agent is a shell script, and bd is the fake.

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/engine"
	"gitlab.com/tanevanwifferen1/singularity/internal/flow"
	"gitlab.com/tanevanwifferen1/singularity/internal/queue"
)

const endOfPrompt = "__END_OF_PROMPT__"

// scriptedAgent runs script as every agent. The script finds its prompt in
// $prompt. A line "BACKGROUND" it prints is a Monitor tool call and "END"
// ends its turn.
type scriptedAgent struct {
	engine.Backend
	script string
}

func (b scriptedAgent) Binary() string { return "sh" }
func (b scriptedAgent) Args(string, string, int, []string) []string {
	return []string{"-c", `prompt=''
while IFS= read -r line; do
  [ "$line" = ` + endOfPrompt + ` ] && break
  prompt="$prompt
$line"
done
` + b.script + "\necho END\n"}
}
func (b scriptedAgent) PostStartCommands(string) [][]byte        { return nil }
func (b scriptedAgent) OneShotCommand(string) (string, []string) { return "true", nil }
func (b scriptedAgent) InitialInput(task, _ string) ([]byte, error) {
	return []byte(task + "\n" + endOfPrompt + "\n"), nil
}
func (b scriptedAgent) ParseEvent(line []byte) ([]*engine.BackendEvent, error) {
	ev := &engine.BackendEvent{Kind: engine.BackendText, Content: string(line)}
	switch string(line) {
	case "BACKGROUND":
		ev = &engine.BackendEvent{Kind: engine.BackendToolUse, ToolID: "m1", ToolName: "Monitor"}
	case "END":
		ev = &engine.BackendEvent{Kind: engine.BackendResult, Subtype: "success"}
	}
	return []*engine.BackendEvent{ev}, nil
}

type daemonParts struct {
	queue *queue.Manager
	flows *flow.Manager
	beads *fakeBeads
	life  *Lifecycle
}

func newDaemonParts(t *testing.T, script string) *daemonParts {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the agent is a shell script")
	}
	// Nothing of the developer's configuration.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.com")
	}

	eng := engine.New(4)
	eng.SetDefaultBackend(scriptedAgent{Backend: engine.NewClaudeBackend(), script: script})
	t.Cleanup(eng.Shutdown)
	q := queue.NewManager(queue.NewEngineRunner(eng), nil)
	store, err := flow.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	flows := flow.NewManager(q, store)
	q.AddChangeObserver(flows.Notify)
	q.Start()
	flows.StartReconciler()
	t.Cleanup(func() { flows.StopReconciler(); q.Stop() })

	b := &fakeBeads{status: "in_progress"}
	return &daemonParts{queue: q, flows: flows, beads: b, life: New(flows, q, b)}
}

// eventually drives the schedulers until cond holds.
func (d *daemonParts) eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			tasks, _ := d.queue.List("", nil)
			flows, _ := d.flows.List(nil)
			t.Fatalf("timed out waiting for %s\ntasks: %+v\nflows: %+v", what, tasks, flows)
		}
		d.queue.Wake()
		d.flows.Wake()
		time.Sleep(25 * time.Millisecond)
	}
}

func (d *daemonParts) beadFlow(t *testing.T, workDir string) flow.Flow {
	t.Helper()
	off := false
	opts := flow.TaskOptions{SmartRoute: &off}
	f, err := d.flows.Start(flow.StartRequest{
		Goal: "do the bead", WorkDir: workDir, Opts: opts, ReviewOpts: opts,
		BeadID: "t-1", BeadsDir: "/repo/.beads",
		BeadHeads: SnapshotHeads(context.Background(), workDir),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	return f
}

func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A work step that commits its own work leaves the commit step nothing to do.
// The bead still closes, naming the work step's commit.
func TestBeadFlowWhoseWorkStepCommitsClosesWithThatCommit(t *testing.T) {
	d := newDaemonParts(t, `case "$prompt" in
*"You are reviewing a change"*)
  path=$(printf '%s\n' "$prompt" | grep -A2 '^Write your verdict as JSON to this absolute path:' | tail -n 1)
  printf '{"verdict":"accept","summary":"ok","findings":[]}' > "$path" ;;
*"## Do not commit"*)
  echo work > work.txt && git add work.txt && git -c commit.gpgsign=false commit -q -m "feat: own commit" ;;
esac`)
	dir := t.TempDir()
	testGit(t, dir, "init", "-q")
	testGit(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
	base := testGit(t, dir, "rev-parse", "HEAD")

	f := d.beadFlow(t, dir)
	d.eventually(t, "the accepted flow and its commit step", func() bool {
		got, err := d.flows.Get(f.ID)
		if err != nil || got.State != flow.StateAccepted || got.CommitTaskID == "" {
			return false
		}
		task, err := d.queue.Get(got.CommitTaskID)
		return err == nil && task.State == queue.StateDone
	})
	head := testGit(t, dir, "rev-parse", "HEAD")
	if head == base {
		t.Fatal("setup: the work step did not commit")
	}
	got, _ := d.flows.Get(f.ID)
	if got.Rounds[0].CommittedHead != head {
		t.Errorf("round records committed head %q, want %q", got.Rounds[0].CommittedHead, head)
	}

	d.life.Sweep(context.Background())
	want := "close /repo/.beads t-1: singularity flow " + f.ID + " accepted in round 1; commit " + head
	if len(d.beads.writes) != 1 || d.beads.writes[0] != want {
		t.Errorf("bead writes = %q, want %q", d.beads.writes, want)
	}
}

const abandonsBackgroundWork = `echo BACKGROUND`

// A queued task whose agent ends its turn with background work still running
// has failed: its bead stays in_progress and is told why.
func TestBeadTaskFailedForBackgroundWorkKeepsTheBeadOpen(t *testing.T) {
	d := newDaemonParts(t, abandonsBackgroundWork)
	off := false
	tasks, err := d.queue.Add([]queue.TaskSpec{{
		Prompt: "do the bead", WorkDir: t.TempDir(), BeadID: "t-1", BeadsDir: "/repo/.beads",
		Opts: queue.TaskOptions{SmartRoute: &off},
	}})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	d.eventually(t, "the failed task", func() bool {
		got, err := d.queue.Get(tasks[0].ID)
		return err == nil && got.State.Terminal()
	})

	d.life.Sweep(context.Background())
	assertLeftInProgress(t, d.beads, "ended failed", "background work still running")
}

// The same for a flow: the work step fails, so the flow errors instead of
// reviewing the unfinished work.
func TestBeadFlowFailedForBackgroundWorkKeepsTheBeadOpen(t *testing.T) {
	d := newDaemonParts(t, abandonsBackgroundWork)
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/file", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f := d.beadFlow(t, dir)
	d.eventually(t, "the errored flow", func() bool {
		got, err := d.flows.Get(f.ID)
		return err == nil && got.State.Terminal()
	})

	d.life.Sweep(context.Background())
	assertLeftInProgress(t, d.beads, "flow "+f.ID+" ended error", "background work still running")
}

func assertLeftInProgress(t *testing.T, b *fakeBeads, wants ...string) {
	t.Helper()
	if b.status != "in_progress" {
		t.Errorf("bead status = %q", b.status)
	}
	if len(b.writes) != 1 || !strings.HasPrefix(b.writes[0], "comment /repo/.beads t-1: ") {
		t.Fatalf("bead writes = %q, want one comment", b.writes)
	}
	for _, want := range append(wants, "the bead is left in_progress") {
		if !strings.Contains(b.writes[0], want) {
			t.Errorf("comment lacks %q:\n%s", want, b.writes[0])
		}
	}
}
