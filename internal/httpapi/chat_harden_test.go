package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/tsnode"
)

var opsPhone = ident{ops, "nOpsPhone", "opsphone"}

// mayMint reports whether id can get a person session, which only a node
// that is enrolled and not a worker can.
func (f *chatFix) mayMint(id ident) bool {
	f.t.Helper()
	code, _, _ := f.call(id, "POST", "/api/chat/session", nil, "")
	return code == http.StatusOK
}

// fullThread tries to start a full-access thread as id with cookie, which
// needs a caller who may approve, and returns the status.
func (f *chatFix) fullThread(id ident, cookie, machine string) int {
	f.t.Helper()
	code, _, _ := f.call(id, "POST", "/api/threads", map[string]string{"machine": machine, "cwd": "/w", "agent": "claude", "permMode": "full"}, cookie)
	return code
}

// ---- 1. workers by node id ----

// Two machines share the short name "box" on two tailnets. Only the one the
// setup screen names (by its full name) runs work; the other is a person's
// device and may approve.
func TestAWorkerIsRecognisedByNodeIDNotByName(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	f.ident.set("box.tail1111.ts.net", "nOtherBox")
	otherBox := ident{root, "nOtherBox", "box"}
	phone := f.bootstrap()
	f.enrol(rootPhone, phone, otherBox.node)
	f.enrol(rootPhone, phone, rootBox.node)

	require.True(t, f.mayMint(otherBox), "a node that shares a name with a machine is not that machine")
	require.False(t, f.mayMint(rootBox), "the machine itself is a worker")

	devices := func(id ident) httpapi.DevicesView {
		code, body, _ := f.call(id, "GET", "/api/chat/devices", nil, "")
		require.Equal(t, http.StatusOK, code)
		var v httpapi.DevicesView
		require.NoError(t, json.Unmarshal(body, &v))
		return v
	}
	require.False(t, devices(otherBox).Self.Worker)
	require.True(t, devices(rootBox).Self.Worker)
}

// A device that is enrolled and approving becomes a worker the moment it is
// made a machine Papaya runs work on: the new machine is identified on the
// next check, once, and its identity is kept.
func TestAnEnrolledDeviceMadeAMachineIsAWorkerAtOnce(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	f.ident.set("laptop.tail0000.ts.net", "nLaptop")
	laptop := ident{root, "nLaptop", "laptop"}
	phone := f.bootstrap()
	f.enrol(rootPhone, phone, laptop.node)
	session := f.mint(laptop)
	require.Equal(t, http.StatusCreated, f.fullThread(laptop, session, "box"), "an approving device")

	require.NoError(t, f.settings.Update(func(s *setup.Settings) {
		s.Machines = append(s.Machines, setup.Machine{Name: "laptop", FQDN: "laptop.tail0000.ts.net", User: "dev"})
	}))
	require.Equal(t, http.StatusForbidden, f.fullThread(laptop, session, "spare"), "a worker, at once")
	require.False(t, f.mayMint(laptop))
	require.Equal(t, 1, f.ident.callsFor("laptop.tail0000.ts.net"), "identified once, then the recorded identity is used")
}

// While a configured machine cannot be identified (the tailnet does not
// answer for it, or it is offline), it might be any node: no device may
// approve, sessions minted before included, and no thread starts on it.
func TestAnUnresolvedTargetQuarantinesApprovals(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	require.Equal(t, http.StatusCreated, f.fullThread(rootPhone, phone, "box"))

	f.ident.setFail("ghost.tail0000.ts.net", true)
	require.NoError(t, f.settings.Update(func(s *setup.Settings) {
		s.Machines = append(s.Machines, setup.Machine{Name: "ghost", FQDN: "ghost.tail0000.ts.net", User: "dev"})
	}))
	require.NoError(t, f.settings.SetChatMachines([]string{"box", "bobbox", "spare", "ghost"}))
	require.Equal(t, http.StatusForbidden, f.fullThread(rootPhone, phone, "spare"), "fail closed, with the session minted before")
	require.False(t, f.mayMint(rootPhone))
	code, body, _ := f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "ghost", "cwd": "/w", "agent": "claude"}, phone)
	require.Equal(t, http.StatusConflict, code, "no work on a quarantined machine")
	require.Contains(t, string(body), "not verified")

	// The tailnet answers again; after the retry delay it is verified.
	f.ident.setFail("ghost.tail0000.ts.net", false)
	f.ident.set("ghost.tail0000.ts.net", "nGhost")
	f.clock.advance(31 * time.Second)
	require.Equal(t, http.StatusCreated, f.fullThread(rootPhone, phone, "spare"), "the machine is verified")
}

