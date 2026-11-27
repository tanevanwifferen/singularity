package engine

import (
	"bufio"
	"context"
	"encoding/base64"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// The driver is the subprocess herdrBackend spawns for one agent: the
// singularity binary re-invoked as `singularity herdr-driver …` (see
// cmd/singularity/main.go and herdrBackend.Binary). It owns one herdr core
// terminal running interactive claude, reads prompts on stdin and speaks the
// marker protocol on stdout that herdrBackend.ParseEvent reads.
//
// It is a process, not a goroutine, because that is the Backend contract, and
// because the terminal belongs to the hc server: something has to end it when
// the agent is killed, which the driver does on SIGTERM (see
// herdrBackend.TerminationGrace).
const (
	// herdrMarkerInit is printed once, when claude is ready for input. The
	// payload is the terminal's address.
	herdrMarkerInit = "__SINGL_INIT__"
	// herdrMarkerState ends a turn. The payload is a herdrTurnState.
	herdrMarkerState = "__SINGL_STATE__"
	// herdrMarkerErr carries a driver-level error message.
	herdrMarkerErr = "__SINGL_ERR__"
)

// herdrTaskPrefix marks a stdin line carrying base64 prompt text (see
// herdrTaskLine). Base64 keeps multi-line task text on one line.
const herdrTaskPrefix = "T:"

// herdrBlockedPrefix prefixes the stdin lines that tell the driver the agent
// started ("B:1") or stopped ("B:0") waiting on operator questions.
const herdrBlockedPrefix = "B:"

const (
	herdrDefaultPollMS      = 500
	herdrDefaultTurnTimeout = 30 * time.Minute
	// Cleanup waits at most herdrCreateGrace for a terminal.run in flight,
	// then at most herdrCleanupTimeout for kill+rm. The sum must stay under
	// herdrTerminationGrace.
	herdrCreateGrace    = 3 * time.Second
	herdrCleanupTimeout = 6 * time.Second
)

// herdrTimings are the driver's waits. Tests shorten them.
type herdrTimings struct {
	turn      time.Duration // limit for one result
	poll      time.Duration // transcript tail
	watch     time.Duration // liveness check between turns
	checkIn   time.Duration // longest single wait call
	start     time.Duration // claude becoming ready
	pause     time.Duration // the basic step between two looks or tries
	settleCap time.Duration // longest wait for the final reply
}

func defaultHerdrTimings() herdrTimings {
	return herdrTimings{
		turn:      herdrDefaultTurnTimeout,
		poll:      herdrDefaultPollMS * time.Millisecond,
		watch:     5 * time.Second,
		checkIn:   60 * time.Second,
		start:     120 * time.Second,
		pause:     500 * time.Millisecond,
		settleCap: 5 * time.Second,
	}
}

// herdrDriver holds one agent's driver state.
type herdrDriver struct {
	name      string
	hc        hcClient
	claude    string   // absolute path
	agentArgs []string // claude's own flags
	labels    map[string]string
	// env are extra NAME=value pairs for the terminal's environment.
	env    []string
	timing herdrTimings
	// trustFile is claude's config file, where start marks the work dir
	// trusted (herdr_trust.go). Empty disables the step.
	trustFile string

	// ctx is cancelled by cleanup so that an in-flight wait ends with it.
	ctx    context.Context
	cancel context.CancelFunc

	outMu sync.Mutex
	out   *bufio.Writer

	// termMu guards terminal and unconfirmed, and is held across
	// terminal.run so that cleanup cannot miss a terminal being created.
	termMu   sync.Mutex
	terminal string // hc address; empty until created
	// unconfirmed: terminal.run got no reply, so a terminal may exist.
	unconfirmed bool

	inbox *herdrInbox
	// deadline is that of the result in progress, the turn loop's own. It
	// does not count the time in waits since blockedBefore (turnLeft).
	deadline      time.Time
	waits         herdrBlockClock
	blockedBefore time.Duration

	trMu       sync.Mutex // guards transcript and the three fields below
	transcript *herdrTranscriptTailer
	lastRecord time.Time
	replied    bool // an assistant record arrived in this turn
	final      bool // the reply that ends claude's turn has arrived

	busy atomic.Bool // a turn is running; it detects a dead terminal itself
	dead chan struct{}
	// deadOnce closes dead: the terminal is gone, or nobody reads stdout.
	deadOnce sync.Once

	cleanupOnce  sync.Once
	shuttingDown atomic.Bool // stops emit once cleanup has begun
}

func newHerdrDriver(out io.Writer, transcript *herdrTranscriptTailer) *herdrDriver {
	ctx, cancel := context.WithCancel(context.Background())
	return &herdrDriver{
		timing:     defaultHerdrTimings(),
		ctx:        ctx,
		cancel:     cancel,
		out:        bufio.NewWriter(out),
		inbox:      newHerdrInbox(),
		transcript: transcript,
		dead:       make(chan struct{}),
	}
}

// herdrLabelFlag collects repeated --label k=v flags.
type herdrLabelFlag map[string]string

func (f herdrLabelFlag) String() string { return "" }

func (f herdrLabelFlag) Set(s string) error {
	k, v, ok := strings.Cut(s, "=")
	if !ok || k == "" {
		return fmt.Errorf("want key=value, got %q", s)
	}
	f[k] = v
	return nil
}

// repeatedFlag collects a flag given more than once.
type repeatedFlag []string

func (f *repeatedFlag) String() string { return strings.Join(*f, " ") }

func (f *repeatedFlag) Set(v string) error {
	*f = append(*f, v)
	return nil
}

// RunHerdrDriver implements the `singularity herdr-driver` subcommand. It is
// spawned by herdrBackend, not by users.
func RunHerdrDriver(args []string) int {
	labels := herdrLabelFlag{}
	fs := flag.NewFlagSet("herdr-driver", flag.ContinueOnError)
	name := fs.String("name", "", "hc terminal name")
	hcBin := fs.String("hc", "", "herdr core binary (default: ai.herdr_binary, then hc, then herdr-core)")
	turnMS := fs.Int64("turn-timeout-ms", herdrDefaultTurnTimeout.Milliseconds(), "limit for one turn")
	pollMS := fs.Int("poll-ms", herdrDefaultPollMS, "how often to read claude's transcript during a turn")
	sessionID := fs.String("session-id", "", "claude session id (also passed to claude after `--`)")
	transcriptDir := fs.String("transcript-dir", herdrClaudeConfigDir(), "claude config dir holding projects/*/<session>.jsonl")
	trustFile := fs.String("claude-config", herdrClaudeConfigFile(), "claude config file to mark the work dir trusted in (empty: skip)")
	fs.Var(labels, "label", "extra terminal label, key=value (repeatable)")
	var env repeatedFlag
	fs.Var(&env, "env", "NAME=value to set in the terminal (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *name == "" {
		fmt.Fprintln(os.Stderr, "herdr-driver: --name is required")
		return 2
	}
	if *hcBin == "" {
		*hcBin = configuredHCBinary()
	}
	bin, err := resolveHCBinary(*hcBin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "herdr-driver: %v\n", err)
		return 1
	}

	d := newHerdrDriver(os.Stdout, newHerdrTranscriptTailer(*transcriptDir, *sessionID))
	d.name = *name
	d.hc = hcClient{bin: bin}
	d.agentArgs = fs.Args()
	d.labels = labels
	d.env = env
	d.trustFile = *trustFile
	if *turnMS > 0 {
		d.timing.turn = time.Duration(*turnMS) * time.Millisecond
	}
	if *pollMS > 0 {
		d.timing.poll = time.Duration(*pollMS) * time.Millisecond
	}

	// SIGTERM (Agent.kill's first signal) and SIGINT: end the terminal and
	// go. The hc server owns it, so just exiting would leave claude running.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		<-sigs
		d.cleanup()
		os.Exit(0)
	}()
	// A reader that died (a SIGKILLed daemon or one-shot caller) must not
	// kill the driver with SIGPIPE before it can clean up: with the signal
	// caught, the write fails instead and emit ends the driver.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)

	return d.run(os.Stdin)
}

