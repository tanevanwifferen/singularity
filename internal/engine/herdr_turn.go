package engine

// One turn of the driver: submit a prompt, wait for claude to stop working,
// tail the transcript meanwhile, and deliver follow-ups into the turn.
// Completion is hc's own turn accounting (terminal.send with wait, then
// terminal.wait per check-in); events.subscribe would rebuild it, and `wait
// --output` is for programs, not agents.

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

// runTurn reports one result for a prompt and the follow-ups that arrive
// before it. They share one turn limit. All output is emitted first, because
// the result is what marks the turn complete (handleResult). A failed result
// names the follow-ups that did not run.
func (d *herdrDriver) runTurn(text string) herdrOutcome {
	d.busy.Store(true)
	defer d.busy.Store(false)
	d.blockedBefore, _ = d.waits.elapsed()
	d.deadline = time.Now().Add(d.timing.turn)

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
	out := d.whileSteering(&steered, func() herdrOutcome { return d.submit(text) })
	for out.state.OK {
		d.settle()
		// A follow-up that was not typed into the turn runs now.
		if next, ok := d.inbox.peek(); ok {
			if d.turnLeft() <= 0 {
				out = herdrFailed("", "turn exceeded %s before a follow-up could run", d.timing.turn)
				break
			}
			d.inbox.take()
			out = d.whileSteering(&steered, func() herdrOutcome { return d.submit(next) })
			continue
		}
		// One that claude queued as the turn ended starts a moment later.
		if steered.Swap(false) && !d.sleep(3*d.timing.pause) {
			break
		}
		t, bad := d.look()
		if bad != nil {
			out = *bad
		} else if t.word() == "working" {
			d.expectReply()
			out = d.whileSteering(&steered, d.await)
			continue
		} else if _, more := d.inbox.peek(); more {
			continue // it arrived during the look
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
	if !out.state.OK {
		for next, ok := d.inbox.take(); ok; next, ok = d.inbox.take() {
			d.emit(herdrMarkerErr, notDelivered(next))
		}
	}
	d.emitState(out.state)
	return out
}

func (d *herdrDriver) emitState(s herdrTurnState) {
	state, _ := json.Marshal(s)
	d.emit(herdrMarkerState, string(state))
}

func notDelivered(prompt string) string {
	return fmt.Sprintf("follow-up not delivered, because the turn failed: %q", truncate(prompt, 200))
}

// submit sends one prompt and waits for the turn it starts. The text travels
// in the request body, so argv does not limit its size.
func (d *herdrDriver) submit(text string) herdrOutcome {
	d.expectReply()
	wait := d.waitSlice()

	ctx, cancel := context.WithTimeout(d.ctx, wait+herdrSendSlack)
	defer cancel()
	var sent hcSendResult
	err := d.hc.call(ctx, "terminal.send",
		hcParams{"terminal": d.terminal, "text": text, "wait": true, "timeout": positiveSeconds(wait)}, &sent)
	switch hcKind(err) {
	case hcKindNotFound, hcKindFinished:
		return d.exited(err.Error())
	case hcKindBlocked:
		// Never force: typing would answer claude's dialog.
		if _, bad := d.look(); bad != nil {
			return *bad
		}
		return herdrFailed("blocked", "claude is blocked (%v); answer it with `hc attach %s`", err, d.terminal)
	}
	if err != nil {
		return herdrFailed("", "send prompt: %v; it may or may not have arrived, so read the terminal "+
			"(`hc read %s --lines 200`) before you send it again", err, d.terminal)
	}
	if sent.Started != nil && !*sent.Started {
		return d.confirmStarted(sent.Turn)
	}
	if sent.Wait == nil {
		return d.await()
	}
	return d.judge(sent.Wait)
}

// await waits, one check-in at a time, until claude stops working.
func (d *herdrDriver) await() herdrOutcome {
	failures := 0
	for {
		if d.turnLeft() <= 0 {
			return d.expired()
		}
		began, wait := time.Now(), d.waitSlice()
		ctx, cancel := context.WithTimeout(d.ctx, wait+hcCallTimeout)
		var result hcWaitResult
		err := d.hc.call(ctx, "terminal.wait",
			hcParams{"terminal": d.terminal, "timeout": positiveSeconds(wait)}, &result)
		cancel()
		pause := d.timing.pause - time.Since(began)
		switch {
		case hcKind(err) == hcKindNotFound:
			return d.exited(err.Error())
		case err != nil:
			// Waiting is safe to repeat (the core may be restarting).
			if failures++; failures >= 10 {
				return herdrFailed("", "waiting for claude: %v", err)
			}
			pause = time.Second
		case result.Ended:
			return d.judge(&result)
		default:
			failures = 0 // a check-in
		}
		// A check-in can come back at once (a message, not a timeout).
		if !d.sleep(pause) {
			return herdrFailed("", "shutting down")
		}
	}
}

// judge turns the end of a wait into the turn's outcome.
func (d *herdrDriver) judge(w *hcWaitResult) herdrOutcome {
	if !w.Ended {
		if w.Reason == "not_started" {
			return d.confirmStarted(w.Turn)
		}
		return d.await()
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
		if !d.sleep(d.timing.pause) {
			return herdrFailed("", "shutting down")
		}
		return d.await()
	}
	return herdrFailed(word, "claude reported the unknown status %q", word)
}

// look reads claude's state. bad is the outcome when the terminal is gone or
// claude is blocked. A failed call gives neither: it proves nothing.
func (d *herdrDriver) look() (t hcTerminal, bad *herdrOutcome) {
	got, err := d.hc.get(d.ctx, d.terminal)
	var out herdrOutcome
	switch {
	case hcKind(err) == hcKindNotFound:
		out = d.exited(err.Error())
	case err != nil:
		return t, nil
	case got.State == hcStateFinished:
		out = d.exited(exitDetail(got))
	case got.word() == "blocked":
		out = d.blocked(got)
	default:
		return *got, nil
	}
	return t, &out
}

// confirmStarted handles a send hc did not see start. The prompt is never
// resent, because it may be in. Either claude is working after all, or the
// turn already came and went (the turn number moved), or this fails.
func (d *herdrDriver) confirmStarted(sendTurn uint64) herdrOutcome {
	giveUp := time.Now().Add(30 * d.timing.pause)
	for {
		t, bad := d.look()
		switch {
		case bad != nil:
			return *bad
		case t.word() == "working":
			return d.await()
		case t.Turn > sendTurn && (t.word() == "done" || t.word() == "idle"):
			return herdrDone(t.word())
		}
		if time.Now().After(giveUp) || !d.sleep(d.timing.pause) {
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
	var result struct {
		Outcome string `json:"outcome"` // stopped, exited, still_working or unknown
	}
	outcome := ""
	if err := d.hc.call(ctx, "terminal.interrupt", hcParams{"terminal": d.terminal}, &result); err != nil {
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

func (d *herdrDriver) waitSlice() time.Duration {
	left := d.turnLeft()
	if _, waiting := d.waits.elapsed(); waiting {
		// The limit stands still, however little of it is left.
		left = d.timing.checkIn
	}
	return max(min(d.timing.checkIn, left), time.Millisecond)
}

// turnLeft is what remains of the turn limit. The time the agent waited on
// operator questions during this turn does not count against it, as it does
// not against the engine's own timeout (enforceTimeout).
func (d *herdrDriver) turnLeft() time.Duration {
	waited, _ := d.waits.elapsed()
	return time.Until(d.deadline.Add(waited - d.blockedBefore))
}

// positiveSeconds is a wait timeout as hc takes it. Zero means hc's default.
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
		settled := d.final && time.Since(d.lastRecord) >= d.timing.pause
		d.trMu.Unlock()
		if settled || time.Now().After(giveUp) || !d.sleep(min(d.timing.poll, 100*time.Millisecond)) {
			return
		}
	}
}

// emitOversized reports a transcript record too large for the engine to take.
func (d *herdrDriver) emitOversized(size int64) {
	d.emit(herdrMarkerErr, fmt.Sprintf("skipped an oversized event of %d bytes (claude transcript record)", size))
}

// pollTranscript forwards the new conversation records. The other records are
// claude's bookkeeping. A record over the engine's line limit would be dropped
// there, so it is reported instead of sent.
func (d *herdrDriver) pollTranscript() {
	d.trMu.Lock()
	defer d.trMu.Unlock()
	d.transcript.oversized = d.emitOversized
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
		switch {
		case !info.forward:
		case len(record) > herdrMaxRecordBytes:
			d.emitOversized(int64(len(record)))
		default:
			d.emit(herdrMarkerJSONL, record)
		}
	})
	if err != nil {
		d.emit(herdrMarkerErr, fmt.Sprintf("claude transcript %s: %v", d.transcript.path, err))
	}
}