// ---- 2. team and machines are authority-bearing ----

func TestTeamAndMachinesNeedAnEnrolledDeviceOnceOneExists(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	team := map[string]any{"members": []setup.Member{
		{Login: alice, Machines: []string{"box", "spare"}},
		{Login: bob, Machines: []string{"bobbox"}},
	}}
	machines := map[string]any{"machines": []map[string]string{
		{"name": "box", "fqdn": "box.tail0000.ts.net", "user": "dev"},
		{"name": "bobbox", "fqdn": "bobbox.tail0000.ts.net", "user": "bob"},
		{"name": "spare", "fqdn": "spare.tail0000.ts.net", "user": "dev"},
	}}
	put := func(id ident, path string, body any, cookie string) (int, string) {
		code, out, _ := f.call(id, "PUT", path, body, cookie)
		return code, string(out)
	}

	// No device enrolled yet: the admin role alone decides, as before, even
	// from a machine Papaya runs work on. Each change bumps the policy.
	p := f.policy()
	for _, path := range []string{"/api/team", "/api/setup/machines"} {
		body := any(team)
		if path == "/api/setup/machines" {
			body = machines
		}
		code, out := put(rootBox, path, body, "")
		require.Equalf(t, http.StatusOK, code, "%s: %s", path, out)
		p++
		require.Equal(t, p, f.policy())
		code, _ = put(alicePhone, path, body, "")
		require.Equal(t, http.StatusForbidden, code, "a member, as always")
	}

	phone := f.bootstrap()
	p = f.policy()
	for _, path := range []string{"/api/team", "/api/setup/machines"} {
		body := any(team)
		if path == "/api/setup/machines" {
			body = machines
		}
		for _, c := range []struct {
			name   string
			id     ident
			cookie string
		}{
			{"a worker", rootBox, ""},
			{"a worker carrying the phone's cookie", rootBox, phone},
			{"the enrolled phone with no session", rootPhone, ""},
			{"an unknown node", ident{root, "nStranger", "stranger"}, phone},
		} {
			code, out := put(c.id, path, body, c.cookie)
			require.Equalf(t, http.StatusForbidden, code, "%s %s", path, c.name)
			require.Containsf(t, out, "enrolled device", "%s %s: the refusal says what to do", path, c.name)
			require.Equalf(t, p, f.policy(), "%s %s: a refused change is no policy change", path, c.name)
		}
		code, out := put(alicePhone, path, body, "")
		require.Equal(t, http.StatusForbidden, code)
		require.Equal(t, `{"error":"forbidden"}`+"\n", out, "a member gets the admin check's answer, unchanged")

		code, out = put(rootPhone, path, body, phone)
		require.Equalf(t, http.StatusOK, code, "%s from the phone with its session: %s", path, out)
		p++
		require.Equal(t, p, f.policy())
	}
	// A refused team change changed nothing.
	code, _ := put(rootBox, "/api/team", map[string]any{"members": []setup.Member{}}, "")
	require.Equal(t, http.StatusForbidden, code)
	require.Len(t, f.settings.Team(), 2)
}

// With chat switched off, the same settings (devices and all) leave the team
// and machine routes exactly as they always were.
func TestWithChatOffTeamAndMachinesAreTheAdminsAsBefore(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	f.bootstrap()
	require.NotEmpty(t, f.settings.Devices())

	auth := tsnode.NewAuth(rootBox, map[string]bool{root: true, ops: true}, nil)
	auth.SetMembers(f.settings.MemberOf)
	api := httpapi.New(nil, auth, nil, nil, httpapi.Options{Hostname: "papaya", DefaultSSHUser: "dev"})
	api.EnableSetup(httpapi.SetupDeps{Store: f.settings, PublicKey: "ssh-ed25519 AAAAtest papaya"})
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)
	req, err := http.NewRequest("PUT", srv.URL+"/api/team", strings.NewReader(`{"members":[]}`))
	require.NoError(t, err)
	req.Header.Set("Origin", srv.URL)
	resp, err := srv.Client().Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Empty(t, f.settings.Team())
}

