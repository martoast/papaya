package threads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
)

// fakeCreds is a Credentials that counts its calls and answers what the test
// sets.
type fakeCreds struct {
	mu       sync.Mutex
	calls    []string // proc of every Token call
	payers   []string // "<payer>|<account>" of every Token call
	released []string
	next     []fakeAnswer // answers in order; the last one repeats
}

type fakeAnswer struct {
	token   string
	expires int64
	err     error
}

func (f *fakeCreds) Token(_ context.Context, t agent.Thread, proc string) (string, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, proc)
	f.payers = append(f.payers, t.Payer+"|"+t.Account)
	a := f.next[0]
	if len(f.next) > 1 {
		f.next = f.next[1:]
	}
	return a.token, a.expires, a.err
}

func (f *fakeCreds) Release(_ agent.Thread, proc string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.released = append(f.released, proc)
}

func (f *fakeCreds) state() (calls, released []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls), slices.Clone(f.released)
}

// hubHarness is a harness whose threads run on a hub account.
func hubHarness(t *testing.T, creds *fakeCreds, credCap bool) *harness {
	t.Helper()
	mem := newHarness(t)
	mem.m.Close()
	mem.creds = creds
	mem.r.credCap = credCap
	mem.m = mem.newManager()
	return mem
}

func (h *harness) createOnHub(script agentScript) agent.Thread {
	h.t.Helper()
	th, err := h.m.CreateThread(context.Background(), alice, ThreadSpec{Machine: "m1", SSHUser: "dev", Cwd: "/home/dev/p",
		Agent: agent.KindClaude, Account: agent.HubAccountPrefix + "acct_1"})
	if err != nil {
		h.t.Fatal(err)
	}
	h.r.setScript(th.ID, script)
	return th
}

func (h *harness) credsOf(threadID string) []fakeCred {
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	var out []fakeCred
	for _, c := range h.r.creds {
		if c.thread == threadID {
			out = append(out, c)
		}
	}
	return out
}

func (h *harness) writesOf(threadID string) int {
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	n := 0
	for _, w := range h.r.writes {
		if w.thread == threadID && !w.refused {
			n++
		}
	}
	return n
}

func hasNotice(h *harness, threadID, words string) bool {
	for _, it := range notices(h, threadID) {
		var n agent.Notice
		if json.Unmarshal(it.Payload, &n) == nil && strings.Contains(n.Text, words) {
			return true
		}
	}
	return false
}

// The credential reaches the process before anything else does, the
// handshake included, and the chat then runs as usual.
func TestHubAccountTokenGoesFirst(t *testing.T) {
	expires := testNow + time.Hour.Milliseconds()
	creds := &fakeCreds{next: []fakeAnswer{{token: "TOKEN-1", expires: expires}}}
	h := hubHarness(t, creds, true)
	th := h.createOnHub(echoAgent())
	h.send(th.ID, "hello")
	waitFor(t, "the run to complete", func() bool { return lastRun(h, th.ID).Status == agent.RunCompleted })

	cs := h.credsOf(th.ID)
	if len(cs) != 1 || cs[0].token != "TOKEN-1" || cs[0].expires != expires {
		t.Fatalf("credentials handed over: %+v", cs)
	}
	if cs[0].writes != 0 {
		t.Fatalf("%d lines reached the process before its credential", cs[0].writes)
	}
	if h.writesOf(th.ID) == 0 {
		t.Fatal("nothing was written after the credential")
	}
	// The refresh is armed for five minutes before the expiry.
	if n := h.timers.armed(time.Hour - credRefreshMargin); n != 1 {
		t.Fatalf("%d refresh timers armed", n)
	}
}

// The refresh hands a new token to the same process.
func TestHubAccountRefresh(t *testing.T) {
	creds := &fakeCreds{next: []fakeAnswer{
		{token: "TOKEN-1", expires: testNow + time.Hour.Milliseconds()},
		{token: "TOKEN-2", expires: testNow + 2*time.Hour.Milliseconds()},
	}}
	h := hubHarness(t, creds, true)
	th := h.createOnHub(echoAgent())
	h.send(th.ID, "hello")
	waitFor(t, "the run to complete", func() bool { return lastRun(h, th.ID).Status == agent.RunCompleted })
	if h.timers.fire(time.Hour-credRefreshMargin) != 1 {
		t.Fatal("no refresh timer to fire")
	}
	waitFor(t, "the refreshed token", func() bool { return len(h.credsOf(th.ID)) == 2 })
	cs := h.credsOf(th.ID)
	if cs[1].token != "TOKEN-2" || cs[1].proc != cs[0].proc {
		t.Fatalf("refresh: %+v", cs)
	}
}

// A runner without the credential channel: nothing is written, the work
// fails and says why, and the process is stopped.
func TestHubAccountOldRunner(t *testing.T) {
	creds := &fakeCreds{next: []fakeAnswer{{token: "TOKEN-1", expires: testNow + time.Hour.Milliseconds()}}}
	h := hubHarness(t, creds, false)
	th := h.createOnHub(echoAgent())
	h.send(th.ID, "hello")
	waitFor(t, "the run to fail", func() bool { return lastRun(h, th.ID).Status == agent.RunFailed })
	if n := h.writesOf(th.ID); n != 0 {
		t.Fatalf("%d lines reached a process with no credential", n)
	}
	if calls, _ := creds.state(); len(calls) != 0 {
		t.Fatalf("a token was asked for although the runner cannot take it: %v", calls)
	}
	if !hasNotice(h, th.ID, "too old for hub accounts") {
		t.Fatalf("no notice saying why; items: %+v", h.items(th.ID))
	}
	waitFor(t, "the process stopped", func() bool { return len(h.r.stopsOf()) > 0 })
}

