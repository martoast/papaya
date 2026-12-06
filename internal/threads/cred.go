package threads

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
)

// Sign-ins held by the hub (docs/chat/19-providers.md, 19.13).
//
// A thread whose Account names a hub account (agent.HubAccountID) runs its
// agent with a credential socket: the agent asks the runner for a token
// whenever it wants one, and the runner answers with the token the hub last
// handed it, from memory. This file is the hub's half:
//
//   - Nothing is written to such a process until it holds a credential
//     handed over on the current connection (credReady, in pump): not even
//     the handshake, since the agent may ask for a token as it starts.
//   - The credential is handed over off the actor's goroutine (Credentials
//     may ask the provider for a new token, which takes a while), and its
//     outcome comes back as an event (credRes).
//   - Before it runs out it is handed over again: Credentials decides whether
//     that needs a new token. The runner keeps answering with the one it has
//     until it expires, so a hub that cannot reach the provider for a while
//     changes nothing the agent sees until then.
//   - When the account can no longer be used (removed, its grant on this
//     machine taken away, or it needs a new sign-in), the chat stops and says
//     why: the work waiting for the process fails, the process is retired and
//     stopped like one that broke the protocol, and nothing falls back to
//     another sign-in. The same happens when the owner takes the account away
//     while a process holds it (Manager.CredentialRevoked).
//   - A process's credential is released when the process ends.

// Credentials hands sign-ins the hub holds to agent processes.
type Credentials interface {
	// Token returns a current access token for the agent process proc of
	// thread t, and when it expires (unix ms; 0 for one that does not). It
	// may ask the provider for a new one. An error wrapping
	// ErrCredentialFinal means the account cannot be used for this thread any
	// more; any other error is worth trying again.
	Token(ctx context.Context, t agent.Thread, proc string) (token string, expiresAt int64, err error)
	// Release forgets what was handed to proc (it ended).
	Release(t agent.Thread, proc string)
}

// ErrCredentialFinal marks a Credentials error that trying again cannot fix.
var ErrCredentialFinal = errors.New("threads: the account can no longer be used")

const (
	// credRefreshMargin is how long before its expiry a credential is handed
	// over again by default.
	credRefreshMargin = 5 * time.Minute
	// credRefreshMarginGemini is how long before its expiry a Gemini credential
	// is handed over again: agy refuses tokens with <5 min left, so refresh at
	// 15 min remaining.
	credRefreshMarginGemini = 15 * time.Minute
	// credMinWait bounds how soon a refresh is tried again.
	credMinWait = 30 * time.Second
	// credRetryWait is the pause after a failure that may pass.
	credRetryWait = 15 * time.Second
	// credFirstTries is how many times the first hand-over to a process is
	// tried before its work fails: nothing reaches that process until one
	// works.
	credFirstTries = 4
)

func credRefreshMarginFor(agentKind string) time.Duration {
	if agentKind == agent.KindGemini {
		return credRefreshMarginGemini
	}
	return credRefreshMargin
}

// Retirement reason and thread error of a process whose account went.
const (
	reasonCredential  = "its account can no longer be used"
	msgCredentialGone = "The account this chat uses can no longer be used"
)

type credState struct {
	link     int64  // the connection the credential was handed over on
	proc     string // the process it is for
	ok       bool   // handed over and acknowledged on (link, proc)
	busy     bool   // a hand-over is under way
	expires  int64  // of the credential handed over, unix ms; 0: does not expire
	issued   string // the process Credentials was asked for: released at its end
	failures int    // hand-overs to issued that failed in a row
	timer    Timer
	c        <-chan time.Time
}

type credResult struct {
	link    int64
	proc    string
	expires int64
	err     error
}

type revokeMsg struct {
	proc  string
	reply chan error
}