// ---- 3. an admin sees members' threads, never another admin's ----

func TestAnAdminSeesMembersThreadsNeverAnotherAdmins(t *testing.T) {
	f := newChatFix(t, fixOpts{script: askingAgent()})
	phone := f.bootstrap()
	f.enrol(rootPhone, phone, opsPhone.node)
	opsSession := f.mint(opsPhone)

	rootThread := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	rootReq := f.dial(rootPhone, dialOpts{cookie: phone}).pendingRequest(rootThread.ID)
	aliceThread := f.createThread(alicePhone, "", map[string]string{"machine": "spare"})
	opsThread := f.createThread(opsPhone, opsSession, map[string]string{"machine": "bobbox", "sshUser": "ops"})

	_, body, _ := f.call(rootPhone, "GET", "/api/threads/"+rootThread.ID+"/history?limit=1", nil, "")
	var page httpapi.HistoryPage
	require.NoError(t, json.Unmarshal(body, &page))
	require.NotEmpty(t, page.Items)
	rootItem := page.Items[0].ID

	list := func(id ident) []string {
		code, body, _ := f.call(id, "GET", "/api/threads", nil, "")
		require.Equal(t, http.StatusOK, code)
		var l httpapi.ThreadList
		require.NoError(t, json.Unmarshal(body, &l))
		var ids []string
		for _, th := range l.Threads {
			ids = append(ids, th.ID)
		}
		return ids
	}
	require.ElementsMatch(t, []string{opsThread.ID, aliceThread.ID}, list(opsPhone), "admin A: own and the member's")
	require.ElementsMatch(t, []string{rootThread.ID, aliceThread.ID}, list(rootPhone), "admin B: own and the member's")
	require.ElementsMatch(t, []string{aliceThread.ID}, list(alicePhone), "the member: only her own")

	get := func(id ident, path string) (int, string) {
		code, body, _ := f.call(id, "GET", path, nil, "")
		return code, string(body)
	}
	missingCode, missingBody := get(opsPhone, "/api/threads/t-missing/history")
	for _, c := range []struct {
		name string
		id   ident
		path string
	}{
		{"admin A, admin B's history", opsPhone, "/api/threads/" + rootThread.ID + "/history"},
		{"admin A, admin B's item", opsPhone, "/api/items/" + url.PathEscape(rootItem)},
		{"admin B, admin A's history", rootPhone, "/api/threads/" + opsThread.ID + "/history"},
		{"the member, admin B's history", alicePhone, "/api/threads/" + rootThread.ID + "/history"},
		{"the member, admin B's item", alicePhone, "/api/items/" + url.PathEscape(rootItem)},
	} {
		code, body := get(c.id, c.path)
		require.Equalf(t, missingCode, code, "%s", c.name)
		require.Equalf(t, missingBody, body, "%s answers as missing", c.name)
	}
	code, _ := get(opsPhone, "/api/threads/"+aliceThread.ID+"/history")
	require.Equal(t, http.StatusOK, code, "admin A reads the member's history")

	// The socket, as admin A with an approving session: nothing of admin
	// B's thread is reachable, and every answer is the missing one's.
	w := f.dial(opsPhone, dialOpts{cookie: opsSession})
	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": rootThread.ID})
	hidden := w.until(func(fr frame) bool { return fr.Type == agent.FrameThreadClosed })
	require.Equal(t, "not_found", hidden.Code)
	for name, pair := range map[string][2]map[string]any{
		"send": {
			{"type": agent.CmdMessageSend, "threadId": rootThread.ID, "text": "hi"},
			{"type": agent.CmdMessageSend, "threadId": "t-missing", "text": "hi"},
		},
		"stop": {
			{"type": agent.CmdRunInterrupt, "threadId": rootThread.ID},
			{"type": agent.CmdRunInterrupt, "threadId": "t-missing"},
		},
		"answer": {
			{"type": agent.CmdRequestRespond, "requestId": rootReq.ID, "decision": agent.DecideAllow},
			{"type": agent.CmdRequestRespond, "requestId": "q-missing", "decision": agent.DecideAllow},
		},
		"rename": {
			{"type": agent.CmdThreadSet, "threadId": rootThread.ID, "title": "mine now"},
			{"type": agent.CmdThreadSet, "threadId": "t-missing", "title": "mine now"},
		},
	} {
		a, b := w.do(pair[0]), w.do(pair[1])
		require.Falsef(t, a.OK, "%s: %s", name, a.raw)
		require.Equalf(t, "not_found", a.Code, "%s: %s", name, a.raw)
		require.Equalf(t, b.Error, a.Error, "%s answers as missing", name)
	}
	require.Zero(t, countOf(f.outboxKinds(rootThread.ID), "respond"), "admin A's answer never reached admin B's agent")

	// The member's thread, on the same socket, is admin A's to follow and
	// to send to.
	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": aliceThread.ID})
	snap := w.until(func(fr frame) bool { return fr.ThreadID == aliceThread.ID })
	require.Equal(t, agent.FrameThreadSnapshot, snap.Type, "%s", snap.raw)
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": aliceThread.ID, "text": "from the admin"})
	require.True(t, ack.OK, "%s", ack.raw)

	// The member's own socket reaches nothing of either admin.
	aw := f.dial(alicePhone, dialOpts{})
	for _, id := range []string{rootThread.ID, opsThread.ID} {
		aw.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": id})
		fr := aw.until(func(fr frame) bool { return fr.ThreadID == id })
		require.Equal(t, agent.FrameThreadClosed, fr.Type)
		require.Equal(t, "not_found", fr.Code)
	}
}

