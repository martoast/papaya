package threads

// Waiting before the runner is tried again.
//
// Every failure to reach or use the runner is retried after a wait, never at
// once: an attach that fails, a provisioning (EnsureBinary, Start) that fails,
// a connection that breaks, a write that fails in transit. The wait doubles
// from retryBase up to retryCap, shortened at random by up to retryJitter of
// itself, and starts again from retryBase once a connection has caught up
// with the runner log (synced) or a write is acknowledged. While it waits the
// actor is idle: the retry is one timer (Config.NewTimer) in its select loop.
//
// runner.ErrNotFound from an attach that may start the agent is not a failure:
// it says no runner exists for the thread, and the answer is to provision one
// and attach again (dial). Only a provisioning that then fails waits.
//
// A broken connection shows the thread offline (detach). Once an outage has
// lasted Config.OutageNoticeAfter, the thread also says why: one notice per
// thread, whatever the number of outages or hub restarts (its id is fixed,
// so a new outage moves and rewrites it rather than adding one), rewritten
// only when the reason's text changes, and hidden again (level "cleared")
// as soon as the agent is reached. Alex, 2026-12-06: dozens of these piled
// up in one chat while main restarted, each outage adding its own.
//
// A person's command that needs the runner (one that leaves a line for the
// agent, a forced stop, or one that waits for the session to catch up) does
// not wait out the backoff: it retries at once, at most once per wait, so a
// burst of commands cannot turn the backoff into a busy loop.
//
// Reaching the runner is not the same as starting the agent. A provisioning
// that fails (the binary cannot be installed, or the agent cannot be
// started) can leave a runner state directory behind, and an attach to it
// replays an empty stopped log and reaches synced at once. While provisioning
// keeps failing, that synced does not reset the schedule or start a new
// outage (caughtUp): only evidence that the agent runs does (a start that
// succeeds, a hello that shows a process, an acknowledged write). Without
// that rule every attempt looked like a recovery followed by a fresh
// failure, at the first wait each time, each with a notice of its own
// (16-cutover.md F4).
//
// A provisioning that fails startFailLimit times in a row for the same reason
// is not going to recover by itself: the run waiting for it fails with that
// reason, the queue moves on, and the next message tries again from the
// start. A machine that cannot be reached at all keeps being retried at the
// cap: it may come back by itself, and the person can stop the run.
//
// Whether a reason changed is judged on its text with the volatile parts
// (ids, counters, durations: any word with a digit in it) taken out
// (reasonKey), so an error that embeds a request id is one reason.

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

const (
	retryBase   = 250 * time.Millisecond
	retryCap    = 30 * time.Second
	retryJitter = 0.2 // the largest share of a wait the jitter takes off

	// startFailLimit is how many provisionings in a row may fail for the same
	// reason before the run waiting for them fails. With the schedule above
	// the last one comes about 3.4 s after the first: long enough to ride
	// out a hiccup, short enough that a person who has to fix the machine
	// learns it while still looking.
	startFailLimit = 5
)

// outage is the notice of the current run of failures to reach the runner.
type outage struct {
	since int64  // unix ms of the outage's first failure; 0: no outage
	id    string // the notice item; "" until it is shown
	pos   int64  // where it was placed, kept when its text is rewritten
	text  string // what it says now
	key   string // reasonKey of text
}

// provFailure counts the provisionings in a row that failed for one reason.
type provFailure struct {
	key string
	n   int
}

// provisionError marks an error of provisioning (EnsureBinary or Start), as
// opposed to one of reaching the runner (Attach).
type provisionError struct{ err error }

func (e *provisionError) Error() string { return e.err.Error() }
func (e *provisionError) Unwrap() error { return e.err }

// volatileWord matches a word with a digit in it: an id, a counter, a
// duration, a pid, an address. Two errors that differ only there give the
// same reason.
var volatileWord = regexp.MustCompile(`[\w.:/-]*\d[\w.:/-]*`)

// reasonKey is what decides whether a failure's reason changed.
func reasonKey(text string) string { return volatileWord.ReplaceAllString(text, "#") }

// retryWait is the wait before reconnect attempt n (1-based).
func (m *Manager) retryWait(n int) time.Duration {
	if m.cfg.Backoff != nil {
		return m.cfg.Backoff(n)
	}
	d := retryBase
	for i := 1; i < n && d < retryCap; i++ {
		d *= 2
	}
	d = min(d, retryCap)
	return d - time.Duration(float64(d)*retryJitter*m.cfg.Rand())
}