// run is the driver's whole lifecycle: set up, relay stdin, tear down.
func (d *herdrDriver) run(stdin io.Reader) int {
	defer d.cleanup()

	if err := d.start(); err != nil {
		fmt.Fprintf(os.Stderr, "herdr-driver: %v\n", err)
		return 1
	}
	d.emit(herdrMarkerInit, d.terminal)

	go d.watchTerminal()

	// Nothing can interrupt relay's blocking read of stdin, so it races
	// d.dead; abandoning it is fine, because the process exits next.
	relayDone := make(chan struct{})
	go func() {
		d.relay(stdin)
		close(relayDone)
	}()
	select {
	case <-relayDone:
	case <-d.dead:
	}
	select {
	case <-d.dead:
		return 1
	default:
		return 0
	}
}

func (d *herdrDriver) markDead() { d.deadOnce.Do(func() { close(d.dead) }) }

// watchTerminal ends the driver when claude goes away between turns (it
// crashed, or the owner killed the terminal). Without this the agent never
// reaches a terminal state and keeps its work directory occupied. Only a
// finished or unknown terminal counts; other errors are retried.
func (d *herdrDriver) watchTerminal() {
	for d.sleep(d.timing.watch) {
		if d.busy.Load() {
			continue
		}
		t, err := d.hc.get(d.ctx, d.terminal)
		var why string
		switch {
		case hcKind(err) == hcKindNotFound:
			why = err.Error()
		case err == nil && t.State == hcStateFinished:
			why = exitDetail(t)
		default:
			continue
		}
		if d.busy.Load() {
			continue // a turn began meanwhile and reports this itself
		}
		d.emit(herdrMarkerErr, fmt.Sprintf("hc terminal %s is gone (%s): claude exited or the terminal was "+
			"killed; driver exiting", d.terminal, why))
		d.markDead()
		return
	}
}