// An account that cannot be used any more: the same, and nothing falls back.
func TestHubAccountGone(t *testing.T) {
	creds := &fakeCreds{next: []fakeAnswer{{err: fmt.Errorf("%w: the account needs a new sign-in", ErrCredentialFinal)}}}
	h := hubHarness(t, creds, true)
	th := h.createOnHub(echoAgent())
	h.send(th.ID, "hello")
	h.send(th.ID, "queued behind it")
	waitFor(t, "both runs to fail", func() bool {
		rs := h.runs(th.ID)
		return len(rs) == 2 && rs[0].Status == agent.RunFailed && rs[1].Status == agent.RunFailed
	})
	if n := h.writesOf(th.ID); n != 0 {
		t.Fatalf("%d lines reached a process with no credential", n)
	}
	if len(h.credsOf(th.ID)) != 0 {
		t.Fatal("a credential was handed over")
	}
	if !hasNotice(h, th.ID, "needs a new sign-in") || !hasNotice(h, th.ID, "Settings > Accounts") {
		t.Fatalf("no notice saying why and what to do; items: %+v", h.items(th.ID))
	}
	if th := h.thread(th.ID); th.Status != agent.ThreadFailed || !strings.Contains(th.LastError, msgCredentialGone) {
		t.Fatalf("thread: %s %q", th.Status, th.LastError)
	}
	waitFor(t, "the process stopped", func() bool { return len(h.r.stopsOf()) > 0 })
}

// A failure that may pass is tried again; nothing is written meanwhile.
func TestHubAccountTriesAgain(t *testing.T) {
	creds := &fakeCreds{next: []fakeAnswer{
		{err: errors.New("no connection to ChatGPT sign-in")},
		{token: "TOKEN-1", expires: testNow + time.Hour.Milliseconds()},
	}}
	h := hubHarness(t, creds, true)
	th := h.createOnHub(echoAgent())
	h.send(th.ID, "hello")
	waitFor(t, "a retry armed", func() bool { return h.timers.armed(credRetryWait) == 1 })
	if n := h.writesOf(th.ID); n != 0 {
		t.Fatalf("%d lines written before any credential", n)
	}
	h.timers.fire(credRetryWait)
	waitFor(t, "the run to complete", func() bool { return lastRun(h, th.ID).Status == agent.RunCompleted })
	if cs := h.credsOf(th.ID); len(cs) != 1 || cs[0].writes != 0 {
		t.Fatalf("credentials: %+v", cs)
	}
}

// The first hand-over failing every time ends the work after a few tries.
func TestHubAccountGivesUp(t *testing.T) {
	creds := &fakeCreds{next: []fakeAnswer{{err: errors.New("no connection to ChatGPT sign-in")}}}
	h := hubHarness(t, creds, true)
	th := h.createOnHub(echoAgent())
	h.send(th.ID, "hello")
	for i := 1; i < credFirstTries; i++ {
		waitFor(t, "a retry armed", func() bool { return h.timers.armed(credRetryWait) == 1 })
		h.timers.fire(credRetryWait)
	}
	waitFor(t, "the run to fail", func() bool { return lastRun(h, th.ID).Status == agent.RunFailed })
	if calls, _ := creds.state(); len(calls) != credFirstTries {
		t.Fatalf("%d tries", len(calls))
	}
	if n := h.writesOf(th.ID); n != 0 {
		t.Fatalf("%d lines written", n)
	}
}

// The owner taking the account away while a process holds it stops the chat;
// the process's credential is cleared and released.
func TestHubAccountRevoked(t *testing.T) {
	creds := &fakeCreds{next: []fakeAnswer{{token: "TOKEN-1", expires: testNow + time.Hour.Milliseconds()}}}
	h := hubHarness(t, creds, true)
	th := h.createOnHub(echoAgent())
	h.send(th.ID, "hello")
	waitFor(t, "the run to complete", func() bool { return lastRun(h, th.ID).Status == agent.RunCompleted })
	proc := h.credsOf(th.ID)[0].proc

	// A process that is not the running one: nothing happens.
	if err := h.m.CredentialRevoked(context.Background(), th.ID, "another"); err != nil {
		t.Fatal(err)
	}
	if err := h.m.CredentialRevoked(context.Background(), th.ID, proc); err != nil {
		t.Fatal(err)
	}
	// The token is cleared first, best effort: the clear runs on the link's
	// context, which the stop can end before it is sent (then the runner
	// drops the token at the process's end). What must happen is the stop,
	// and a clear, when sent, is for that process.
	waitFor(t, "the process stopped", func() bool { return slices.Contains(h.r.stopsOf(), proc) })
	for _, c := range h.credsOf(th.ID)[1:] {
		if c.token != "" || c.proc != proc {
			t.Fatalf("credentials after the revocation: %+v", h.credsOf(th.ID))
		}
	}
	if !hasNotice(h, th.ID, "no longer allowed") {
		t.Fatalf("no notice; items: %+v", h.items(th.ID))
	}
	waitFor(t, "the credential released", func() bool { _, rel := creds.state(); return slices.Contains(rel, proc) })
}

// A thread on the machine's own sign-in is untouched.
func TestOwnSignInNeedsNoCredential(t *testing.T) {
	creds := &fakeCreds{next: []fakeAnswer{{token: "TOKEN-1"}}}
	h := hubHarness(t, creds, true)
	th := h.create(echoAgent())
	h.send(th.ID, "hello")
	waitFor(t, "the run to complete", func() bool { return lastRun(h, th.ID).Status == agent.RunCompleted })
	if calls, _ := creds.state(); len(calls) != 0 || len(h.credsOf(th.ID)) != 0 {
		t.Fatalf("a credential was handed to a thread on its own sign-in: %v", calls)
	}
}