// scheduleRetry arms the wait before the next attempt. One failure is one
// wait: a wait already armed is kept, so a connection that ends while a start
// on it is failing is one failed attempt, not two.
func (a *actor) scheduleRetry() {
	if a.retryC != nil {
		return
	}
	a.attempt++
	a.stopRetry()
	d := a.m.retryWait(a.attempt)
	if d <= 0 {
		// Only a schedule given in Config.Backoff waits nothing; the retry
		// still goes through the select loop, never recursively.
		c := make(chan time.Time, 1)
		c <- time.Time{}
		a.retryC = c
		return
	}
	a.retry = a.m.cfg.NewTimer(d)
	a.retryC = a.retry.C()
}

func (a *actor) stopRetry() {
	if a.retry != nil {
		a.retry.Stop()
	}
	a.retry, a.retryC = nil, nil
}

// retryNow makes the attempt the wait was for.
func (a *actor) retryNow() {
	a.stopRetry()
	if a.hold == holdRetry {
		a.hold = holdNone
	}
	a.connect()
	a.pump()
}

// kick cuts the current wait short for a person's command that needs the
// runner: once per wait (kicked is cleared when the timer fires or a
// connection succeeds).
func (a *actor) kick() {
	if a.retryC == nil || a.kicked || a.broken != nil {
		return
	}
	a.kicked = true
	a.retryNow()
}

// reachedRunner resets the backoff: the agent runs (a start succeeded, a
// hello shows a process, or a write was acknowledged). The next failure
// starts a new outage.
func (a *actor) reachedRunner() {
	a.attempt, a.kicked = 0, false
	shown := a.outage.id
	pos := a.outage.pos
	a.outage = outage{}
	a.provFail = provFailure{}
	if shown != "" && a.broken == nil {
		// The agent is reachable again: the notice is history, not news.
		b := a.newBatch()
		b.putItem(b.notice(shown, pos, noticeCleared, "Papaya reached the agent on its machine again."))
		if err := a.commit(b); err != nil {
			a.fail(err)
		}
	}
}

// noticeCleared is the level of an outage notice whose outage ended; the
// page does not draw it.
const noticeCleared = "cleared"

// outageNoticeID is the one outage notice of a thread.
func outageNoticeID(threadID string) string { return noticeID(threadID, "offline", "current") }

// caughtUp handles a connection that has read the log to its end (synced).
// It resets the backoff only when no provisioning is failing: a stopped
// runner left behind by a failed start reaches synced at once and says
// nothing about whether the agent can be started.
func (a *actor) caughtUp() {
	if a.provFail.n > 0 {
		return
	}
	a.reachedRunner()
}

// maxShown bounds the text of an error shown on the thread or logged.
const maxShown = 300

func clip(s string) string {
	if utf8.RuneCountInString(s) <= maxShown {
		return s
	}
	return string([]rune(s)[:maxShown]) + "…"
}

func msgNotConnected(cause error) string {
	return "Papaya cannot reach the agent on its machine (" + clip(cause.Error()) + "). It keeps trying."
}

// connFailed records a failed attempt to reach the runner and arms the wait
// before the next one. offline: the attempt was for a connection, so the
// thread shows offline. The notice is written when the outage begins and
// rewritten in place only when the reason changes (reasonKey).
func (a *actor) connFailed(cause error, offline bool) {
	text := msgNotConnected(cause)
	key := reasonKey(text)
	if pe := (*provisionError)(nil); errors.As(cause, &pe) {
		if pk := reasonKey(pe.Error()); pk == a.provFail.key {
			a.provFail.n++
		} else {
			a.provFail = provFailure{key: pk, n: 1}
		}
		if a.provFail.n >= startFailLimit && a.thread.ActiveRunID != "" {
			a.giveUpStart(pe)
			return
		}
	}
	now := a.m.now()
	if a.outage.since == 0 {
		a.outage.since = now
	}
	show := now-a.outage.since >= a.m.cfg.OutageNoticeAfter.Milliseconds()
	if a.broken == nil && ((offline && !a.thread.Offline) || (show && key != a.outage.key)) {
		b := a.newBatch()
		if offline {
			b.t.Offline = true
		}
		if show && key != a.outage.key {
			if a.outage.id == "" {
				a.outage.id, a.outage.pos = outageNoticeID(a.id), b.managerPos()
			}
			b.putItem(b.notice(a.outage.id, a.outage.pos, "warn", text))
		}
		if err := a.commit(b); err != nil {
			a.fail(err)
			return
		}
		if show {
			a.outage.text, a.outage.key = text, key
		}
	}
	a.scheduleRetry()
}