// ---- 4. the machine-account claim ----

func TestAThreadNeedsTheAccountsIdentity(t *testing.T) {
	f := newChatFix(t, fixOpts{noResolver: true})
	code, body, _ := f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "box", "cwd": "/w", "agent": "claude"}, "")
	require.Equal(t, http.StatusServiceUnavailable, code)
	require.Contains(t, string(body), "cannot resolve the account on box.tail0000.ts.net yet")

	ts, err := f.mem.ListThreads(t.Context(), storeAll)
	require.NoError(t, err)
	require.Empty(t, ts, "no thread")
	// Nothing was claimed, under the name or any identity: a probe owner
	// gets each key.
	for _, machine := range []string{"box", "node:nBox"} {
		for _, acct := range []string{"dev", "uid-dev"} {
			_, claimed, err := f.mem.ClaimMachineAccount(t.Context(), machine, acct, "probe@example.com")
			require.NoError(t, err)
			require.Truef(t, claimed, "a claim on %s/%s was left behind", machine, acct)
		}
	}
}

func TestTwoNamesForOneAccountAreOneClaim(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	f.accounts.same["node:nBox/dev"] = "1000"
	f.accounts.same["node:nBox/developer"] = "1000"

	f.createThread(rootPhone, "", map[string]string{"machine": "box", "sshUser": "dev"})
	// Another owner, under the other name, and under the machine's full name.
	for _, spec := range []map[string]string{
		{"machine": "box", "sshUser": "developer"},
		{"machine": "BOX.tail0000.ts.net", "sshUser": "dev"},
	} {
		spec["cwd"], spec["agent"] = "/w", "claude"
		code, body, _ := f.call(opsPhone, "POST", "/api/threads", spec, "")
		require.Equalf(t, http.StatusConflict, code, "%v: %s", spec, body)
		require.Contains(t, string(body), "belongs to someone else; use another account", "refused with the reason")
		require.NotContains(t, string(body), root, "the holder is not named")
	}
	ts, err := f.mem.ListThreads(t.Context(), storeAll)
	require.NoError(t, err)
	require.Len(t, ts, 1, "the second owner got no thread")
	// The owner may use either name.
	f.createThread(rootPhone, "", map[string]string{"machine": "box", "sshUser": "developer"})
	// A different identity on the same machine is free for the other owner.
	f.createThread(opsPhone, "", map[string]string{"machine": "box", "sshUser": "ops"})
}

// ---- 5. subscription end reasons ----

// endable wraps the thread service so a test can end a subscription the way
// the manager does (its frames channel closes), and make the next
// subscription end at once or fail.
type endable struct {
	httpapi.ThreadService
	mu         sync.Mutex
	subs       []*endableSub
	endNext    bool
	failNext   bool
	subscribed chan int // the number of Subscribe calls so far, after each
}