// sleep waits for dur and reports false when the driver is shutting down.
func (d *herdrDriver) sleep(dur time.Duration) bool {
	select {
	case <-d.ctx.Done():
		return false
	case <-time.After(dur):
		return true
	}
}

// emit writes one base64 marker line to stdout.
func (d *herdrDriver) emit(marker, payload string) {
	if d.shuttingDown.Load() {
		return
	}
	d.outMu.Lock()
	defer d.outMu.Unlock()
	fmt.Fprintf(d.out, "%s%s\n", marker, base64.StdEncoding.EncodeToString([]byte(payload)))
	if err := d.out.Flush(); err != nil {
		d.markDead()
	}
}

// cleanup kills and removes the terminal, which is what stops claude. Safe to
// call more than once and from the signal handler; a second caller blocks
// until the first is done.
func (d *herdrDriver) cleanup() {
	d.cleanupOnce.Do(func() {
		d.shuttingDown.Store(true)
		d.cancel()
		d.termMu.Lock()
		terminal, unconfirmed := d.terminal, d.unconfirmed
		d.termMu.Unlock()
		if terminal == "" && !unconfirmed {
			return
		}
		// d.ctx is cancelled; bounded so that a stuck core cannot hold the
		// driver past Agent.kill's grace period.
		ctx, cancel := context.WithTimeout(context.Background(), herdrCleanupTimeout)
		defer cancel()
		var err error
		if terminal != "" {
			err = d.hc.destroy(ctx, terminal)
		} else {
			err = d.destroyOwn(ctx)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "herdr-driver: cleanup: %v\n", err)
		}
	})
}