func msgStartGivenUp(cause error) string {
	return fmt.Sprintf("Papaya could not start the agent on its machine (%s), %d times in a row. Fix this on the machine, then send the message again.",
		clip(cause.Error()), startFailLimit)
}

// giveUpStart fails the run that waits for an agent that cannot be started
// (startFailLimit failures for one reason), in one batch with the outage
// notice rewritten in place to say Papaya stopped trying. Ending the run
// starts the next queued one, which gets attempts of its own; with nothing
// queued nothing waits, so no retry is armed and the next message tries again
// from the first wait.
func (a *actor) giveUpStart(cause error) {
	msg := msgStartGivenUp(cause)
	a.stopRetry()
	a.attempt, a.kicked, a.provFail = 0, false, provFailure{}
	if a.broken != nil {
		return
	}
	b := a.newBatch()
	if err := b.endRun(agent.RunFailed, &agent.Failure{Class: agent.FailStartup, Message: msg}, nil); err != nil {
		a.fail(err)
		return
	}
	if a.outage.id == "" {
		a.outage.id, a.outage.pos = outageNoticeID(a.id), b.managerPos()
	}
	b.putItem(b.notice(a.outage.id, a.outage.pos, "warn",
		"Papaya stopped trying to start the agent on its machine ("+clip(cause.Error())+"). Fix this on the machine, then send your message again."))
	b.attend(agent.AttentionNotReady, "The agent could not be started on its machine: "+clip(cause.Error())+".")
	if err := a.commit(b); err != nil {
		a.fail(err)
		return
	}
	a.outage = outage{}
	a.pump()
}

// ---- error frames no request claimed ----

// terminalRunnerErrs are the runner errors after which this connection
// cannot be used (runner/protocol.go): a newer attach generation owns the
// writes (ErrReadOnly), or the agent is closing or has exited (ErrClosing,
// ErrStopped), so the runner's state must be read again from a fresh attach.
// A transport error is terminal too, and arrives as an error from Next.
var terminalRunnerErrs = []error{runner.ErrReadOnly, runner.ErrClosing, runner.ErrStopped}

// terminalRunnerErr maps the text of an error frame to the terminal error it
// reports, or nil. The runner sends each error's text as the frame's message,
// as the runner client reads it (mapRunnerError).
func terminalRunnerErr(msg string) error {
	for _, e := range terminalRunnerErrs {
		if strings.Contains(msg, e.Error()) {
			return e
		}
	}
	return nil
}

// maxRunnerErrs bounds the distinct unmatched runner errors one actor reports.
const maxRunnerErrs = 16

// runnerErr handles an error frame that no request of ours claimed: the
// runner client hands an "err" frame to Next only when its id matches no write
// it is waiting for (a stop frame carries none). Only a terminal error drops
// the connection. Any other (a stop refused as stale, a frame the runner could
// not read) leaves the connection and what it delivers untouched: it is logged
// and shown on the thread once per distinct message.
func (a *actor) runnerErr(msg string) {
	if terminalRunnerErr(msg) != nil {
		a.detach()
		return
	}
	if a.runnerErrs[msg] || len(a.runnerErrs) >= maxRunnerErrs {
		return
	}
	a.runnerErrs[msg] = true
	a.m.cfg.Logf("threads: thread %s: the runner reported an error that matches nothing sent: %s", a.id, clip(msg))
	if a.broken != nil {
		return
	}
	b := a.newBatch()
	b.keepStatus = true
	b.putItem(b.notice(noticeID(a.id, "runner-error", a.m.cfg.NewID("n")), b.managerPos(), "warn",
		"The agent's machine reported an error Papaya cannot match to anything it sent ("+clip(msg)+"). The connection is kept."))
	if err := a.commit(b); err != nil {
		a.fail(err)
	}
}