type endableSub struct {
	inner httpapi.ThreadSubscription
	out   chan any
	stop  chan struct{}
	once  sync.Once
}

func (e *endable) Subscribe(ctx context.Context, c agent.Caller, id string, after *int64) (httpapi.ThreadSubscription, error) {
	e.mu.Lock()
	fail, endNow := e.failNext, e.endNext
	e.failNext, e.endNext = false, false
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		n := len(e.subs)
		e.mu.Unlock()
		e.subscribed <- n
	}()
	if fail {
		e.mu.Lock()
		e.subs = append(e.subs, nil)
		e.mu.Unlock()
		return nil, fmt.Errorf("fake: subscribe refused")
	}
	inner, err := e.ThreadService.Subscribe(ctx, c, id, after)
	if err != nil {
		return nil, err
	}
	s := &endableSub{inner: inner, out: make(chan any), stop: make(chan struct{})}
	if endNow {
		s.end()
	}
	go s.pump()
	e.mu.Lock()
	e.subs = append(e.subs, s)
	e.mu.Unlock()
	return s, nil
}

func (s *endableSub) pump() {
	defer close(s.out)
	defer s.inner.Close()
	for {
		select {
		case <-s.stop:
			return
		case f, ok := <-s.inner.Frames():
			if !ok {
				return
			}
			select {
			case s.out <- f:
			case <-s.stop:
				return
			}
		}
	}
}

func (s *endableSub) end()               { s.once.Do(func() { close(s.stop) }) }
func (s *endableSub) Frames() <-chan any { return s.out }
func (s *endableSub) Close()             { s.end() }

func (e *endable) last() *endableSub {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.subs[len(e.subs)-1]
}

func (e *endable) set(endNext, failNext bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.endNext, e.failNext = endNext, failNext
}

func TestASubscriptionTheManagerEndsIsResumedOnceThenExplained(t *testing.T) {
	var e *endable
	f := newChatFix(t, fixOpts{threads: func(s httpapi.ThreadService) httpapi.ThreadService {
		e = &endable{ThreadService: s, subscribed: make(chan int, 64)}
		return e
	}})
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box"})
	w := f.dial(rootPhone, dialOpts{})
	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": th.ID})
	require.Equal(t, agent.FrameThreadSnapshot, w.next().Type)
	synced := w.next()
	require.Equal(t, agent.FrameThreadSynced, synced.Type)
	require.Equal(t, 1, recv(t, e.subscribed))

	// The manager ends it: the hub resubscribes from the last seq, and the
	// client sees no thread.closed, only the catch-up and live events.
	e.last().end()
	require.Equal(t, 2, recv(t, e.subscribed))
	fr := w.next()
	require.Equal(t, agent.FrameThreadSynced, fr.Type, "resumed from the cursor, no snapshot: %s", fr.raw)
	require.Equal(t, synced.Seq, fr.Seq)
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "still here"})
	require.True(t, ack.OK, "%s", ack.raw)
	ev := w.until(func(fr frame) bool { return fr.Type == agent.FrameThreadEvent || fr.Type == agent.FrameThreadClosed })
	require.Equal(t, agent.FrameThreadEvent, ev.Type, "%s", ev.raw)

	// It ends again, and so does the resubscription at once: the thread is
	// there and visible, so the client is told it is behind.
	e.set(true, false)
	e.last().end()
	require.Equal(t, 3, recv(t, e.subscribed))
	closed := w.until(func(fr frame) bool { return fr.Type == agent.FrameThreadClosed })
	require.Equal(t, "behind", closed.Code, "%s", closed.raw)

	// A resubscription that fails is behind too.
	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": th.ID})
	require.Equal(t, 4, recv(t, e.subscribed))
	w.until(func(fr frame) bool { return fr.Type == agent.FrameThreadSynced })
	e.set(false, true)
	e.last().end()
	require.Equal(t, 5, recv(t, e.subscribed))
	closed = w.until(func(fr frame) bool { return fr.Type == agent.FrameThreadClosed })
	require.Equal(t, "behind", closed.Code, "%s", closed.raw)

	// The thread is deleted, then its subscription ends: not_found, and no
	// resubscription is tried.
	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": th.ID})
	require.Equal(t, 6, recv(t, e.subscribed))
	w.until(func(fr frame) bool { return fr.Type == agent.FrameThreadSynced })
	require.NoError(t, f.mem.DeleteThread(t.Context(), th.ID))
	e.last().end()
	closed = w.until(func(fr frame) bool { return fr.Type == agent.FrameThreadClosed })
	require.Equal(t, "not_found", closed.Code, "%s", closed.raw)
	w.send(map[string]any{"type": agent.CmdPing})
	w.until(func(fr frame) bool { return fr.Type == agent.FramePong })
	require.Empty(t, e.subscribed, "a gone thread is not resubscribed")
}