// DefaultAccountResolver, optionally implemented by Credentials, supplies the
// default hub account ("hub:<id>") for existing Claude threads that have no
// account recorded yet so every chat uses the single hub auth store.
type DefaultAccountResolver interface {
	DefaultAccount(agentKind, machineKey, owner string) string
}

// effectiveAccount returns t.Account, or the default hub account when t is a
// Claude thread with no account recorded yet.
func (a *actor) effectiveAccount(t agent.Thread) string {
	if t.Account == agent.AccountMachine {
		return ""
	}
	if t.Account != "" {
		return t.Account
	}
	// Every provider (one hub auth store), not only Claude. But a Codex or
	// Gemini thread whose native session was already opened on the
	// machine's own sign-in keeps it: those agents keep their sessions under
	// the home they ran in, and a hub account runs them in another, where
	// the session cannot be resumed. (Claude keeps its config dir either way.)
	if t.Agent != agent.KindClaude && t.NativeOpened {
		return ""
	}
	if r, ok := a.m.cfg.Credentials.(DefaultAccountResolver); ok {
		return r.DefaultAccount(t.Agent, t.Machine, t.Owner)
	}
	return ""
}

// usesHubCred reports whether the thread's agent runs on a sign-in the hub
// holds.
func (a *actor) usesHubCred() bool {
	_, ok := agent.HubAccountID(a.effectiveAccount(a.thread))
	return ok
}

// credReady reports whether lines may go to the running process: always for
// a thread on the machine's own sign-in, and for one on a hub account only
// once the process holds a credential handed over on this connection.
func (a *actor) credReady() bool {
	if !a.usesHubCred() {
		return true
	}
	return a.link != nil && a.cred.ok && a.cred.link == a.link.id && a.cred.proc == a.proc
}

// syncCred keeps the credential state in step with the running process and
// the connection. It runs after everything the actor does.
func (a *actor) syncCred() {
	if a.cred.issued != "" && a.cred.issued != a.proc {
		// That process ended: what was handed to it is forgotten.
		if c := a.m.cfg.Credentials; c != nil {
			lt := a.thread
			lt.Account = a.effectiveAccount(lt)
			c.Release(lt, a.cred.issued)
		}
		a.cred.issued, a.cred.failures = "", 0
		a.cred.ok = false
		a.stopCredTimer()
	}
	if a.cred.ok && (a.link == nil || a.cred.link != a.link.id) {
		// A new connection: the runner may still hold it, but nobody can
		// tell, so it is handed over again before anything is written, now
		// rather than at the old connection's refresh time.
		a.cred.ok = false
		a.stopCredTimer()
	}
}

// ensureCred starts handing the credential to the running process, unless
// a hand-over is already under way.
func (a *actor) ensureCred() {
	a.syncCred()
	if a.cred.busy || a.proc == "" || a.link == nil || a.retiredRunning() {
		return
	}
	creds := a.m.cfg.Credentials
	if creds == nil {
		a.credFailed("this Papaya does not hold accounts")
		return
	}
	l, proc, t := a.link, a.proc, a.thread
	t.Account = a.effectiveAccount(t)
	cc, ok := l.conn.(runner.CredentialConn)
	if !ok || !runner.HasCap(l.conn.Hello(), runner.CapCred) {
		a.credFailed("the Papaya runner on " + t.Machine + " is too old for hub accounts; it is updated when the next chat starts there")
		return
	}
	a.stopCredTimer()
	a.cred.busy = true
	a.cred.issued = proc
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		token, expires, err := creds.Token(l.ctx, t, proc)
		if err == nil {
			err = cc.SetCredential(l.ctx, proc, "", token, expires)
		}
		select {
		case a.credRes <- credResult{link: l.id, proc: proc, expires: expires, err: err}:
		case <-l.ctx.Done():
		}
	}()
}

