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
// A broken connection shows the thread offline (detach). From the first failed
// attempt to reach the runner again, or to reach it at all, the thread also
// says why: one notice per outage, rewritten only when the reason's text
// changes, so a machine that stays unreachable adds no event per attempt.
//
// A person's command that needs the runner (one that leaves a line for the
// agent, a forced stop, or one that waits for the session to catch up) does
// not wait out the backoff: it retries at once, at most once per wait, so a
// burst of commands cannot turn the backoff into a busy loop.

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/martoast/papaya/internal/runner"
)

const (
	retryBase   = 250 * time.Millisecond
	retryCap    = 30 * time.Second
	retryJitter = 0.2 // the largest share of a wait the jitter takes off
)

// outage is the notice of the current run of failures to reach the runner.
type outage struct {
	id   string // the notice item; "" before the first failure
	pos  int64  // where it was placed, kept when its text is rewritten
	text string // what it says now
}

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

// scheduleRetry arms the wait before the next attempt.
func (a *actor) scheduleRetry() {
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

// reachedRunner resets the backoff: a connection has caught up with the log,
// or a write was acknowledged. The next failure starts a new outage.
func (a *actor) reachedRunner() {
	a.attempt, a.kicked = 0, false
	a.outage = outage{}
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
// thread shows offline.
func (a *actor) connFailed(cause error, offline bool) {
	text := msgNotConnected(cause)
	if a.broken == nil && ((offline && !a.thread.Offline) || text != a.outage.text) {
		b := a.newBatch()
		if offline {
			b.t.Offline = true
		}
		if text != a.outage.text {
			if a.outage.id == "" {
				a.outage.id, a.outage.pos = noticeID(a.id, "offline", a.m.cfg.NewID("n")), b.managerPos()
			}
			b.putItem(b.notice(a.outage.id, a.outage.pos, "warn", text))
		}
		if err := a.commit(b); err != nil {
			a.fail(err)
			return
		}
		a.outage.text = text
	}
	a.scheduleRetry()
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