// ---- 6. commands run beside each other ----

// blocking wraps the thread service: a message.send whose text is "block"
// waits until released. It records when each command starts and ends.
type blocking struct {
	httpapi.ThreadService
	release chan struct{}
	started chan string // clientId of every command, as it starts

	mu        sync.Mutex
	log       []string
	running   map[string]int // thread -> commands running on it
	inFlight  int
	maxFlight int
	overlap   []string // commands that started while one of their thread ran
}

func newBlocking(s httpapi.ThreadService) *blocking {
	return &blocking{ThreadService: s, release: make(chan struct{}), started: make(chan string, 64), running: map[string]int{}}
}

func (b *blocking) Do(ctx context.Context, c agent.Caller, cmd agent.ClientCommand) agent.Ack {
	b.mu.Lock()
	if b.running[cmd.ThreadID] > 0 {
		b.overlap = append(b.overlap, cmd.ClientID)
	}
	b.running[cmd.ThreadID]++
	b.inFlight++
	b.maxFlight = max(b.maxFlight, b.inFlight)
	b.log = append(b.log, "start "+cmd.ClientID)
	b.mu.Unlock()
	b.started <- cmd.ClientID
	defer func() {
		b.mu.Lock()
		b.running[cmd.ThreadID]--
		b.inFlight--
		b.log = append(b.log, "end "+cmd.ClientID)
		b.mu.Unlock()
	}()
	if cmd.Type == agent.CmdMessageSend && cmd.Text == "block" {
		select {
		case <-b.release:
		case <-ctx.Done():
			return agent.Ack{Type: agent.FrameAck, ClientID: cmd.ClientID, Code: "busy", Error: "timed out"}
		}
		return agent.Ack{Type: agent.FrameAck, ClientID: cmd.ClientID, OK: true}
	}
	return b.ThreadService.Do(ctx, c, cmd)
}

// snapshot copies the log; assertions are never made holding b.mu, which a
// failing test would leave locked for the commands still finishing.
func (b *blocking) snapshot() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.log...)
}

func TestAStopIsNotHeldUpByABlockedSendOnAnotherThread(t *testing.T) {
	var b *blocking
	f := newChatFix(t, fixOpts{threads: func(s httpapi.ThreadService) httpapi.ThreadService { b = newBlocking(s); return b }})
	ta := f.createThread(rootPhone, "", map[string]string{"machine": "box"})
	tb := f.createThread(rootPhone, "", map[string]string{"machine": "spare"})
	w := f.dial(rootPhone, dialOpts{})

	w.send(map[string]any{"type": agent.CmdMessageSend, "clientId": "send-a", "threadId": ta.ID, "text": "block"})
	require.Equal(t, "send-a", recv(t, b.started))

	// The stop on the other thread is carried out while the send waits.
	stop := w.do(map[string]any{"type": agent.CmdRunInterrupt, "threadId": tb.ID})
	require.Equal(t, agent.FrameAck, stop.Type)
	// A subscription is not held up either.
	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": tb.ID})
	require.Equal(t, agent.FrameThreadSnapshot, w.until(func(fr frame) bool { return fr.ThreadID == tb.ID }).Type)

	close(b.release)
	ack := w.ack("send-a")
	require.True(t, ack.OK, "%s", ack.raw)
}

