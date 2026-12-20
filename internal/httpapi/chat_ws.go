package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/hub"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
)

// The chat socket, GET /ws/chat (docs/chat/02-protocols.md section 2.3).
//
// One socket per browser tab carries the sidebar and every thread the page
// shows. Frames are written only by the hub's socket writer (hub.Socket).
// The agent.Caller is built again for every incoming frame, and again when a
// queued command starts, so a role change, a device removed, a session that
// expired or a new policy version applies to the very next command on a
// socket that is already open. Thread subscriptions are checked against the
// policy again when it changes, on the next frame in either direction.
//
// Subscription frames (shell.subscribe, thread.subscribe and unsubscribe,
// ping) are handled by the read loop itself. State-changing commands run
// beside it, at most maxCommandsInFlight at once per socket, so a command the
// manager holds (a send waiting on a commit) never delays a stop or a
// subscription; two commands for the same thread from one socket still run
// one after the other, in the order they arrived.
//
// The first frame of every connection is a HelloFrame (chat_caps.go): what
// the hub supports, and whether this caller may answer approvals here. That
// last part is recomputed with every caller rebuild and on a slow ticker, so
// an idle socket also learns that its session expired; a new hello is sent
// whenever it changes.
//
// command.status is answered by the read loop with a CommandStatusFrame,
// from the store's receipt of the command it names. It neither waits for nor orders itself after a
// command still running on this socket: a browser asks it about a command
// whose ack it never received (typically after a reconnect).
//
// thread.closed carries one of three codes (agent.ClosedFrame):
//   - not_found: the thread does not exist for this caller (missing, or one
//     they may not see; the two are indistinguishable);
//   - forbidden: a policy change took the thread away, or the subscription
//     was refused because the socket already follows maxThreadSubs threads
//     (the error then says so; subscribe has no clientId to answer with an
//     ack);
//   - behind: the subscription ended on the manager's side and could not be
//     resumed here; the client resubscribes with its last seq.

// subsLimitError is the error of a subscription refused for the limit.
var subsLimitError = fmt.Sprintf("too many subscriptions on this connection (%d)", maxThreadSubs)

// chatSocket is one open /ws/chat.
type chatSocket struct {
	s     *Server
	c     *Chat
	sock  *hub.Socket
	req   *http.Request // the upgrade request: identity for the host list
	facts connFacts
	token []byte // the person-session token the socket was opened with

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup // forwarders and the sidebar poller

	mu   sync.Mutex
	subs map[string]*chatSub
	// focus is the chat this socket last opened (a focusMark): what the
	// person has on screen, for a voice call (chat_voice_jarvis.go).
	focus atomic.Value
	shell *shellWatch

	// What the subscriptions were last checked under (read loop only).
	checkedGen    int64
	checkedPolicy int64

	// Commands: a lane per thread keeps one thread's commands in order;
	// slots bounds those running at once.
	cmdMu  sync.Mutex
	lanes  map[string]*cmdLane
	queued int // commands waiting in a lane or running
	slots  chan struct{}

	// The approval part of the hello frame (approval and approveHere). Every
	// caller rebuild takes a number before it starts; only a result newer
	// than the last one applied may change what was sent, so a slow rebuild
	// cannot overwrite a newer answer.
	rebuilds   atomic.Int64
	helloMu    sync.Mutex
	helloSent  bool
	helloApply int64  // number of the rebuild last applied
	approval   string // what the last hello said (agent.Approval*)
	// helloLogin and helloRole: the caller's login and device role the last
	// hello said.
	helloLogin, helloRole string

	// What the writer's dequeue checks found (chat_guard.go): under policy
	// generation authGen, the threads (and "" for the principal) that
	// passed a full check.
	authMu  sync.Mutex
	authGen int64
	authOK  map[string]bool
	// shellResync asks the sidebar poller for a fresh snapshot: the writer
	// dropped a sidebar frame authorised under an older policy.
	shellResync atomic.Bool
	// removed are threads deleted since the sidebar poller last looked
	// (Chat.threadRemoved).
	removedMu sync.Mutex
	removed   []string
	// nudge asks watchApproval for a rebuild now (Chat.nudgeNode).
	nudge chan struct{}
	// shellWake asks pollShell to run pollOnce immediately after a policy
	// change, thread removal, or resync request.
	shellWake chan struct{}
}

// cmdLane is the commands of one thread waiting on one socket, in arrival
// order. One goroutine runs a lane while it has commands.
type cmdLane struct {
	queue []agent.ClientCommand
}

// chatSub is one thread subscription of a socket.
type chatSub struct {
	threadID string
	stop     chan struct{} // closed when the socket ends the subscription itself
	stopOnce sync.Once
	done     chan struct{} // closed when its forwarder has returned

	// mu orders the subscription's last frame: a forwarded frame and the
	// thread.closed that ends it are never sent out of order.
	mu    sync.Mutex
	sub   ThreadSubscription // replaced when the forwarder resubscribes
	ended bool
	gen   int64 // policy generation the forwarder last checked under

	// lastSeq is the seq of the last frame forwarded (forwarder only): the
	// cursor of an internal resubscription.
	lastSeq int64
}

