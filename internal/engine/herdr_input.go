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

// herdrInbox queues the prompts read from stdin. It is unbounded: any fixed
// capacity can fill, and then the engine's write to the driver's stdin (made
// while serving an API request) blocks for the rest of the turn. It has one
// consumer at a time: the turn loop between turns, the steerer during one.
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

func (q *herdrInbox) pushFront(text string) {
	q.mu.Lock()
	q.queue = append([]string{text}, q.queue...)
	q.mu.Unlock()
}

func (q *herdrInbox) tryPop() (string, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.queue) == 0 {
		return "", false
	}
	text := q.queue[0]
	q.queue = q.queue[1:]
	return text, true
}

// next blocks for a prompt; false once stdin is at EOF and all are taken.
func (q *herdrInbox) next() (string, bool) {
	for {
		if text, ok := q.tryPop(); ok {
			return text, true
		}
		select {
		case <-q.ready:
		case <-q.eof:
			return q.tryPop()
		}
	}
}

// nextOrStop blocks for a prompt until stop closes, and takes nothing after.
func (q *herdrInbox) nextOrStop(stop <-chan struct{}) (string, bool) {
	for {
		select {
		case <-stop:
			return "", false
		default:
		}
		if text, ok := q.tryPop(); ok {
			return text, true
		}
		select {
		case <-q.ready:
		case <-stop:
			return "", false
		}
	}
}

// relay reads prompt lines from stdin into the inbox and runs turns, until
// stdin is at EOF and every prompt has had its turn.
func (d *herdrDriver) relay(stdin io.Reader) {
	turns := make(chan struct{})
	go func() {
		defer close(turns)
		for {
			text, ok := d.inbox.next()
			if !ok || d.ctx.Err() != nil {
				return
			}
			if !d.runTurn(text) {
				d.markDead()
				return
			}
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
// prompt is in, and after the turn ended. A refused message goes back to the
// front of the inbox.
func (d *herdrDriver) steer(stop <-chan struct{}, steered *atomic.Bool) {
	for {
		text, ok := d.inbox.nextOrStop(stop)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(d.ctx, herdrSendSlack)
		err := d.hc.call(ctx, "terminal.send", hcSendParams{Terminal: d.terminal, Text: text, If: "working"}, nil)
		cancel()
		switch hcKind(err) {
		case hcKindStatusMismatch, hcKindBlocked:
			d.inbox.pushFront(text)
			select {
			case <-stop:
				return
			case <-d.ctx.Done():
				return
			case <-time.After(d.timing.steerRetry):
			}
		default:
			if err == nil {
				steered.Store(true)
				continue
			}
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
