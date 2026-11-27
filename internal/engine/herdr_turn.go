package engine

// One turn of the driver: submit a prompt, wait for claude to stop working,
// tail the transcript meanwhile, and deliver follow-ups into the running
// turn.
//
// Completion comes from hc's own turn accounting (terminal.send with wait,
// then terminal.wait for each check-in). Rebuilding it from events.subscribe
// would repeat what hc already decides (startup idle, blocked, exit) over a
// long-lived connection that needs its own recovery; `wait --output` is for
// programs, not agents.

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"time"
)

// herdrTurnState is the payload of a __SINGL_STATE__ line.
type herdrTurnState struct {
	OK     bool   `json:"ok"`
	Status string `json:"status,omitempty"` // claude's status word
	Error  string `json:"error,omitempty"`
}

type herdrOutcome struct {
	state herdrTurnState
	dead  bool // the terminal is gone; the driver cannot go on
}

func herdrDone(status string) herdrOutcome {
	return herdrOutcome{state: herdrTurnState{OK: true, Status: status}}
}

func herdrFailed(status, format string, args ...any) herdrOutcome {
	return herdrOutcome{state: herdrTurnState{Status: status, Error: fmt.Sprintf(format, args...)}}
}

// herdrSendSlack is how long a send may take on top of its wait: hc holds the
// paste for up to 60s while a person has an unfinished draft.
const herdrSendSlack = 90 * time.Second

// runTurn submits one prompt and reports one result for it and for every
// follow-up that arrives before that result. All output is emitted first: the
// result is what marks the turn complete (handleResult), and whoever reads
// the transcript then must find the turn in it. It returns false when the
// terminal is gone.
func (d *herdrDriver) runTurn(text string) bool {
	d.busy.Store(true)
	defer d.busy.Store(false)

	d.trMu.Lock()
	d.replied = false
	d.trMu.Unlock()

	stopTail := make(chan struct{})
	tailed := make(chan struct{})
	go func() {
		defer close(tailed)
		for {
			select {
			case <-stopTail:
				return
			case <-d.ctx.Done():
				return
			case <-time.After(d.timing.poll):
				d.pollTranscript()
			}
		}
	}()

	var steered atomic.Bool
	submit := func(text string) func() herdrOutcome {
		return func() herdrOutcome { return d.submit(text) }
	}
	out := d.whileSteering(&steered, submit(text))
	for out.state.OK {
		d.settle()
		// A follow-up that was not typed into the turn runs now, under the
		// same result.
		if next, ok := d.inbox.tryPop(); ok {
			out = d.whileSteering(&steered, submit(next))
			continue
		}
		// One that claude queued as the turn ended starts a moment later.
		if steered.Swap(false) && !d.sleep(d.timing.steerGrace) {
			break
		}
		t, err := d.hc.get(d.ctx, d.terminal)
		switch {
		case hcKind(err) == hcKindNotFound:
			out = d.exited(err.Error())
		case err != nil:
			// The turn did end; a failed second look does not undo that.
		case t.State == hcStateFinished:
			out = d.exited(exitDetail(t))
		case t.word() == "working":
			d.expectReply()
			out = d.whileSteering(&steered, func() herdrOutcome { return d.await(time.Now().Add(d.timing.turn)) })
			continue
		case t.word() == "blocked":
			out = d.blocked(t)
		}
		break
	}

	close(stopTail)
	<-tailed
	d.pollTranscript()

	d.trMu.Lock()
	replied, path := d.replied, d.transcript.path
	d.trMu.Unlock()
	if out.state.OK && !replied {
		if path == "" {
			path = "not found"
		}
		d.emit(herdrMarkerErr, fmt.Sprintf("claude's transcript (%s) has no reply for this turn; read the terminal "+
			"with `hc read %s --lines 200`", path, d.terminal))
	}
	state, _ := json.Marshal(out.state)
	d.emit(herdrMarkerState, string(state))
	return !out.dead
}