// handleCredResult takes the outcome of a hand-over.
func (a *actor) handleCredResult(r credResult) {
	a.cred.busy = false
	if a.link == nil || r.link != a.link.id || r.proc != a.proc || a.retiredRunning() {
		// The connection or the process changed meanwhile: the next pump
		// hands over to the one that runs now.
		a.pump()
		return
	}
	now := a.m.now()
	if r.err != nil {
		final := errors.Is(r.err, ErrCredentialFinal) || errors.Is(r.err, runner.ErrCredUnsupported)
		stillGood := a.cred.ok && a.cred.link == r.link && a.cred.proc == r.proc &&
			(a.cred.expires == 0 || a.cred.expires-now > int64(credMinWait/time.Millisecond))
		switch {
		case final:
			a.credFailed(credWords(r.err))
		case stillGood:
			// The runner keeps answering with the one it has: try again.
			log.Printf("threads: %s: refreshing its account's token failed, trying again: %v", a.id, r.err)
			a.armCredTimer(credMinWait)
		case !a.cred.ok && a.cred.failures+1 < credFirstTries:
			a.cred.failures++
			log.Printf("threads: %s: handing its account's token to the agent failed (%d of %d): %v", a.id, a.cred.failures, credFirstTries, r.err)
			a.armCredTimer(credRetryWait)
		default:
			a.credFailed("its token could not be refreshed (" + credWords(r.err) + ")")
		}
		return
	}
	a.cred.ok, a.cred.link, a.cred.proc, a.cred.expires, a.cred.failures = true, r.link, r.proc, r.expires, 0
	if r.expires > 0 {
		wait := time.Duration(r.expires-now)*time.Millisecond - credRefreshMarginFor(a.thread.Agent)
		a.armCredTimer(max(wait, credMinWait))
	}
	a.pump()
}

// credDue hands the credential over again: a refresh, or another try.
func (a *actor) credDue() {
	a.cred.timer, a.cred.c = nil, nil
	if a.usesHubCred() && a.proc != "" && a.link != nil && !a.retiredRunning() {
		a.ensureCred()
	}
}

func (a *actor) armCredTimer(d time.Duration) {
	a.stopCredTimer()
	a.cred.timer = a.m.cfg.NewTimer(d)
	a.cred.c = a.cred.timer.C()
}

func (a *actor) stopCredTimer() {
	if a.cred.timer != nil {
		a.cred.timer.Stop()
		a.cred.timer, a.cred.c = nil, nil
	}
}

// credRevoked is the owner taking the account away while proc holds it
// (Manager.CredentialRevoked). The vault already refuses it a new token.
func (a *actor) credRevoked(proc string) error {
	if proc == "" || proc != a.proc || !a.usesHubCred() {
		return nil // that process is not running any more
	}
	a.credFailed("it was removed, or is no longer allowed on " + a.thread.Machine)
	return nil
}

// credFailed stops the chat because its account cannot be used: the work
// waiting for the process fails with the reason, the process is retired and
// stopped, and the credential it may hold is cleared. Nothing falls back to
// another sign-in; the next message tries the account again.
func (a *actor) credFailed(why string) {
	a.stopCredTimer()
	b := a.newBatch()
	var marks []mark
	if proc := a.proc; proc != "" && !a.retiredRunning() {
		if l := a.link; l != nil && a.cred.ok && a.cred.link == l.id && a.cred.proc == proc {
			// Cleared first, in case the stop does not get through: the
			// runner drops it at the process's end anyway.
			if cc, ok := l.conn.(runner.CredentialConn); ok {
				l.wg.Add(1)
				go func() {
					defer l.wg.Done()
					if err := cc.SetCredential(l.ctx, proc, "", "", 0); err != nil && !errors.Is(err, runner.ErrStaleProcess) {
						log.Printf("threads: %s: clearing the token of %s: %v", a.id, proc, err)
					}
				}()
			}
		}
		m, err := a.fenceWithOutbox(proc, reasonCredential)
		if err != nil {
			a.fail(err)
			return
		}
		marks = m
	}
	a.cred.ok = false
	m, err := b.failForCredential(why, marks)
	if err != nil {
		a.fail(err)
		return
	}
	marks = append(marks, m...)
	if err := b.settleRows(marks, nil); err != nil {
		a.fail(err)
		return
	}
	if err := a.commit(b); err != nil {
		a.fail(fmt.Errorf("commit the end of a chat whose account went: %w", err))
		return
	}
	a.stopRetired()
}

