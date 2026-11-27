package engine

// What comes in on stdin: the queue of prompts, and the delivery of
// follow-ups into a running turn.

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// herdrInbox queues the prompts read from stdin. It is unbounded, because
// with a full queue the engine's write to stdin (made while serving an API
// request) blocks. It has one consumer at a time: the turn loop between
// turns, the steerer during one.
type herdrInbox struct {
	mu    sync.Mutex
	queue []string
	ready chan struct{}
	eof   chan struct{}
}

func newHerdrInbox() *herdrInbox {
	return &herdrInbox{ready: make(chan struct{}, 1), eof: make(chan struct{})}
}

func (q *herdrInbox) push(text string) {
	q.mu.Lock()
	q.queue = append(q.queue, text)
	q.mu.Unlock()
	select {
	case q.ready <- struct{}{}:
	default:
	}
}

func (q *herdrInbox) peek() (string, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.queue) == 0 {
		return "", false
	}
	return q.queue[0], true
}

func (q *herdrInbox) take() (string, bool) {
	text, ok := q.peek()
	if ok {
		q.mu.Lock()
		q.queue = q.queue[1:]
		q.mu.Unlock()
	}
	return text, ok
}

// wait blocks until a prompt is queued; false once stop is closed.
func (q *herdrInbox) wait(stop <-chan struct{}) bool {
	for {
		select {
		case <-stop:
			return false
		default:
		}
		if _, ok := q.peek(); ok {
			return true
		}
		select {
		case <-q.ready:
		case <-stop:
			return false
		}
	}
}

// relay reads prompt lines from stdin into the inbox and runs turns, until
// stdin is at EOF and every prompt has had its result.
func (d *herdrDriver) relay(stdin io.Reader) {
	turns := make(chan struct{})
	go func() {
		defer close(turns)
		failed := false
		for {
			d.inbox.wait(d.inbox.eof)
			text, ok := d.inbox.take() // after EOF, what is left
			if !ok || d.ctx.Err() != nil {
				return
			}
			if failed {
				// Sent before the engine saw the failure. It must not run:
				// a success would complete the failed agent and merge its
				// worktree. A second failure changes nothing there.
				d.emitState(herdrTurnState{Error: notDelivered(text)})
				continue
			}
			out := d.runTurn(text)
			if out.dead {
				d.markDead()
				return
			}
			failed = !out.state.OK
		}
	}()

	// A bufio.Reader, not a Scanner: prompt text is unbounded.
	r := bufio.NewReader(stdin)
	for {
		line, err := r.ReadString('\n')
		trimmed := strings.TrimRight(line, "\r\n")
		// Read here and not by the turn loop: it must take effect while a
		// turn is running.
		if waiting, ok := strings.CutPrefix(trimmed, herdrBlockedPrefix); ok {
			d.waits.set(waiting == "1")
		}
		if encoded, ok := strings.CutPrefix(trimmed, herdrTaskPrefix); ok {
			if text, derr := base64.StdEncoding.DecodeString(encoded); derr != nil {
				d.emit(herdrMarkerErr, fmt.Sprintf("herdr-driver: undecodable prompt line: %v", derr))
			} else {
				d.inbox.push(string(text))
			}
		}
		if err != nil {
			break
		}
	}
	close(d.inbox.eof)
	<-turns
}

// whileSteering runs wait with follow-ups being typed into the running turn.
func (d *herdrDriver) whileSteering(steered *atomic.Bool, wait func() herdrOutcome) herdrOutcome {
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.steer(stop, steered)
	}()
	out := wait()
	close(stop)
	<-done
	return out
}

// steer types follow-ups into the turn as they arrive. `if: working` makes hc
// refuse, typing nothing, unless claude is working: before the turn's own
// prompt is in, and after the turn ended. A refused message stays queued.
func (d *herdrDriver) steer(stop <-chan struct{}, steered *atomic.Bool) {
	for d.inbox.wait(stop) {
		text, _ := d.inbox.peek()
		ctx, cancel := context.WithTimeout(d.ctx, herdrSendSlack)
		err := d.hc.call(ctx, "terminal.send", hcParams{"terminal": d.terminal, "text": text, "if": "working"}, nil)
		cancel()
		if kind := hcKind(err); kind == hcKindStatusMismatch || kind == hcKindBlocked {
			select {
			case <-stop:
				return
			case <-time.After(d.timing.pause):
				continue
			}
		}
		d.inbox.take()
		if err == nil {
			steered.Store(true)
		} else {
			// No resend: the text may have arrived.
			d.emit(herdrMarkerErr, fmt.Sprintf("follow-up may not have reached claude (%v); check with "+
				"`hc read %s --lines 200` before you send it again", err, d.terminal))
		}
	}
}

// herdrBlockClock accounts the time the agent waits on operator questions. A
// question has no timeout: claude sits in the ask_questions tool call for as
// long as the answer takes, and to hc that is a turn still working.
type herdrBlockClock struct {
	mu      sync.Mutex
	waiting bool
	since   time.Time
	total   time.Duration // of the waits that ended
}

func (c *herdrBlockClock) set(waiting bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if waiting == c.waiting {
		return
	}
	if waiting {
		c.since = time.Now()
	} else {
		c.total += time.Since(c.since)
	}
	c.waiting = waiting
}

// elapsed is the time waited so far, the current wait included, and whether
// the agent is waiting now.
func (c *herdrBlockClock) elapsed() (time.Duration, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.waiting {
		return c.total + time.Since(c.since), true
	}
	return c.total, false
}