// current returns the subscription now behind cs.
func (cs *chatSub) current() ThreadSubscription {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return cs.sub
}

type shellWatch struct {
	stop      chan struct{}
	done      chan struct{}
	storeWake <-chan struct{}
	stopWatch func()
}

func (s *Server) serveChatWS(w http.ResponseWriter, r *http.Request) {
	f, ok := factsOf(r)
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	// The chat socket carries approvals: a browser page of this origin only
	// (12 T1), never a program that leaves Origin out.
	if !s.browserOrigin(r) {
		writeError(w, http.StatusForbidden, "this needs the Papaya page")
		return
	}
	if _, err := s.scopeFor(f); err != nil {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	c := s.chat
	if !c.socketStarted() {
		writeError(w, http.StatusServiceUnavailable, "chat is shutting down")
		return
	}
	defer c.sockets.Done()
	sock, err := hub.UpgradeSocket(s.up, w, r, hub.SocketOptions{QueueFrames: c.opts.SocketQueueFrames, QueueBytes: c.opts.SocketQueueBytes,
		HandoffWriteTimeout: c.opts.SocketWriteTimeout, BeforeWrite: c.beforeWrite, BeforeHandoff: c.beforeHandoff})
	if err != nil {
		return
	}
	ctx, cancel := context.WithCancel(c.ctx)
	k := &chatSocket{s: s, c: c, sock: sock, req: r, facts: f, token: sessionToken(r), ctx: ctx, cancel: cancel,
		subs: map[string]*chatSub{}, lanes: map[string]*cmdLane{}, slots: make(chan struct{}, maxCommandsInFlight),
		nudge: make(chan struct{}, 1), shellWake: make(chan struct{}, 1)}
	c.track(k, true)
	defer c.track(k, false)
	k.run()
}

// run sends the hello frame, reads commands until the socket ends, then ends
// everything of it and waits for all of its goroutines.
func (k *chatSocket) run() {
	// The hello goes out before any goroutine that could send is started,
	// so it is the first frame of the connection.
	if !k.hello() {
		k.sock.Close()
		k.cancel()
		k.sock.Wait()
		return
	}
	k.wg.Add(1)
	go k.watchApproval()
	k.wg.Add(1)
	go func() {
		defer k.wg.Done()
		select {
		case <-k.ctx.Done():
			k.sock.Close() // chat is closing
		case <-k.sock.Done():
			k.cancel() // a command waiting on the manager gives up
		}
	}()
	for raw := range k.sock.Incoming() {
		if !k.handle(raw) {
			break
		}
	}
	k.sock.Close()
	k.cancel()
	k.endAll()
	k.wg.Wait()
	k.sock.Wait()
}

// caller builds the agent.Caller of this connection now, and brings the
// hello frame's approval state up to date with it. Every caller rebuild of
// the socket goes through here, and so through Server.authoriseGated (never
// a machine dial, hotfix 0.4.1): the caller
// and the approval state are one authority, captured under the gate's read
// side.
func (k *chatSocket) caller() (agent.Caller, scope, error) {
	n := k.rebuilds.Add(1)
	a, err := k.s.authoriseGated(k.ctx, k.facts, k.token)
	if err != nil {
		// Unknown is not a change: the command that needed the caller is
		// refused, and the next rebuild decides.
		return a.caller, a.sc, err
	}
	k.helloMu.Lock()
	defer k.helloMu.Unlock()
	if n <= k.helloApply {
		return a.caller, a.sc, nil // a newer rebuild already decided
	}
	k.helloApply = n
	if k.helloSent && a.approval == k.approval && a.caller.Login == k.helloLogin && a.caller.NodeRole == k.helloRole {
		return a.caller, a.sc, nil
	}
	k.helloLocked(a.approval, a.caller)
	return a.caller, a.sc, nil
}

// hello sends the connection's first hello frame. When the caller cannot be
// built now, approval is "paused" (approveHere false) until a later rebuild
// says otherwise. It returns false when the socket must end.
func (k *chatSocket) hello() bool {
	_, _, err := k.caller()
	if errors.Is(err, errNoLongerMember) {
		return false
	}
	k.helloMu.Lock()
	defer k.helloMu.Unlock()
	if k.helloSent {
		return true // k.caller sent it; a failed send has closed the socket
	}
	return k.helloLocked(agent.ApprovalPaused, agent.Caller{})
}

// helloLocked records the approval state and the caller's login and device
// role, and sends the hello frame that says them. caller is the one already
// built for this hello (the zero Caller when none could be): nothing more is
// looked up. The caller holds helloMu, which keeps hello frames in the order
// decided.
func (k *chatSocket) helloLocked(approval string, caller agent.Caller) bool {
	k.helloSent, k.approval = true, approval
	k.helloLogin, k.helloRole = caller.Login, caller.NodeRole
	caps := chatCapabilities(approval, k.c.linkedTerminal, k.c.deleteThread, k.c.attachmentsOn())
	caps.Login, caps.NodeRole = caller.Login, caller.NodeRole
	caps.Providers = k.c.providersJSON(k.facts.login)
	if !k.facts.member {
		caps.Usage = k.c.usageJSON()
	}
	return k.send(HelloFrame{Type: frameHello, Capabilities: caps})
}

// watchApproval rebuilds the caller on a slow ticker, and at once when its
// device is enrolled or removed (nudge), so a socket that sends nothing still
// learns that its session expired, or that its device was
// enrolled, removed or made a machine, and gets a new hello frame.
func (k *chatSocket) watchApproval() {
	defer k.wg.Done()
	t := k.c.opts.NewCapsTicker(capsCheckEvery)
	defer t.Stop()
	for {
		select {
		case <-k.ctx.Done():
			return
		case <-t.C():
		case <-k.nudge:
		}
		if _, _, err := k.caller(); errors.Is(err, errNoLongerMember) {
			k.sock.Close()
			return
		}
	}
}

func (k *chatSocket) send(v any) bool {
	if k.sock.Send(v) {
		return true
	}
	// Too slow, or gone: everything of this socket ends (run cleans up).
	k.sock.Close()
	return false
}

// handle carries out one frame. It returns false when the socket must end.
func (k *chatSocket) handle(raw []byte) bool {
	cmd, err := agent.DecodeCommand(raw)
	if err != nil {
		return k.send(agent.Ack{Type: agent.FrameAck, ClientID: looseClientID(raw), Code: threads.CodeInvalid, Error: err.Error()})
	}
	// Read before the caller is built: a frame this produces is checked
	// again at the writer if the policy moved since.
	gen := k.c.gen.Load()
	caller, sc, err := k.caller()
	if errors.Is(err, errNoLongerMember) {
		return false
	}
	if err != nil {
		if cmd.Type == agent.CmdCommandStatus {
			return k.send(agent.CommandStatusFrame{Type: agent.FrameCommandStatus, ClientID: cmd.ClientID, State: agent.StatusError, Error: "could not check who is calling; ask again"})
		}
		return k.send(agent.Ack{Type: agent.FrameAck, ClientID: cmd.ClientID, Code: threads.CodeBusy, Error: "could not check who is calling; retry"})
	}
	k.recheck(caller.Policy)

	switch cmd.Type {
	case agent.CmdPing:
		return k.send(struct {
			Type string `json:"type"`
		}{agent.FramePong})
	case agent.CmdShellSubscribe:
		return k.startShell(sc, gen)
	case agent.CmdThreadSubscribe:
		return k.subscribe(caller, sc, cmd)
	case agent.CmdThreadUnsubscribe:
		k.unsubscribe(cmd.ThreadID)
		return true
	case agent.CmdOutputSubscribe, agent.CmdOutputUnsubscribe:
		return k.send(agent.Ack{Type: agent.FrameAck, ClientID: cmd.ClientID, Code: threads.CodeInvalid, Error: "live output is not available yet"})
	case agent.CmdCommandStatus:
		// The receipt is this caller's own; it is still re-checked that the
		// caller is on the team when it is written.
		return k.sendProtected(k.commandStatus(caller, cmd.ClientID), "", nil, gen)
	}
	if nack := unavailable(cmd, k.c.attachmentsOn()); nack != nil {
		return k.send(*nack)
	}
	return k.enqueue(sc, cmd)
}

// enqueue places a state-changing command in its thread's lane, starting the
// lane if it was idle. The read loop never waits for a command: it resolves
// the thread (a missing or hidden one is answered at once) and goes on.
func (k *chatSocket) enqueue(sc scope, cmd agent.ClientCommand) bool {
	threadID, nack := k.resolve(sc, cmd)
	if nack != nil {
		return k.send(*nack)
	}
	k.cmdMu.Lock()
	if k.queued >= maxCommandsQueued {
		k.cmdMu.Unlock()
		return k.send(agent.Ack{Type: agent.FrameAck, ClientID: cmd.ClientID, Code: threads.CodeBusy,
			Error: "too many commands waiting on this connection; retry"})
	}
	k.queued++
	if ln := k.lanes[threadID]; ln != nil {
		ln.queue = append(ln.queue, cmd)
		k.cmdMu.Unlock()
		return true
	}
	ln := &cmdLane{queue: []agent.ClientCommand{cmd}}
	k.lanes[threadID] = ln
	k.cmdMu.Unlock()
	k.wg.Add(1)
	go k.runLane(threadID, ln)
	return true
}

// runLane runs one thread's commands in order, each in a slot, until the
// lane is empty. Once the socket is ending, what is left is dropped: there
// is nobody to answer.
func (k *chatSocket) runLane(threadID string, ln *cmdLane) {
	defer k.wg.Done()
	for {
		k.cmdMu.Lock()
		if len(ln.queue) == 0 {
			delete(k.lanes, threadID)
			k.cmdMu.Unlock()
			return
		}
		cmd := ln.queue[0]
		ln.queue = ln.queue[1:]
		k.cmdMu.Unlock()

		select {
		case k.slots <- struct{}{}:
			k.runCommand(threadID, cmd)
			<-k.slots
		case <-k.ctx.Done():
		}
		k.cmdMu.Lock()
		k.queued--
		k.cmdMu.Unlock()
	}
}

// runCommand carries out one command with a caller built when it starts, so
// a revocation while it waited applies to it. An ack that carries thread
// data is a protected frame of threadID.
func (k *chatSocket) runCommand(threadID string, cmd agent.ClientCommand) {
	if k.ctx.Err() != nil {
		return
	}
	gen := k.c.gen.Load()
	caller, sc, err := k.caller()
	if errors.Is(err, errNoLongerMember) {
		k.sock.Close()
		return
	}
	if err != nil {
		k.send(agent.Ack{Type: agent.FrameAck, ClientID: cmd.ClientID, Code: threads.CodeBusy, Error: "could not check who is calling; retry"})
		return
	}
	ack := k.do(caller, sc, cmd)
	if ack.RunID == "" && ack.ItemID == "" && ack.By == "" {
		k.send(ack)
		return
	}
	k.sendProtected(ack, threadID, nil, gen)
}

// commandStatus answers command.status with an agent.CommandStatusFrame,
// never an Ack (an Ack with a client id is always the outcome of the command
// itself): state found with the ack of the caller's command clientID exactly
// as the thread manager stored it with its receipt (12 R1); none when there
// is no receipt for this caller and id; error when the lookup itself failed.
// The receipt is looked up under the caller's own login only, so another
// person's command answers exactly as one never sent. It reads one receipt
// and writes nothing, a receipt for itself included.
//
// Only what the manager decided has a receipt. A command refused before it
// reached the manager (a missing or hidden thread, an unavailable feature, a
// busy socket) or answered "busy" left none and answers none; so does a
// receipt older than the store keeps, and a command refused without a
// receipt so that its retry is decided afresh (a policy change, an expired
// confirmation).
func (k *chatSocket) commandStatus(caller agent.Caller, clientID string) agent.CommandStatusFrame {
	out := agent.CommandStatusFrame{Type: agent.FrameCommandStatus, ClientID: clientID, State: agent.StatusNone}
	if caller.Login == "" {
		return out
	}
	ctx, cancel := context.WithTimeout(k.ctx, commandTimeout)
	defer cancel()
	r, found, err := k.c.opts.Store.GetReceipt(ctx, caller.Login, clientID)
	switch {
	case err != nil:
		out.State, out.Error = agent.StatusError, "could not read the command's record; ask again"
		return out
	case !found:
		return out
	}
	// The manager stores the whole ack it returned, as JSON
	// (threads.receiptOf), so decoding it gives that ack back field for field.
	var first agent.Ack
	if err := json.Unmarshal(r.ResultJSON, &first); err != nil || first.ClientID != clientID {
		out.State, out.Error = agent.StatusError, "the command's record is unreadable"
		return out
	}
	first.Type = agent.FrameAck
	out.State, out.Ack = agent.StatusFound, &first
	return out
}

// looseClientID reads clientId from a frame that failed strict decoding, so
// the refusal can name the command it answers.
func looseClientID(raw []byte) string {
	var probe struct {
		ClientID string `json:"clientId"`
	}
	if json.Unmarshal(raw, &probe) != nil || len(probe.ClientID) > 200 {
		return ""
	}
	return probe.ClientID
}

// resolve finds the thread a command acts on, from every id it carries (a
// request, a run, an item and the thread itself must all agree), and checks
// the caller may see it (12 T2, and the visibility rule of seesOwned). A
// non-nil Ack is the refusal; a hidden thread answers exactly as a missing
// one, named after the id the command gave.
func (k *chatSocket) resolve(sc scope, cmd agent.ClientCommand) (string, *agent.Ack) {
	nack := func(code, msg string) (string, *agent.Ack) {
		return "", &agent.Ack{Type: agent.FrameAck, ClientID: cmd.ClientID, Code: code, Error: msg}
	}
	st := k.c.opts.Store
	threadID := cmd.ThreadID
	missing := "no such thread"
	if cmd.Type == agent.CmdRequestRespond {
		missing = "no such request"
		req, err := st.GetRequest(k.ctx, cmd.RequestID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return nack(threads.CodeNotFound, missing)
		case err != nil:
			return nack(threads.CodeBusy, "could not read the request; retry")
		case threadID != "" && req.ThreadID != threadID:
			return nack(threads.CodeNotFound, missing)
		}
		threadID = req.ThreadID
	}
	if cmd.RunID != "" {
		missing = "no such run"
		run, err := st.GetRun(k.ctx, cmd.RunID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return nack(threads.CodeNotFound, missing)
		case err != nil:
			return nack(threads.CodeBusy, "could not read the run; retry")
		case threadID != "" && run.ThreadID != threadID:
			return nack(threads.CodeNotFound, missing)
		}
		threadID = run.ThreadID
	}
	if cmd.ItemID != "" {
		missing = "no such item"
		it, err := st.GetItem(k.ctx, cmd.ItemID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return nack(threads.CodeNotFound, missing)
		case err != nil:
			return nack(threads.CodeBusy, "could not read the item; retry")
		case threadID != "" && it.ThreadID != threadID:
			return nack(threads.CodeNotFound, missing)
		}
		threadID = it.ThreadID
	}
	_, found, err := k.s.visibleThread(k.ctx, sc, threadID)
	if err != nil {
		return nack(threads.CodeBusy, "could not read the thread; retry")
	}
	if !found {
		return nack(threads.CodeNotFound, missing)
	}
	return threadID, nil
}

// do resolves the command's ids again with the caller's current scope, then
// hands it to the manager.
func (k *chatSocket) do(caller agent.Caller, sc scope, cmd agent.ClientCommand) agent.Ack {
	threadID, nack := k.resolve(sc, cmd)
	if nack != nil {
		return *nack
	}
	if cmd.Type == agent.CmdThreadSet && cmd.Effort != nil && k.c.opts.Providers != nil {
		if t, err := k.c.opts.Store.GetThread(k.ctx, threadID); err == nil {
			if msg := k.c.validateEffort(t, cmd); msg != "" {
				return agent.Ack{Type: agent.FrameAck, ClientID: cmd.ClientID, Code: threads.CodeInvalid, Error: msg}
			}
		}
	}
	ctx, cancel := context.WithTimeout(k.ctx, commandTimeout)
	defer cancel()
	return k.c.opts.Threads.Do(ctx, caller, cmd)
}

// ---- thread subscriptions ----

func (k *chatSocket) closed(threadID, code, msg string) bool {
	return k.send(agent.ClosedFrame{Type: agent.FrameThreadClosed, ThreadID: threadID, Code: code, Error: msg})
}

func (k *chatSocket) subscribe(caller agent.Caller, sc scope, cmd agent.ClientCommand) bool {
	if _, found, err := k.s.visibleThread(k.ctx, sc, cmd.ThreadID); err != nil || !found {
		return k.closed(cmd.ThreadID, threads.CodeNotFound, "")
	}
	k.focus.Store(focusMark{threadID: cmd.ThreadID, at: time.Now().UnixNano()})
	// A second subscribe to the same thread starts it over: the old one ends
	// first, so its last frame comes before the new snapshot.
	k.unsubscribe(cmd.ThreadID)
	k.mu.Lock()
	n := len(k.subs)
	k.mu.Unlock()
	if n >= maxThreadSubs {
		return k.closed(cmd.ThreadID, closedForbidden, subsLimitError)
	}
	ctx, cancel := context.WithTimeout(k.ctx, commandTimeout)
	defer cancel()
	sub, err := k.c.opts.Threads.Subscribe(ctx, caller, cmd.ThreadID, cmd.AfterSeq)
	if err != nil {
		msg := ""
		if !errors.Is(err, threads.ErrNotFound) {
			msg = "the thread could not be followed now; retry"
		}
		return k.closed(cmd.ThreadID, threads.CodeNotFound, msg)
	}
	cs := &chatSub{threadID: cmd.ThreadID, sub: sub, stop: make(chan struct{}), done: make(chan struct{}), gen: k.c.gen.Load()}
	if cmd.AfterSeq != nil {
		cs.lastSeq = *cmd.AfterSeq
	}
	k.mu.Lock()
	k.subs[cmd.ThreadID] = cs
	k.mu.Unlock()
	k.wg.Add(1)
	go k.forward(cs)
	return true
}

// The codes of thread.closed (agent.ClosedFrame).
const (
	closedNotFound  = threads.CodeNotFound // "not_found"
	closedForbidden = "forbidden"
	closedBehind    = "behind"
)

// forward moves one subscription's frames to the socket.
//
// threads.Subscription does not say why it ended: the subscriber fell
// behind, or the thread's actor stopped (it is restarted on demand). Either
// way a resubscription from the last seq forwarded resumes it, so the
// forwarder does that once, out of the client's sight. If the thread is gone
// or no longer visible the client is told not_found; if the resubscription
// fails or ends again before it reached live frames, behind, and the client
// resubscribes with its cursor.
func (k *chatSocket) forward(cs *chatSub) {
	defer k.wg.Done()
	defer close(cs.done)
	retried, live := false, false
	frames := cs.current().Frames()
	for {
		select {
		case <-cs.stop:
			return
		case f, ok := <-frames:
			if !ok {
				select {
				case <-cs.stop:
					return
				default:
				}
				if !k.stillVisible(cs.threadID) {
					k.end(cs, closedNotFound)
					return
				}
				if !retried {
					retried, live = true, false
					if sub := k.resubscribe(cs); sub != nil {
						frames = sub.Frames()
						continue
					}
				}
				code := closedBehind
				if !k.stillVisible(cs.threadID) {
					code = closedNotFound
				}
				k.end(cs, code)
				return
			}
			seq, isLive := frameSeq(f)
			if !k.forwardOne(cs, f) {
				return
			}
			if seq > 0 {
				cs.lastSeq = seq
			}
			// A resubscription counts as done once it has delivered a live
			// frame after its catch-up; a later end may be retried again.
			switch {
			case isSynced(f):
				live = true
			case isLive && live:
				retried = false
			}
		}
	}
}

// resubscribe replaces cs's ended subscription with a new one from the last
// seq forwarded, with a caller built now. It returns nil when that fails or
// the subscription was ended meanwhile.
func (k *chatSocket) resubscribe(cs *chatSub) ThreadSubscription {
	caller, _, err := k.caller()
	if err != nil {
		return nil
	}
	var after *int64
	if cs.lastSeq > 0 {
		v := cs.lastSeq
		after = &v
	}
	ctx, cancel := context.WithTimeout(k.ctx, commandTimeout)
	defer cancel()
	sub, err := k.c.opts.Threads.Subscribe(ctx, caller, cs.threadID, after)
	if err != nil {
		return nil
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.ended {
		sub.Close()
		return nil
	}
	cs.sub = sub
	return sub
}

// frameSeq returns the seq a subscription frame carries, and whether it is a
// live event (rather than catch-up or a stream fragment).
func frameSeq(f any) (seq int64, event bool) {
	switch v := f.(type) {
	case agent.EventFrame:
		return v.Seq, true
	case agent.SnapshotFrame:
		return v.Seq, false
	case threads.SyncedFrame:
		return v.Seq, false
	case agent.SyncedFrame:
		return v.Seq, false
	}
	return 0, false
}

func isSynced(f any) bool {
	switch f.(type) {
	case threads.SyncedFrame, agent.SyncedFrame:
		return true
	}
	return false
}

// forwardOne queues one frame of a subscription. Under the gate's read side
// it first re-checks visibility if the policy changed since the last check,
// so no frame is queued for someone a revocation has cut off (12 T7).
func (k *chatSocket) forwardOne(cs *chatSub, f any) bool {
	k.c.gate.RLock()
	defer k.c.gate.RUnlock()
	if g := k.c.gen.Load(); g != cs.gen {
		if !k.stillVisible(cs.threadID) {
			k.end(cs, closedForbidden)
			return false
		}
		cs.gen = g
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.ended {
		return false
	}
	return k.sendProtected(f, cs.threadID, cs, cs.gen)
}

// end finishes a subscription. With a code, the browser is told why with
// thread.closed; without one (an unsubscribe, the socket ending) it is not.
// It never waits for the forwarder, which may be the caller.
func (k *chatSocket) end(cs *chatSub, code string) {
	k.mu.Lock()
	if k.subs[cs.threadID] == cs {
		delete(k.subs, cs.threadID)
	}
	k.mu.Unlock()
	cs.stopOnce.Do(func() { close(cs.stop) })
	cs.mu.Lock()
	first := !cs.ended
	cs.ended = true
	if first && code != "" {
		k.closed(cs.threadID, code, "")
	}
	sub := cs.sub
	cs.mu.Unlock()
	sub.Close()
}

func (k *chatSocket) unsubscribe(threadID string) {
	k.mu.Lock()
	cs := k.subs[threadID]
	k.mu.Unlock()
	if cs == nil {
		return
	}
	k.end(cs, "")
	<-cs.done
}

// endAll ends every subscription and the sidebar when the socket goes.
func (k *chatSocket) endAll() {
	k.mu.Lock()
	all := make([]*chatSub, 0, len(k.subs))
	for _, cs := range k.subs {
		all = append(all, cs)
	}
	k.mu.Unlock()
	for _, cs := range all {
		k.end(cs, "")
	}
	k.stopShell()
}

// stillVisible re-reads the caller's scope and the thread, and reports
// whether the thread is still theirs to see. Any failure answers no.
func (k *chatSocket) stillVisible(threadID string) bool {
	sc, err := k.s.scopeFor(k.facts)
	if err != nil {
		return false
	}
	_, found, err := k.s.visibleThread(k.ctx, sc, threadID)
	return err == nil && found
}

// recheck re-checks every open subscription when the policy changed since
// the last frame: the in-memory generation, or the store's version.
func (k *chatSocket) recheck(policy int64) {
	g := k.c.gen.Load()
	if g == k.checkedGen && policy == k.checkedPolicy {
		return
	}
	k.checkedGen, k.checkedPolicy = g, policy
	k.mu.Lock()
	all := make([]*chatSub, 0, len(k.subs))
	for _, cs := range k.subs {
		all = append(all, cs)
	}
	k.mu.Unlock()
	for _, cs := range all {
		if !k.stillVisible(cs.threadID) {
			k.end(cs, closedForbidden)
		}
	}
}

// ---- the sidebar ----

// wakeShell nudges the socket's sidebar poller without blocking.
func (k *chatSocket) wakeShell() {
	select {
	case k.shellWake <- struct{}{}:
	default:
	}
}

// startShell sends the sidebar snapshot and follows it. gen must be the policy
// generation captured before sc was built, so any revocation between building
// sc and writing the snapshot causes sendShell's writer guard to drop it and
// trigger a fresh resync rather than stamping a stale scope with a newer gen.
// When the store implements store.ChangeNotifier (SQLite) and the caller did
// not supply a manual ticker, the watcher is registered before reading the
// initial snapshot so commits racing the snapshot are never missed.
func (k *chatSocket) startShell(sc scope, gen int64) bool {
	k.stopShell()
	var storeWake <-chan struct{}
	var stopWatch func()
	if !k.c.manualShellTick {
		if cn, ok := k.c.opts.Store.(store.ChangeNotifier); ok {
			storeWake, stopWatch = cn.WatchChanges()
		}
	}
	cleanupWatch := true
	defer func() {
		if cleanupWatch && stopWatch != nil {
			stopWatch()
		}
	}()
	var machines []agent.Machine
	var mwg sync.WaitGroup
	mwg.Add(1)
	go func() {
		defer mwg.Done()
		machines = k.s.machinesForScope(k.ctx, sc)
	}()
	ts, seq, err := k.s.sidebar(k.ctx, sc)
	if err != nil {
		mwg.Wait()
		log.Printf("chat: sidebar: %v", err)
		return true
	}
	policy, err := k.c.opts.Store.PolicyVersion(k.ctx)
	mwg.Wait()
	if err != nil {
		return true
	}
	st := &shellState{seq: seq, sent: seq, gen: gen, policy: policy, known: map[string]int64{}}
	for _, t := range ts {
		st.known[t.ID] = t.LastSeq
	}
	if !k.sendShell(agent.ShellSnapshotFrame{Type: agent.FrameShellSnapshot, Seq: seq, Threads: ts, Machines: machines}, gen) {
		return false
	}
	sw := &shellWatch{stop: make(chan struct{}), done: make(chan struct{}), storeWake: storeWake, stopWatch: stopWatch}
	cleanupWatch = false
	k.mu.Lock()
	k.shell = sw
	k.mu.Unlock()
	k.wg.Add(1)
	go k.pollShell(sw, st)
	return true
}

func (k *chatSocket) stopShell() {
	k.mu.Lock()
	sw := k.shell
	k.shell = nil
	k.mu.Unlock()
	if sw != nil {
		close(sw.stop)
		<-sw.done
	}
}

// shellState is what a sidebar poller knows.
type shellState struct {
	seq    int64            // the last event read
	sent   int64            // the seq of the last shell frame sent (see frameSeq)
	gen    int64            // the policy generation the list was made under
	policy int64            // and the store's policy version
	known  map[string]int64 // threads shown -> the LastSeq last sent
}

// frameSeq is the seq of the next shell frame on this subscription: at, the
// event sequence the frame reflects, unless a frame at or past it was already
// sent, then one past that. Every shell frame of a subscription thus carries
// a seq strictly greater than the one before it (agent.ShellThreadFrame): a
// removal, which has no event of its own (a deleted thread's events go with
// it), never shares the seq of the update before it, and a row sent at its
// thread's LastSeq after a policy change never goes back. The poll cursor
// (seq) stays the store's event sequence; only frames are numbered here.
func (st *shellState) frameSeq(at int64) int64 {
	st.sent = max(at, st.sent+1)
	return st.sent
}

func (k *chatSocket) pollShell(sw *shellWatch, st *shellState) {
	defer k.wg.Done()
	defer close(sw.done)
	if sw.stopWatch != nil {
		defer sw.stopWatch()
	}
	interval := shellPollEvery
	if sw.storeWake != nil {
		interval = shellFallbackPollEvery
	}
	var shellWake <-chan struct{}
	if !k.c.manualShellTick {
		shellWake = k.shellWake
	}
	t := k.c.opts.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-sw.stop:
			return
		case <-k.ctx.Done():
			return
		case <-sw.storeWake:
		case <-shellWake:
		case <-t.C():
		}
		if !k.pollOnce(st) {
			k.sock.Close()
			return
		}
	}
}

// pollOnce reads what changed since the last poll and sends the sidebar rows
// that changed, under the gate's read side (12 T7). It returns false when the
// socket must end.
func (k *chatSocket) pollOnce(st *shellState) bool {
	k.c.gate.RLock()
	locked := true
	defer func() {
		if locked {
			k.c.gate.RUnlock()
		}
	}()
	sc, err := k.s.scopeFor(k.facts)
	if err != nil {
		return false
	}
	db := k.c.opts.Store
	policy, err := db.PolicyVersion(k.ctx)
	if err != nil {
		return true // try again on the next tick
	}
	gen := k.c.gen.Load()
	if gen != st.gen || policy != st.policy {
		st.gen, st.policy = gen, policy
		if !k.shellDiff(sc, st, gen) {
			return false
		}
	}
	k.removedMu.Lock()
	gone := k.removed
	k.removed = nil
	k.removedMu.Unlock()
	for _, id := range gone {
		if _, shown := st.known[id]; shown {
			delete(st.known, id)
			if !k.send(agent.ShellRemovedFrame{Type: agent.FrameShellRemoved, Seq: st.frameSeq(st.seq), ThreadID: id}) {
				return false
			}
		}
	}
	evs, outcome, err := db.ListEventsAfter(k.ctx, "", st.seq, 512, 1<<20)
	if err != nil {
		return true
	}
	if outcome != store.ReplayOK || k.shellResync.Swap(false) {
		// Too much changed, or the cursor is older than what is kept, or the
		// writer dropped a snapshot from an older generation: fetch peer status
		// outside the policy lock, then re-check scope/gen and send a fresh
		// snapshot.
		k.c.gate.RUnlock()
		locked = false
		snap := k.s.tailnetPeers(k.ctx)
		k.c.gate.RLock()
		locked = true
		sc, err = k.s.scopeFor(k.facts)
		if err != nil {
			return false
		}
		policy, err = db.PolicyVersion(k.ctx)
		if err != nil {
			k.shellResync.Store(true)
			return true
		}
		gen = k.c.gen.Load()
		ts, seq, err := k.s.sidebar(k.ctx, sc)
		if err != nil {
			k.shellResync.Store(true)
			return true
		}
		st.seq, st.gen, st.policy, st.known = seq, gen, policy, map[string]int64{}
		for _, t := range ts {
			st.known[t.ID] = t.LastSeq
		}
		machines := k.s.machinesFromSnapshot(snap, sc)
		return k.sendShell(agent.ShellSnapshotFrame{Type: agent.FrameShellSnapshot, Seq: st.frameSeq(seq), Threads: ts, Machines: machines}, gen)
	}
	if len(evs) == 0 {
		return true
	}
	last := map[string]int64{}
	var order []string
	for _, ev := range evs {
		if _, seen := last[ev.ThreadID]; !seen {
			order = append(order, ev.ThreadID)
		}
		last[ev.ThreadID] = ev.Seq
	}
	for _, id := range order {
		t, found, err := k.s.shellThread(k.ctx, sc, id)
		if err != nil {
			return true // the next poll reads these events again
		}
		if found && t.ArchivedAt == 0 {
			if !k.sendShell(agent.ShellThreadFrame{Type: agent.FrameShellThread, Seq: st.frameSeq(last[id]), Thread: t}, gen) {
				return false
			}
			st.known[id] = t.LastSeq
			continue
		}
		if _, shown := st.known[id]; shown {
			delete(st.known, id)
			if !k.send(agent.ShellRemovedFrame{Type: agent.FrameShellRemoved, Seq: st.frameSeq(last[id]), ThreadID: id}) {
				return false
			}
		}
	}
	st.seq = evs[len(evs)-1].Seq
	return true
}

// shellDiff brings the sidebar in line with a new policy: threads no longer
// visible are removed, threads newly visible are sent.
func (k *chatSocket) shellDiff(sc scope, st *shellState, gen int64) bool {
	ts, _, err := k.s.sidebar(k.ctx, sc)
	if err != nil {
		// Unknown is not visible: everything shown goes until the next poll
		// reads the list again.
		ts = nil
	}
	now := map[string]agent.Thread{}
	for _, t := range ts {
		now[t.ID] = t
	}
	for id := range st.known {
		if _, ok := now[id]; !ok {
			delete(st.known, id)
			if !k.send(agent.ShellRemovedFrame{Type: agent.FrameShellRemoved, Seq: st.frameSeq(st.seq), ThreadID: id}) {
				return false
			}
		}
	}
	for _, t := range ts {
		if seen, ok := st.known[t.ID]; ok && seen == t.LastSeq {
			continue
		}
		st.known[t.ID] = t.LastSeq
		if !k.sendShell(agent.ShellThreadFrame{Type: agent.FrameShellThread, Seq: st.frameSeq(t.LastSeq), Thread: t}, gen) {
			return false
		}
	}
	return true
}