func TestTwoCommandsOnOneThreadKeepTheirOrder(t *testing.T) {
	var b *blocking
	f := newChatFix(t, fixOpts{threads: func(s httpapi.ThreadService) httpapi.ThreadService { b = newBlocking(s); return b }})
	ta := f.createThread(rootPhone, "", map[string]string{"machine": "box"})
	tb := f.createThread(rootPhone, "", map[string]string{"machine": "spare"})
	w := f.dial(rootPhone, dialOpts{})

	w.send(map[string]any{"type": agent.CmdMessageSend, "clientId": "first", "threadId": ta.ID, "text": "block"})
	require.Equal(t, "first", recv(t, b.started))
	w.send(map[string]any{"type": agent.CmdThreadSet, "clientId": "second", "threadId": ta.ID, "title": "renamed"})
	// A command on another thread, sent after, is answered while the first
	// still waits: by then the second has been read and had every chance
	// to start, and must not have.
	w.do(map[string]any{"type": agent.CmdRunInterrupt, "threadId": tb.ID})
	require.NotContains(t, b.snapshot(), "start second", "the second command started while the first ran")

	close(b.release)
	require.True(t, w.ack("first").OK)
	second := w.ack("second")
	require.True(t, second.OK, "%s", second.raw)
	b.mu.Lock()
	defer b.mu.Unlock()
	require.Empty(t, b.overlap)
	require.Less(t, indexOf(b.log, "end first"), indexOf(b.log, "start second"), "%v", b.log)
}

func TestAtMostEightCommandsRunAtOnceOnASocket(t *testing.T) {
	var b *blocking
	f := newChatFix(t, fixOpts{threads: func(s httpapi.ThreadService) httpapi.ThreadService { b = newBlocking(s); return b }})
	for i := range 9 {
		f.putThread(agent.Thread{ID: fmt.Sprintf("t-%02d", i), Owner: root, Machine: "box", SSHUser: "dev", Cwd: "/w",
			Agent: agent.KindClaude, PermMode: agent.ModeAuto, Status: agent.ThreadIdle})
	}
	w := f.dial(rootPhone, dialOpts{})
	for i := range 9 {
		w.send(map[string]any{"type": agent.CmdMessageSend, "clientId": fmt.Sprintf("c%d", i), "threadId": fmt.Sprintf("t-%02d", i), "text": "block"})
	}
	for range 8 {
		recv(t, b.started)
	}
	// Every frame has been read (the ping is answered after them), and the
	// ninth command waits for a slot.
	w.send(map[string]any{"type": agent.CmdPing})
	w.until(func(fr frame) bool { return fr.Type == agent.FramePong })
	b.mu.Lock()
	inFlight := b.inFlight
	b.mu.Unlock()
	require.Equal(t, 8, inFlight)

	close(b.release)
	acked := map[string]bool{}
	for len(acked) < 9 {
		fr := w.until(func(fr frame) bool { return fr.Type == agent.FrameAck })
		require.True(t, fr.OK, "%s", fr.raw)
		acked[fr.ClientID] = true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	require.Equal(t, 8, b.maxFlight)
}

// recv takes the next value from ch, failing the test if none comes within
// ten seconds, so a regression fails instead of hanging.
func recv[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal("nothing arrived")
	}
	var zero T
	return zero
}

func indexOf(xs []string, x string) int {
	for i, v := range xs {
		if v == x {
			return i
		}
	}
	return -1
}

// ---- 7. origin and cookie negatives ----