// submit sends one prompt and waits for the turn it starts. The text travels
// in the request body, so its size is not limited by argv.
func (d *herdrDriver) submit(text string) herdrOutcome {
	d.expectReply()
	d.blockedBefore, _ = d.waits.elapsed()
	deadline := time.Now().Add(d.timing.turn)
	wait := d.waitSlice(deadline)

	ctx, cancel := context.WithTimeout(d.ctx, wait+herdrSendSlack)
	defer cancel()
	var sent hcSendResult
	err := d.hc.call(ctx, "terminal.send",
		hcSendParams{Terminal: d.terminal, Text: text, Wait: true, Timeout: positiveSeconds(wait)}, &sent)
	switch hcKind(err) {
	case hcKindNotFound, hcKindFinished:
		return d.exited(err.Error())
	case hcKindBlocked:
		// Never force: typing would answer claude's dialog.
		if t, gerr := d.hc.get(d.ctx, d.terminal); gerr == nil {
			return d.blocked(t)
		}
		return herdrFailed("blocked", "claude is blocked (%v); answer it with `hc attach %s`", err, d.terminal)
	}
	if err != nil {
		return herdrFailed("", "send prompt: %v; it may or may not have arrived, so read the terminal "+
			"(`hc read %s --lines 200`) before you send it again", err, d.terminal)
	}
	if sent.Started != nil && !*sent.Started {
		return d.confirmStarted(sent.Turn, deadline)
	}
	if sent.Wait == nil {
		return d.await(deadline)
	}
	return d.judge(sent.Wait, deadline)
}

// await waits, one check-in at a time, until claude stops working.
func (d *herdrDriver) await(deadline time.Time) herdrOutcome {
	failures := 0
	for {
		if d.turnLeft(deadline) <= 0 {
			return d.expired()
		}
		wait := d.waitSlice(deadline)
		ctx, cancel := context.WithTimeout(d.ctx, wait+hcCallTimeout)
		var result hcWaitResult
		err := d.hc.call(ctx, "terminal.wait",
			hcTargetParams{Terminal: d.terminal, Timeout: positiveSeconds(wait)}, &result)
		cancel()
		switch {
		case hcKind(err) == hcKindNotFound:
			return d.exited(err.Error())
		case err != nil:
			// Waiting is safe to repeat (the core may be restarting).
			if failures++; failures >= 10 || !d.sleep(time.Second) {
				return herdrFailed("", "waiting for claude: %v", err)
			}
		case result.Ended:
			return d.judge(&result, deadline)
		default:
			failures = 0 // a check-in
		}
	}
}

// judge turns the end of a wait into the turn's outcome.
func (d *herdrDriver) judge(w *hcWaitResult, deadline time.Time) herdrOutcome {
	if !w.Ended {
		if w.Reason == "not_started" {
			return d.confirmStarted(w.Turn, deadline)
		}
		return d.await(deadline)
	}
	switch w.Reason {
	case "exit":
		if w.ExitCode != nil {
			return d.exited(fmt.Sprintf("exit code %d", *w.ExitCode))
		}
		return d.exited("claude exited")
	case "status":
	default:
		return herdrFailed("", "hc wait ended for an unknown reason %q", w.Reason)
	}
	word := ""
	if w.Status != nil {
		word = *w.Status
	}
	switch word {
	case "done", "idle":
		return herdrDone(word)
	case "blocked", "error":
		t, err := d.hc.get(d.ctx, d.terminal)
		if err != nil {
			t = &hcTerminal{}
		}
		if word == "blocked" {
			return d.blocked(t)
		}
		return herdrFailed(word, "claude reports an error (%s); read it with `hc read %s --lines 200`",
			t.Status.describe(), d.terminal)
	case "", "working":
		// A cleared status says nothing yet.
		if !d.sleep(d.timing.startPoll) {
			return herdrFailed("", "shutting down")
		}
		return d.await(deadline)
	}
	return herdrFailed(word, "claude reported the unknown status %q", word)
}

// confirmStarted handles a send hc did not see start within its few seconds.
// The prompt is never resent: it may be in. Either claude is working after
// all, or the turn already came and went (the turn number moved), or this
// fails.
func (d *herdrDriver) confirmStarted(sendTurn uint64, deadline time.Time) herdrOutcome {
	giveUp := time.Now().Add(d.timing.startedGrace)
	for {
		t, err := d.hc.get(d.ctx, d.terminal)
		switch {
		case hcKind(err) == hcKindNotFound:
			return d.exited(err.Error())
		case err != nil:
		case t.State == hcStateFinished:
			return d.exited(exitDetail(t))
		case t.word() == "working":
			return d.await(deadline)
		case t.word() == "blocked":
			return d.blocked(t)
		case t.Turn > sendTurn && (t.word() == "done" || t.word() == "idle"):
			return herdrDone(t.word())
		}
		if time.Now().After(giveUp) || !d.sleep(d.timing.startPoll) {
			return herdrFailed("", "claude did not start working on the prompt (a local command, or the paste was "+
				"not submitted); check with `hc read %s --lines 200`", d.terminal)
		}
	}
}