// failForCredential fails what was waiting to run, like a permission change
// that was not confirmed (mode.go, modeFailed): the active run when its
// message was not handed over yet, every queued run, and the messages not
// handed over. Rows marked already (by the retirement) are left as they are.
func (b *batch) failForCredential(why string, marked []mark) ([]mark, error) {
	a := b.a
	rows, err := a.store().PendingOutbox(a.ctx, a.id)
	if err != nil {
		return nil, err
	}
	text := msgCredentialGone + ": " + why + "."
	failure := &agent.Failure{Class: agent.FailUnknown, Message: text}
	done := func(id string) bool {
		return slices.ContainsFunc(marked, func(m mark) bool { return m.row.ID == id })
	}
	var marks []mark
	activeHeld := false
	active := b.runs[b.t.ActiveRunID]
	for _, r := range rows {
		if (r.Kind != kindTurn && r.Kind != kindSteer) || a.handedToRunner(r.ID) {
			continue
		}
		if r.Kind == kindTurn && active.ID != "" && active.UserItemID == userItemID(a.id, r.ID) {
			activeHeld = true
		}
		if done(r.ID) {
			continue
		}
		marks = append(marks, mark{row: r, state: store.OutboxUndeliverable, reason: reasonCredential, quiet: true})
		if r.Kind == kindSteer {
			if err := b.failSteer(r.ID); err != nil {
				return nil, err
			}
		}
	}
	if activeHeld {
		active.Status, active.CompletedAt, active.Failure = agent.RunFailed, b.now, failure
		b.putRun(active)
		b.steers = slices.DeleteFunc(b.steers, func(s steerRef) bool { return s.runID == active.ID })
		b.t.ActiveRunID, b.t.PendingRequestID, b.t.PendingKind, b.t.Phase = "", "", "", ""
		b.t.Status, b.t.LastError, b.t.LastErrorClass = agent.ThreadFailed, text, agent.FailUnknown
	}
	for _, r := range b.queued() {
		r.Status, r.QueuePos, r.CompletedAt, r.Failure = agent.RunFailed, 0, b.now, failure
		b.putRun(r)
	}
	b.putItem(b.notice(noticeID(a.id, "account", fmt.Sprint(b.now)), b.managerPos(), "warn",
		text+" Nothing more is sent to the agent. Add the account again in Settings > Accounts, or allow it on this machine, then send your message again."))
	return marks, nil
}

// credWords is what a person is told about a failed hand-over: the
// Credentials error, which holds no secret, without its package prefix.
func credWords(err error) string {
	if errors.Is(err, runner.ErrCredUnsupported) {
		return "the runner on this machine is too old for hub accounts"
	}
	return clipWords(err.Error(), 200)
}

func clipWords(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// CredentialRevoked tells the actor of a thread that the account its process
// proc holds was taken away (removed, or its grant on the machine): the chat
// stops and says why. The vault already refuses the process a new token.
func (m *Manager) CredentialRevoked(ctx context.Context, threadID, proc string) error {
	for attempt := 0; attempt < 3; attempt++ {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return ErrClosed
		}
		a, ok := m.actors[threadID]
		m.mu.Unlock()
		if !ok {
			return nil // nothing runs it, so no process of it holds anything
		}
		reply := make(chan error, 1)
		select {
		case a.revokes <- revokeMsg{proc: proc, reply: reply}:
		case <-a.done:
			continue
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case err := <-reply:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return fmt.Errorf("threads: %s is restarting; its process is stopped when it is back", threadID)
}