// Every state-changing chat route, and the socket, refuses a request with
// no Origin and one with a foreign Origin, and changes nothing.
func TestStateChangingChatRoutesRefuseAMissingOrForeignOrigin(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	srv := f.server(rootPhone)
	p := f.policy()

	for _, origin := range []string{"", "https://elsewhere.example"} {
		for _, r := range []struct {
			method, path, body string
		}{
			{"POST", "/api/chat/session", ""},
			{"DELETE", "/api/chat/session", ""},
			{"PUT", "/api/chat/devices/nNewPhone", `{"label":"x"}`},
			{"DELETE", "/api/chat/devices/" + rootPhone.node, ""},
			{"POST", "/api/threads", `{"machine":"box","cwd":"/w","agent":"claude"}`},
		} {
			req, err := http.NewRequest(r.method, srv.URL+r.path, strings.NewReader(r.body))
			require.NoError(t, err)
			if origin != "" {
				req.Header.Set("Origin", origin)
			}
			req.AddCookie(&http.Cookie{Name: "papaya_chat_session", Value: phone})
			resp, err := srv.Client().Do(req)
			require.NoError(t, err)
			resp.Body.Close()
			require.Equalf(t, http.StatusForbidden, resp.StatusCode, "%s %s with Origin %q", r.method, r.path, origin)
			require.Emptyf(t, resp.Header.Values("Set-Cookie"), "%s %s with Origin %q set a cookie", r.method, r.path, origin)
		}
		h := http.Header{"Cookie": {"papaya_chat_session=" + phone}}
		if origin != "" {
			h.Set("Origin", origin)
		}
		_, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws/chat", h)
		require.Errorf(t, err, "the socket with Origin %q", origin)
		require.Equal(t, http.StatusForbidden, resp.StatusCode)
	}
	require.Len(t, f.settings.Devices(), 1)
	_, ok := f.settings.Device(rootPhone.node)
	require.True(t, ok)
	require.Equal(t, p, f.policy())
	ts, err := f.mem.ListThreads(t.Context(), storeAll)
	require.NoError(t, err)
	require.Empty(t, ts)
	// The session survived all of it.
	require.Equal(t, http.StatusCreated, f.fullThread(rootPhone, phone, "box"))
}

// A valid session cookie presented from another node is refused, cannot end
// the session, reveals nothing about it, and does not extend it.
func TestASessionCookieFromAnotherNodeIsRefused(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	tablet := ident{root, "nTablet", "tablet"}
	phone := f.bootstrap()
	f.enrol(rootPhone, phone, tablet.node)

	require.Equal(t, http.StatusForbidden, f.fullThread(tablet, phone, "box"), "the phone's cookie on the tablet")
	code, body, resp := f.call(tablet, "DELETE", "/api/chat/session", nil, phone)
	require.Equal(t, http.StatusNoContent, code)
	require.Empty(t, body, "nothing about the session is told")
	require.Contains(t, strings.Join(resp.Header.Values("Set-Cookie"), " "), "Max-Age=0", "the tablet's own cookie is cleared")
	code, body, _ = f.call(tablet, "GET", "/api/chat/devices", nil, phone)
	require.Equal(t, http.StatusOK, code)
	require.NotContains(t, string(body), "expires", "the device list says nothing of sessions")

	// The phone's session is still live, ended by nothing the tablet did.
	f.clock.advance(12*time.Hour - time.Minute)
	require.Equal(t, http.StatusCreated, f.fullThread(rootPhone, phone, "box"))
	// And it was not extended by any of it: it ends when it was minted to.
	f.clock.advance(2 * time.Minute)
	require.Equal(t, http.StatusForbidden, f.fullThread(rootPhone, phone, "spare"))
}

// refusingPreparer says chat work cannot run on any machine, and records the
// connection it was asked about.
type refusingPreparer struct {
	mu    sync.Mutex
	asked []string // target/user of each connection
}

func (p *refusingPreparer) PrepareTarget(_ context.Context, conn *httpapi.TargetConn, _ string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked = append(p.asked, conn.Target+"/"+conn.User)
	return errors.New("no papaya-runner for linux/riscv64")
}

// A machine chat work cannot run on (no runner binary for its platform) is a
// clear refusal of the creation, asked on the checked connection after the
// account is resolved, and nothing is written or claimed.
func TestAMachineChatCannotRunOnRefusesTheCreation(t *testing.T) {
	prep := &refusingPreparer{}
	f := newChatFix(t, fixOpts{prepare: prep})
	before := f.db.writes.Load()
	code, body, _ := f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "box", "cwd": "/w", "agent": "claude"}, "")
	require.Equal(t, http.StatusServiceUnavailable, code)
	require.Contains(t, string(body), "chat cannot run on box.tail0000.ts.net: no papaya-runner for linux/riscv64")
	require.Equal(t, []string{"node:nBox/dev"}, prep.asked, "asked once, on the checked connection to the verified target")
	require.Equal(t, before, f.db.writes.Load(), "nothing written")

	ts, err := f.mem.ListThreads(t.Context(), storeAll)
	require.NoError(t, err)
	require.Empty(t, ts, "no thread")
	_, claimed, err := f.mem.ClaimMachineAccount(t.Context(), "node:nBox", "uid-dev", "probe@example.com")
	require.NoError(t, err)
	require.True(t, claimed, "no claim was left behind")
}