// expired stops a turn that ran past its limit, so claude does not go on
// working unsupervised.
func (d *herdrDriver) expired() herdrOutcome {
	ctx, cancel := context.WithTimeout(d.ctx, hcCallTimeout)
	defer cancel()
	var result hcInterruptResult
	outcome := ""
	if err := d.hc.call(ctx, "terminal.interrupt", hcTargetParams{Terminal: d.terminal}, &result); err != nil {
		outcome = "interrupt failed: " + err.Error()
	} else {
		outcome = "outcome: " + result.Outcome
	}
	return herdrFailed("", "turn exceeded %s; interrupted (%s)", d.timing.turn, outcome)
}

func (d *herdrDriver) blocked(t *hcTerminal) herdrOutcome {
	return herdrFailed("blocked", "claude is blocked (%s); answer it with `hc attach %s`", t.Status.describe(), d.terminal)
}

func (d *herdrDriver) exited(why string) herdrOutcome {
	out := herdrFailed("", "claude's terminal %s ended during the turn (%s)%s", d.terminal, why, d.screenTail())
	out.dead = true
	return out
}

func (d *herdrDriver) waitSlice(deadline time.Time) time.Duration {
	left := d.turnLeft(deadline)
	if _, waiting := d.waits.elapsed(); waiting {
		// The limit stands still, however little of it is left.
		left = d.timing.checkIn
	}
	return max(min(d.timing.checkIn, left), time.Millisecond)
}

// turnLeft is what remains of the turn limit. The time the agent waited on
// operator questions during this turn does not count against it, as it does
// not against the engine's own timeout (enforceTimeout).
func (d *herdrDriver) turnLeft(deadline time.Time) time.Duration {
	waited, _ := d.waits.elapsed()
	return time.Until(deadline.Add(waited - d.blockedBefore))
}

// positiveSeconds is a wait timeout as hc takes it. Never zero, which would
// be dropped from the request and mean hc's default.
func positiveSeconds(d time.Duration) float64 {
	return max(d, time.Millisecond).Seconds()
}

// expectReply forgets the previous final reply before waiting for another.
func (d *herdrDriver) expectReply() {
	d.trMu.Lock()
	d.final = false
	d.trMu.Unlock()
}

// settle drains the transcript after claude stopped working. hc can report
// "done" before claude has written its reply, so this waits for the final
// reply and a moment of silence, within settleCap.
func (d *herdrDriver) settle() {
	giveUp := time.Now().Add(d.timing.settleCap)
	for {
		d.pollTranscript()
		d.trMu.Lock()
		settled := d.final && time.Since(d.lastRecord) >= d.timing.settleQuiet
		d.trMu.Unlock()
		if settled || time.Now().After(giveUp) || !d.sleep(min(d.timing.poll, 100*time.Millisecond)) {
			return
		}
	}
}

// pollTranscript forwards the conversation records claude has written since
// the previous poll. The other records are claude's bookkeeping, some of them
// far larger than the engine's line limit.
func (d *herdrDriver) pollTranscript() {
	d.trMu.Lock()
	defer d.trMu.Unlock()
	err := d.transcript.poll(func(record string) {
		d.lastRecord = time.Now()
		info := herdrClassifyRecord(record)
		switch {
		case info.final:
			d.final = true
		case info.reopens:
			d.final = false
		}
		d.replied = d.replied || info.reply
		if !info.forward {
			return
		}
		if small, ok := herdrShrinkRecord(record); ok {
			d.emit(herdrMarkerJSONL, small)
		} else {
			d.emit(herdrMarkerErr, fmt.Sprintf("a transcript record of %d bytes is too large to show", len(record)))
		}
	})
	if err != nil {
		d.emit(herdrMarkerErr, fmt.Sprintf("claude transcript %s: %v", d.transcript.path, err))
	}
}
