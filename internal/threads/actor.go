package threads

// The handoff reservation: the one boundary between the actor and the sender.
//
// An outbox row reaches the agent through two goroutines. The actor (one per
// thread) decides what is sent and records why; the sender of the current
// link writes one row at a time with Conn.Write, in the order the actor
// queued them on link.jobs. A row on that queue is still in the manager's
// hands: nothing has left the hub. The moment it leaves is the sender's
// reservation, handoff.reserve, taken immediately before Conn.Write.
//
// Two things may forbid a row after the actor queued it, and both act through
// the same lock as the reservation (handoff.mu), so each is either before it
// or after it, never both:
//
//   - handoff.fence(proc): the process broke the approval protocol
//     (agent.FatalOutcome) or runs above the permission mode its owner set
//     (mode.go). Every row of that process is refused from then on.
//   - handoff.cancel(id): one row is withdrawn, a permission change whose
//     confirmation deadline passed before it was handed over (mode.go).
//
// On any event that must stop dispatch, the fence or cancellation is
// installed, and the current reservation captured, before any call that can
// block.
//
// If the fence or the cancel comes first, the reservation is refused: the
// sender reports the row withheld and it is never written, and the actor
// records it undeliverable. If the reservation comes first, the row counts as
// handed to the transport even though Conn.Write may not have returned: its
// outcome is uncertain, so the actor records it unknown (12 R1) unless an
// acknowledgement or the log's written record proves it sent. fence and
// cancel answer, under the lock, which row the sender had reserved; the actor
// keeps that answer and classifies with it afterwards. That is sound because
// the set of rows that may have left is closed the moment the fence or cancel
// is in: nothing more of the fenced process, and never the cancelled row, can
// be reserved after it, so a row not reserved then (and not logged) can never
// be written, whatever the actor waits for next.
//
// Lock order: handoff.mu is a leaf. It is held only to read and record these
// few fields: no I/O, channel operation or other lock is ever taken under it,
// so neither goroutine can block the other for longer than that. The store is
// never called under it, and never between deciding to stop dispatch and
// installing the fence or cancel: the outbox is read only afterwards, while
// the sender is already refusing what it must not write.
//
// The dispatch gate (Config.DispatchGate; 12 T7, the last cancellable point
// is the dequeue; reviews/chat-wire-a727517.md finding 1). Revocation of the
// thread's machine must also stop work already queued on a live connection,
// which never passes the dial path again. So the sender asks the hub's gate
// for every row it takes from link.jobs, immediately before the reservation,
// and holds what the gate returns until Conn.Write has returned its handoff
// result. The question carries the authorisation stored with the row
// (reviews/chat-wire-e151221.md finding 1): who decided it, under which
// policy version, and until when their session's authority held, so the
// hub also refuses a row whose decider's authority ended since. Stop is not a row and does not pass it: stopping a process is
// always allowed.
//
//   - Refused: the row is not reserved, so it is never written; the sender
//     reports the gate's reason and the actor records it undeliverable with
//     that reason and a notice. It was never reserved, so it is never
//     unknown, and it is final: nothing re-sends an undeliverable row.
//   - Admitted: the reservation follows under the gate (a fence or cancel can
//     still refuse it, as above), then Conn.Write, then the release.
//
// The linearisation point of a dispatch against the hub's policy is the
// gate's admission. A transition (a quarantine) takes the gate's write side,
// so it is entirely before an admission (which then refuses) or entirely
// after the admitted row's Conn.Write returned; it waits for at most one
// handoff per sender, bounded by the runner client's write deadline. Lock
// order: the hub's gate comes before handoff.mu (taken inside it); the
// sender holds no lock of its own while it waits for the gate, and a
// transition never waits on the manager under the write side, so neither
// can wait for the other.
//
// After a fence or cancel the actor reads the outbox and commits the
// classification. If the read or the commit fails, the actor stops (fail):
// its link is dropped and the fence or cancel stays in force until then, so
// nothing unreserved is written, and the error is recorded on the thread. A
// fresh actor completes the classification on recovery: it replays the log,
// which shows the violation, or the mode the process may run at, again; and a
// permission change given up on at its deadline carries the durable record of
// that (its notice, stored with the failure), so it is given up on again
// before anything is dispatched.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
)

// maxParked bounds the commands that wait for the session to catch up with
// the runner log after the actor starts. Beyond it a command is refused as
// busy without being carried out.
const maxParked = 64

type cmdMsg struct {
	caller agent.Caller
	cmd    agent.ClientCommand
	reply  chan agent.Ack
}

// machineMsg is the hub's state of the thread's machine
// (Manager.RefreshMachines).
type machineMsg struct {
	st    MachineState
	reply chan error
}

type subReq struct {
	sub      *Subscription
	caller   agent.Caller
	afterSeq *int64
	resnap   bool // the subscription overflowed its catch-up buffer: snapshot again
	reply    chan error
}

// frameMsg, sendResult and connResult carry the id of the link they came
// from, so results from a connection that has been replaced are ignored.
type frameMsg struct {
	link  int64
	frame runner.RunnerFrame
	err   error
}

type sendJob struct {
	link int64
	row  store.OutboxEntry
	proc string
	// For a message with images (attachments.go): the stored bytes that go
	// into the line, read and checked before the gate is asked.
	inline []inlineRef
	// For a line that names the native session by its placeholder
	// (agent.SessionPlaceholder): the id the running process has opened.
	session string
}

type sendResult struct {
	link int64
	row  store.OutboxEntry
	proc string // the process the write was addressed to
	seq  int64
	err  error
	// withheld: the reservation was refused (the row's process was fenced or
	// the row cancelled first), so it was never written.
	withheld bool
	// refused: the hub's dispatch gate refused the row before its
	// reservation (Config.DispatchGate), so it was never written; the
	// gate's reason, never empty.
	refused string
}

type stopResult struct {
	link int64
	proc string // the retired process the stop named
	err  error
}

type connResult struct {
	job   connJob
	conn  runner.Conn
	hello runner.RunnerFrame
	err   error
	// started: this job started the agent process. A start job finds an
	// agent that is already running and leaves it alone.
	started bool
	// reattach: the job found no agent running and asked for a start (its
	// outcome in startErr); an attach with a generation of its own follows.
	reattach bool
	startErr error
	// hold, with reattach: the transport held across the start, handed to
	// the attach that follows (connJob.hold).
	hold func()
	// refused: the hub's dispatch gate refused to launch an agent for the
	// job's launch row (provision), with this reason; nothing was started.
	refused string
}

// connJob is one attempt to reach the runner: start the agent (after making
// sure the runner binary is there) and/or attach to its log.
type connJob struct {
	target runner.Target
	start  bool
	attach bool
	spec   runner.Spec
	after  int64
	gen    int64
	// startErr: this attach follows a start that failed. It goes ahead only
	// if hello shows an agent running after all.
	startErr error
	// hold keeps one SSH transport to the target from a cold start's first
	// attach through the attach after the start, so the steps share one
	// connection (holdTransport). Released by the job that ends the chain.
	hold func()
	// logID is the identity of the log the stored runner sequence refers to
	// ("" before the first attach). A runner whose log has another one is
	// never started against.
	logID string
	// check: the session has no memory yet, so after reading hello the actor
	// decides whether the log must be read from an earlier point.
	check bool
	// launch is the pending row a start is for: the first row addressed to
	// no process in particular, the turn of the run that needs an agent.
	// Its stored authorisation is what the dispatch gate judges the launch
	// by (provision). Set exactly when start is.
	launch store.OutboxEntry
}

// link is one attached runner connection with its reader and sender.
type link struct {
	id     int64
	conn   runner.Conn
	ctx    context.Context
	cancel context.CancelFunc
	jobs   chan sendJob
	wg     sync.WaitGroup
	gate   handoff // the reservation of this link's sender (top of this file)
	// stopped: the runner said at hello that no process runs (lostProc).
	stopped bool
	// machine is the thread's machine, for the dispatch gate; copied here
	// so the sender never reads the actor's state.
	machine string
}

// handoff is the reservation protocol described at the top of this file. Its
// zero value is ready to use.
type handoff struct {
	mu        sync.Mutex
	fenced    string          // the process nothing more is written for
	cancelled map[string]bool // rows withdrawn before they were reserved
	reserved  string          // the row the sender reserved; cleared when the actor has its result
}

// reserve is the sender's last step before Conn.Write. It refuses a row of
// the fenced process and a cancelled row; otherwise the row is reserved and
// counts as handed to the transport.
func (g *handoff) reserve(id, proc string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if (g.fenced != "" && g.fenced == proc) || g.cancelled[id] {
		return false
	}
	g.reserved = id
	return true
}

// fence refuses every later reservation for proc and returns, read under the
// same lock, the row already reserved ("" if none): the only row of proc that
// may still be written, besides those the runner has logged.
func (g *handoff) fence(proc string) (reserved string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fenced = proc
	return g.reserved
}

// cancel withdraws one row. It reports true when the cancel wins (the row will
// never be written) and false when the sender has already reserved it.
func (g *handoff) cancel(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.reserved == id {
		return false
	}
	if g.cancelled == nil {
		g.cancelled = map[string]bool{}
	}
	g.cancelled[id] = true
	return true
}

// done forgets a row once the actor has the sender's result for it.
func (g *handoff) done(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.reserved == id {
		g.reserved = ""
	}
	delete(g.cancelled, id)
}

// logRec is a hub line seen in the runner log and not yet reported written.
type logRec struct {
	proc string
	seq  int64
}

// holdKind says why delivery is paused after a failed write.
type holdKind int

const (
	holdNone      holdKind = iota
	holdRetry              // a transient failure: resume when the retry timer fires
	holdLifecycle          // the runner names another process: resume at the next start or exit
)

// mark is an outbox state change. It is committed as a store.OutboxState in
// the batch that records why, never on its own outside a batch (12 R1).
type mark struct {
	row    store.OutboxEntry
	state  string
	seq    int64  // for sent: the runner sequence of the logged hub line
	reason string // for undeliverable and unknown: one of the reason phrases
	quiet  bool   // the person is told in one notice of its own, not per row
}

// Why an outbox row was not delivered, or may not have been: the Reason
// stored on the row (store.OutboxEntry.Reason). One fixed phrase per cause.
const (
	// reasonEnded: the row was addressed to a process that ended before the
	// row was handed to the runner.
	reasonEnded = "the agent process ended"
	// reasonStale: the runner refused the write because the process the row
	// was addressed to is no longer the running one.
	reasonStale = "the runner refused the line for an earlier process"
	// reasonUnconfirmed: the row was handed to the runner (logged, or being
	// written) and no written record followed before its process ended or
	// was retired.
	reasonUnconfirmed = "logged but never confirmed written"
	// reasonRunEnded: a turn, steer or interrupt whose run is over.
	reasonRunEnded = "its run ended before it was sent"
	// reasonRequestClosed: an answer to a request that is no longer open in
	// the running process.
	reasonRequestClosed = "the request is no longer open"
	// reasonUntrusted: the hub's dispatch gate refused the row: the
	// thread's machine is not trusted right now, or approvals are paused
	// (Config.DispatchGate).
	reasonUntrusted = ReasonUntrusted
)

// reasonRetired is the reason of a row addressed to a process the adapter
// declared untrustworthy (agent.FatalOutcome), or that runs above its mode.
// A process retired by a person's forced stop has its own reason.
func reasonRetired(why string) string {
	if why == reasonStopped {
		return reasonStopped
	}
	return "the agent process was retired: " + why
}

func (mk mark) change() store.OutboxState {
	return store.OutboxState{ID: mk.row.ID, State: mk.state, SentSeq: mk.seq, Reason: mk.reason}
}

// msgLogReplaced is what the person is told when the runner's log is not the
// one the stored progress refers to.
const msgLogReplaced = "The agent's log on the machine was replaced; start a new session."

// steerRef is a steer that has not been confirmed delivered.
type steerRef struct {
	human  bool
	msgID  string
	itemID string
	runID  string
	// senderMode is the ceiling of the run the steer becomes if the turn
	// ends without taking it. A steer found again after a restart has lost
	// it and gets agent.ModeAuto: it may run lower than its sender could,
	// never higher.
	senderMode string
}

// actor is the single goroutine that owns one thread.
type actor struct {
	runSummaryReady bool // queue and completion summary matches the committed runs
	m               *Manager
	id              string
	adapter         agent.Adapter
	sess            agent.Session
	ctx             context.Context
	cancel          context.CancelFunc
	done            chan struct{}

	cmds     chan cmdMsg
	machines chan machineMsg
	revokes  chan revokeMsg       // Manager.CredentialRevoked (cred.go)
	holds    chan holdMsg         // Manager.HoldPersonTurn
	modeQs   chan chan callerMode // Manager.CallerMode
	media    chan mediaMsg        // Manager.PostMedia (media.go)
	credRes  chan credResult      // the outcome of a credential hand-over
	cred     credState            // the hub-held sign-in of the running process
	subReqs  chan subReq
	frames   chan frameMsg
	sendRes  chan sendResult
	stopRes  chan stopResult
	connRes  chan connResult
	retryC   <-chan time.Time
	retry    Timer
	bg       sync.WaitGroup // connector goroutines

	// committed state, exactly as stored
	thread agent.Thread
	runs   map[string]agent.Run
	steers []steerRef
	maxPos int64
	cur    *batch // the batch the session's Writer appends to, during a command

	subs      map[*Subscription]struct{}
	streamRev map[string]int

	link       *link
	linkSeq    int64
	connecting bool
	attempt    int         // failed attempts since the runner was last reached (retry.go)
	kicked     bool        // a command has cut the current wait short (kick)
	outage     outage      // the notice of the current failures to reach the runner
	provFail   provFailure // provisionings in a row that failed for one reason (retry.go)
	// wantRunner: the command just carried out needs the runner (kick).
	wantRunner bool
	// runnerErrs are the unmatched runner error messages already reported.
	runnerErrs map[string]bool
	warm       bool  // the session has applied the runner log up to its end at least once
	linkSynced bool  // the current link has replayed the log to its end (synced)
	applied    int64 // last runner sequence fed to the session
	proc       string
	// bgWork says the agent's live process has background tasks still
	// running (agent.BackgroundReporter), set by the actor's loop after every
	// event and read from other goroutines (Manager.BackgroundWork): after its
	// turn ended, such an agent carries on by itself when a task finishes.
	bgWork       atomic.Bool
	humanPending atomic.Bool
	// retired is an agent process that broke the approval protocol (the
	// adapter's Update.Fatal) or runs above the permission mode it is allowed
	// (mode.go): it is fenced (nothing more is dispatched to it) and stopped.
	// It stays set until that process's exit or a new start.
	retired       string
	retiredReason string // why it was retired
	stopLink      int64  // the link a stop of the retired process was sent on
	stopOut       bool   // that stop has not answered yet
	foreignLog    bool   // the runner's log is not the one RunnerSeq refers to
	startAsked    bool
	launchMode    string // the permission mode of the start asked for
	logged        map[string]logRec
	inflight      *store.OutboxEntry
	hold          holdKind
	parked        []cmdMsg
	broken        error // a store write failed: no more lines are applied
	finished      bool  // the failure is recorded; the actor ends so a fresh one can replay

	// retiredHeld is the row the sender had reserved when retired's fence
	// went up ("" if none), captured under the sender's lock (handoff.fence).
	retiredHeld string
	// modeSent is the last permission change the runner acknowledged or
	// logged: one that may have reached the agent even once it is neither
	// logged nor with the sender any more (giveUpMode).
	modeSent string
	// givenUp is a permission change given up on at its deadline whose
	// give-up is not committed yet. It is withdrawn from the sender already;
	// should the actor fail, recordFailure stores its notice with the
	// failure, so a fresh actor gives it up again instead of sending it.
	givenUp *modeChange

	mode modeState
	// tainted are the runs another agent's message joined (a steer): they
	// carry an agent's words and no longer the person's authority. Rebuilt
	// from the run's items at load (loadSteers).
	tainted map[string]bool
	// personHolds counts, per run, the privileged actions in progress on
	// that run's person authority (Manager.HoldPersonTurn): no agent's
	// message joins a run while one runs.
	personHolds map[string]int
	// cancels are the runs an urgent message asked to stop (the interrupt
	// row's id): one stop per run, however many urgent messages arrive.
	cancels      map[string]string
	modeTimer    Timer // the confirmation deadline of mode.wait
	modeTimerC   <-chan time.Time
	modeTimerFor string // the change modeTimer is for

	// Runner progress of lines that changed nothing, not stored yet (see the
	// cursor rule at the top of batch.go).
	quietSeq   int64
	quietLines int
	quietTimer Timer
	quietC     <-chan time.Time

	// forced is the person's forced stop of a process, from its decision to
	// the end of that process (forcestop.go); stopTimer is its deadline.
	forced     *forcedStop
	stopTimer  Timer
	stopTimerC <-chan time.Time

	// Idle close (idle.go). idleEpoch counts activity on the thread and
	// idleAt is when the latest happened (unix ms); the timer is armed for
	// one epoch (idleFor), and idleDone is the link and epoch the idle
	// time was last dealt with for (a hint sent, or the thread found busy).
	idleEpoch uint64
	idleAt    int64
	idleTimer Timer
	idleC     <-chan time.Time
	idleFor   uint64
	idleDone  idleMark
}

func newActor(m *Manager, t agent.Thread, ad agent.Adapter) *actor {
	ctx, cancel := context.WithCancel(m.ctx)
	a := &actor{
		m: m, id: t.ID, adapter: ad, ctx: ctx, cancel: cancel, done: make(chan struct{}),
		cmds: make(chan cmdMsg), machines: make(chan machineMsg), revokes: make(chan revokeMsg), holds: make(chan holdMsg), modeQs: make(chan chan callerMode), media: make(chan mediaMsg), credRes: make(chan credResult), subReqs: make(chan subReq), frames: make(chan frameMsg),
		sendRes: make(chan sendResult, 1), stopRes: make(chan stopResult, 1), connRes: make(chan connResult, 1),
		thread: t, subs: map[*Subscription]struct{}{}, streamRev: map[string]int{},
		logged: map[string]logRec{}, runnerErrs: map[string]bool{}, idleAt: t.UpdatedAt,
	}
	a.sess = ad.NewSession(t, batchWriter{a})
	return a
}

// batchWriter is the agent.Writer given to the session: a line the session
// writes becomes an outbox row of the batch being built, so the line and the
// change that caused it commit together (12 R1).
//
// A row is addressed to the running process, except a turn: a new message
// means the same to any process, so it goes to whichever runs when it is
// delivered. An answer, an interrupt, a steer or a settings change only means
// something to the process it was decided for.
type batchWriter struct{ a *actor }

func (w batchWriter) Write(id string, line json.RawMessage, redact []string) error {
	b := w.a.cur
	if b == nil {
		return errors.New("threads: the session wrote outside a command")
	}
	proc := w.a.proc
	if b.kind == kindTurn {
		proc = ""
	}
	// The row keeps the authorisation it was decided under, for the dispatch
	// gate at its dequeue (12 T7): the run's when it is written on a run's
	// behalf, else the batch's caller's (batch.decider). Every row of an
	// approver's batch is authority-bearing, whatever its kind: the stricter
	// reading.
	d := b.rowDecider()
	b.outbox = append(b.outbox, store.OutboxEntry{
		ID: id, ThreadID: w.a.id, Kind: b.kind, RequestID: b.reqID,
		Line: bytes.Clone(line), Redact: slices.Clone(redact),
		State: store.OutboxPending, Proc: proc, CreatedAt: b.now,
		Authority: d.Authority, Policy: d.Policy, Login: d.Login, Node: d.Node, NotAfter: d.NotAfter,
		QuoteExpires: b.quoteExpires,
	})
	return nil
}

func (a *actor) store() store.Store { return a.m.cfg.Store }

func (a *actor) run() {
	defer a.shutdown()
	if err := a.load(); err != nil {
		a.fail(fmt.Errorf("load thread: %w", err))
	} else {
		a.connect()
	}
	// A select picks among ready cases at random, so a cancelled actor could
	// otherwise go on handling a result or a retry it already has and hand
	// the runner another write: the loop ends as soon as the context does.
	for !a.finished && a.ctx.Err() == nil {
		select {
		case <-a.ctx.Done():
			return
		case c := <-a.cmds:
			a.handleCmd(c)
		case mm := <-a.machines:
			mm.reply <- a.setMachine(mm.st)
		case rv := <-a.revokes:
			rv.reply <- a.credRevoked(rv.proc)
		case h := <-a.holds:
			h.reply <- a.handleHold(h)
		case q := <-a.modeQs:
			q <- a.callerMode()
		case mm := <-a.media:
			mm.reply <- a.postMedia(mm)
		case r := <-a.credRes:
			a.handleCredResult(r)
		case <-a.cred.c:
			a.credDue()
		case r := <-a.subReqs:
			r.reply <- a.handleSub(r)
		case f := <-a.frames:
			a.handleFrame(f)
		case r := <-a.sendRes:
			a.handleSendResult(r)
		case r := <-a.stopRes:
			a.handleStopResult(r)
		case r := <-a.connRes:
			a.handleConnResult(r)
		case <-a.retryC:
			a.kicked = false
			a.retryNow()
		case <-a.stopTimerC:
			a.stopDeadline()
		case <-a.modeTimerC:
			a.modeDeadline()
		case <-a.quietC:
			a.quietTimer, a.quietC = nil, nil
			a.flushQuiet()
		case <-a.idleC:
			a.idleTimer, a.idleC = nil, nil
			a.idleDue()
		}
		// Whatever just happened may have made the thread idle or busy,
		// let a switch of agent go ahead (switch.go), or ended the process
		// a credential was handed to.
		a.syncSwitch()
		a.syncIdle()
		a.syncCred()
		a.syncBackground()
	}
}

// syncBackground publishes whether the live process has background tasks
// running (bgWork).
func (a *actor) syncBackground() {
	br, ok := a.sess.(agent.BackgroundReporter)
	a.bgWork.Store(ok && a.proc != "" && br.BackgroundTasks() > 0)
}

// shutdown releases everything the actor started and answers what is waiting.
func (a *actor) shutdown() {
	a.cancel()
	// Progress of quiet lines is stored before the actor ends: a new one
	// attaches after it.
	a.flushQuiet()
	a.stopRetry()
	if a.modeTimer != nil {
		a.modeTimer.Stop()
	}
	a.stopStopTimer()
	a.stopIdleTimer()
	a.stopCredTimer()
	a.dropLink()
	a.bg.Wait()
	// Every worker has returned; a result one queued before the actor
	// stopped reading (connRes is buffered) still owns its connection and
	// its transport hold: released here, so neither outlives the actor
	// (reviews/cold-hub-e62c1d7.md).
	for drained := false; !drained; {
		select {
		case r := <-a.connRes:
			if r.conn != nil {
				r.conn.Close()
			}
			if r.hold != nil {
				r.hold()
			}
		default:
			drained = true
		}
	}
	if a.cred.issued != "" && a.m.cfg.Credentials != nil {
		// The actor ends; the process may go on, but this hub no longer
		// refreshes for it. A new actor hands over again.
		a.m.cfg.Credentials.Release(a.thread, a.cred.issued)
		a.cred.issued = ""
	}
	for _, c := range a.parked {
		c.reply <- nack(c.cmd, CodeBusy, "the thread stopped before this was carried out; retry with the same clientId")
	}
	for s := range a.subs {
		s.Close()
	}
	close(a.done)
}

// load reads what the actor keeps in memory, the thread again included: a
// change committed while no actor ran it (its machine's state,
// Manager.RefreshMachines) may be newer than the copy the actor was made
// with.
func (a *actor) load() error {
	t, err := a.store().GetThread(a.ctx, a.id)
	if err != nil {
		return err
	}
	a.thread, a.idleAt = t, t.UpdatedAt
	runs, err := a.store().ListRuns(a.ctx, a.id)
	if err != nil {
		return err
	}
	a.runSummaryReady = false
	a.runs = make(map[string]agent.Run, len(runs))
	for _, r := range runs {
		a.runs[r.ID] = r
	}
	newest, _, err := a.store().ListItems(a.ctx, a.id, 1, "")
	if err != nil {
		return err
	}
	if len(newest) > 0 {
		a.maxPos = newest[0].Pos
	}
	if err := a.loadSteers(); err != nil {
		return err
	}
	a.publishPendingInput()
	return a.resumeForced()
}

func (a *actor) publishPendingInput() {
	a.humanPending.Store(slices.ContainsFunc(a.steers, func(s steerRef) bool { return s.human && s.runID == a.thread.ActiveRunID }))
}

// loadSteers finds the steers of the active run that were never confirmed,
// so a turn that ends before taking them still requeues them after a restart,
// and a forced stop of the run still in flight (forcestop.go). It pages back
// from the newest item to the run's own message.
func (a *actor) loadSteers() error {
	run, ok := a.runs[a.thread.ActiveRunID]
	if !ok {
		return nil
	}
	var found []steerRef
	cursor := ""
	var stops []string
	defer func() { a.recoverStops(run.ID, stops) }()
	for {
		items, next, err := a.store().ListItems(a.ctx, a.id, 100, cursor)
		if err != nil {
			return err
		}
		for i := len(items) - 1; i >= 0; i-- {
			it := items[i]
			if it.ID == run.UserItemID {
				slices.Reverse(found)
				a.steers = found
				return nil
			}
			if it.RunID == run.ID && a.forced == nil {
				a.forced = forcedFromItem(a.id, it)
			}
			if it.RunID == run.ID && it.Type == agent.ItemInterrupt {
				// A stop staged for the active run before this actor: one
				// stop per run holds across a restart, if it can still take
				// effect (stopsLive below).
				if stop, ok := strings.CutPrefix(it.ID, a.id+"/interrupt:"); ok && stop != "" {
					stops = append(stops, stop)
				}
			}
			if it.RunID != run.ID || it.Type != agent.ItemUserMessage {
				continue
			}
			var um agent.UserMessage
			if json.Unmarshal(it.Payload, &um) != nil {
				// Unreadable: it may be an agent's steer; the run loses the
				// person's authority (fail closed).
				a.taint(run.ID)
				continue
			}
			if um.Intent == agent.IntentSteer && um.Sender.Kind != agent.OriginHuman {
				a.taint(run.ID)
			}
			if um.Intent == agent.IntentSteer && um.Steer == agent.SteerPending {
				sm := um.SenderMode
				if sm == "" {
					sm = agent.ModeAuto // stored before ceilings were kept: only people steered then
				}
				found = append(found, steerRef{human: um.Sender.Kind == agent.OriginHuman, msgID: msgOfItem(a.id, it.ID), itemID: it.ID, runID: run.ID, senderMode: sm})
			}
		}
		if next == "" {
			slices.Reverse(found)
			a.steers = found
			return nil
		}
		cursor = next
	}
}

// callerMode is what the thread's agent may lend when it calls a Papaya
// tool now: its active run and the mode that run executes at, from the
// actor's own state (the current setting, the run's ceiling, and a lower
// mode in flight counts at once).
type callerMode struct {
	runID string
	mode  string
}

func (a *actor) callerMode() callerMode {
	run := a.thread.ActiveRunID
	r, ok := a.runs[run]
	if run == "" || !ok {
		return callerMode{}
	}
	mode := effectiveMode(a.thread.PermMode, r)
	if w := a.mode.wait; w != nil && agent.ModeRank(w.target) < agent.ModeRank(mode) {
		mode = w.target
	}
	return callerMode{runID: run, mode: mode}
}

// recoverStops restores the active run's outstanding stop from the stops its
// items name, only one whose row can still take effect (pending or sent): a
// stop the dispatch gate refused (undeliverable) is not outstanding, and a
// fresh urgent message may stage another (Sol on acbf978).
func (a *actor) recoverStops(runID string, stops []string) {
	if len(stops) == 0 || a.cancels[runID] != "" {
		return
	}
	rows, err := a.store().ListOutbox(a.ctx, a.id)
	if err != nil {
		return
	}
	for _, r := range rows {
		if r.Kind == kindInterrupt && slices.Contains(stops, r.ID) && (r.State == store.OutboxPending || r.State == store.OutboxSent) {
			if a.cancels == nil {
				a.cancels = map[string]string{}
			}
			a.cancels[runID] = r.ID
			return
		}
	}
}

// taint marks run as joined by another agent's message.
func (a *actor) taint(runID string) {
	if a.tainted == nil {
		a.tainted = map[string]bool{}
	}
	a.tainted[runID] = true
}

// holdMsg asks the actor to take (or give back) a hold on a run's person
// authority (Manager.HoldPersonTurn).
type holdMsg struct {
	runID   string
	acquire bool
	reply   chan holdReply
}

// holdReply is a hold's answer, with the mode the held run executes at.
type holdReply struct {
	ok   bool
	mode string
}

// handleHold takes a hold when run runID is the active run, was started by
// a person (typed or spoken) and no agent's message joined it; gives one
// back otherwise.
func (a *actor) handleHold(h holdMsg) holdReply {
	if !h.acquire {
		if a.personHolds[h.runID] > 0 {
			a.personHolds[h.runID]--
		}
		return holdReply{ok: true}
	}
	r, ok := a.runs[h.runID]
	if !ok || a.thread.ActiveRunID != h.runID || a.tainted[h.runID] ||
		(r.Origin != agent.OriginHuman && r.Origin != agent.OriginVoice) {
		return holdReply{}
	}
	if a.personHolds == nil {
		a.personHolds = map[string]int{}
	}
	a.personHolds[h.runID]++
	return holdReply{ok: true, mode: a.callerMode().mode}
}

// ---- runner connection ----

// launchFor is the thread as the agent is launched for the active run: in
// that run's effective mode, with full access allowed only when the run is
// itself entitled to it. With no active run, nothing entitles full access.
func (a *actor) launchFor() (agent.Thread, agent.LaunchOptions) {
	t := a.thread
	t.PermMode = effectiveMode(a.thread.PermMode, a.runs[a.thread.ActiveRunID])
	opt := agent.LaunchOptions{AllowFullAccess: t.PermMode == agent.ModeFull, PapayaTools: a.m.cfg.PapayaTools}
	if g, ok := a.m.cfg.Credentials.(GatewayResolver); ok {
		opt.Gateway = g.GatewayFor(a.effectiveAccount(t))
	}
	return t, opt
}

// GatewayResolver, optionally implemented by Credentials, names the base URL
// of the gateway a hub account's key is for ("" for none): its agent is
// launched against it.
type GatewayResolver interface {
	GatewayFor(account string) string
}

// connect decides whether the runner must be reached, and starts at most one
// attempt in the background so commands are never blocked on the network.
func (a *actor) connect() {
	if a.broken != nil || a.foreignLog || a.connecting || a.retryC != nil {
		return
	}
	all, err := a.store().PendingOutbox(a.ctx, a.id)
	if err != nil {
		a.fail(fmt.Errorf("read outbox: %w", err))
		return
	}
	// A row addressed to no process in particular belongs to a run; once the
	// run has ended it must not start an agent just to be thrown away. Only a
	// session that has caught up can tell: before that, the log may still
	// show the row written.
	var rows []store.OutboxEntry
	var dead []mark
	for _, r := range all {
		if r.Proc == "" && a.warm {
			live, reason, err := a.rowLive(r)
			if err != nil {
				a.fail(err)
				return
			}
			if !live {
				dead = append(dead, mark{row: r, state: store.OutboxUndeliverable, reason: reason})
				continue
			}
		}
		rows = append(rows, r)
	}
	if err := a.settle(dead); err != nil {
		a.fail(err)
		return
	}
	// Rows addressed to no process in particular need one to be running;
	// rows addressed to a process only need the connection.
	needProc := slices.ContainsFunc(rows, func(r store.OutboxEntry) bool { return r.Proc == "" })
	var job connJob
	switch {
	case a.link == nil:
		// A thread that never ran has no runner to replay: the session is
		// already as warm as it can be.
		if !a.warm && a.thread.RunnerSeq == 0 && len(rows) == 0 && !activeStatus(a.thread.Status) {
			a.setWarm()
			return
		}
		// Attach to catch up, to deliver, or to keep following an agent
		// that is (or may be) working.
		if a.warm && len(rows) == 0 && a.proc == "" && a.thread.ActiveRunID == "" {
			return
		}
		// A session that has applied lines continues after them. One with no
		// memory reads hello first: where it must start depends on the
		// processes the uncommitted lines belong to (attachPoint).
		job = connJob{attach: true, after: a.applied, start: needProc}
		if a.applied == 0 {
			job.after, job.check = a.thread.RunnerSeq, true
		}
	case a.warm && a.linkSynced && a.proc == "" && !a.startAsked && needProc:
		// Only once this connection has replayed the log to its end: an
		// agent started since the last connection (by a start of ours whose
		// record was not read yet, or by another hub) shows in the replay,
		// and is attached to, not started a second time.
		job = connJob{start: true}
	default:
		return
	}
	// The job carries everything the dialling goroutine needs: it must not
	// read the actor's state.
	job.target = runner.Target{Host: a.thread.Machine, User: a.thread.SSHUser}
	job.logID = a.thread.RunnerLogID
	if job.start {
		// The launch is judged by the authorisation of the row it is for.
		// needProc says there is one.
		job.launch = rows[slices.IndexFunc(rows, func(r store.OutboxEntry) bool { return r.Proc == "" })]
		lt, opt := a.launchFor()
		lt.Account = a.effectiveAccount(lt)
		spec, err := a.adapter.LaunchSpec(lt, opt)
		if err == nil && lt.Payer != "" && lt.Payer != lt.Owner {
			// A teammate's own account runs in a home of its own (P1).
			sum := sha256.Sum256([]byte(lt.Payer + "\x00" + lt.Account))
			spec.AgentHomeKey = hex.EncodeToString(sum[:6])
		}
		if err != nil {
			// failStart ends the run the rows belong to, so the next look
			// finds nothing that needs an agent.
			a.failStart(err, true)
			a.pump()
			return
		}
		// The hub measures the idle time itself and hints the runner only
		// once it has passed (idle.go): the runner's own wait after the hint
		// is only a grace for a line produced right then.
		spec.IdleCloseSec = idleGraceSec
		job.spec = spec
		a.startAsked, a.launchMode = true, lt.PermMode
	}
	a.launch(job)
}

// launch runs one connection job on its own goroutine. An attach first
// commits the next writer generation: the stored value rises on every attach,
// also across hub restarts, so the newest hub is the runner's writer (02
// section 2.2), and a generation is never handed out before it is durable.
func (a *actor) launch(job connJob) {
	if job.attach {
		b := a.newBatch()
		b.keepStatus = true
		b.t.AttachGen = a.thread.AttachGen + 1
		if err := a.commit(b); err != nil {
			if job.hold != nil {
				job.hold()
			}
			a.fail(fmt.Errorf("store the attach generation: %w", err))
			return
		}
		job.gen = a.thread.AttachGen
	}
	a.connecting = true
	a.bg.Add(1)
	go func() {
		defer a.bg.Done()
		r := a.dial(job)
		select {
		case a.connRes <- r:
		case <-a.ctx.Done():
			if r.conn != nil {
				r.conn.Close()
			}
			if r.hold != nil {
				r.hold()
			}
		}
	}()
}

// holdTransport holds one transport to t for the steps of a cold start
// (runner.SSHClient.Hold), or returns nil when the client cannot hold one
// or the hold fails: each step then dials on its own, as before.
func (a *actor) holdTransport(t runner.Target) func() {
	h, ok := a.m.cfg.Runners.(interface {
		Hold(context.Context, runner.Target) (func(), error)
	})
	if !ok {
		return nil
	}
	release, err := h.Hold(a.ctx, t)
	if err != nil {
		return nil
	}
	return release
}

func activeStatus(s agent.ThreadStatus) bool {
	return s == agent.ThreadStarting || s == agent.ThreadRunning || s == agent.ThreadWaiting || s == agent.ThreadStopping
}

// dial runs on its own goroutine: EnsureBinary, Start and Attach as the job
// asks (01 "Lifecycle of one message", step 3).
//
// A job that may start the agent first looks at what the runner already has:
// it attaches, and starts the agent here only when there is no runner for the
// thread at all (runner.ErrNotFound), or no runner executable to ask
// (runner.ErrRunnerMissing); the actor then attaches again, with a
// generation of its own, to read what runs. When the runner has a log, the
// connection is kept whatever hello says about a process: hello names the
// log, but only its unread tail tells whether the pending work still needs a
// process (it may already show a turn written or ended, or the mode in force
// changed). The actor reads it to the synced point and only then decides
// whether to start one and how (connect, after setWarm). A runner whose log
// is not the one the stored progress refers to is never started against: the
// actor refuses it. A start that fails while the attach after it shows a
// running agent has lost a race with another start, or found the agent
// already running; the attach goes ahead on that evidence, whatever the
// error said.
func (a *actor) dial(job connJob) (res connResult) {
	rc, t := a.m.cfg.Runners, job.target
	// A cold start attaches, provisions and attaches again: one transport is
	// held across the three (handed on with reattach), released when the
	// chain ends, so they share one dial.
	hold := job.hold
	if hold == nil && job.attach && job.start {
		hold = a.holdTransport(t)
	}
	defer func() {
		if res.reattach {
			res.hold = hold
		} else if hold != nil {
			hold()
		}
	}()
	if !job.attach {
		refused, err := a.provision(job)
		switch {
		case refused != "":
			return connResult{job: job, refused: refused}
		case err != nil:
			return connResult{job: job, err: err}
		}
		return connResult{job: job, started: true}
	}
	conn, err := rc.Attach(a.ctx, t, a.id, job.after, job.gen)
	if err == nil {
		// A stopped runner whose log ends before what this hub has read lost
		// its last lines (a power cut). The current runner fills them in and
		// writes the exit where it will be read (cmd/papaya-runner lost.go);
		// one from before that is replaced first.
		if h := conn.Hello(); !agentRunning(h) && h.LastSeq < job.after && h.LogID != "" && h.LogID == job.logID {
			if _, ierr := rc.EnsureBinary(a.ctx, t); ierr == nil {
				conn.Close()
				conn, err = rc.Attach(a.ctx, t, a.id, job.after, job.gen)
			}
		}
	}
	if !job.start {
		if err != nil {
			return connResult{job: job, err: fmt.Errorf("attach: %w", err)}
		}
		return connResult{job: job, conn: conn, hello: conn.Hello()}
	}
	switch {
	case errors.Is(err, runner.ErrNotFound):
	case errors.Is(err, runner.ErrRunnerMissing):
		// No papaya-runner to ask (a machine never used, or one whose
		// executable was removed): provisioning installs it, and the start
		// then finds any runner still alive for the thread and changes
		// nothing (runner.Client.Start). Never taken as "no runner state".
	case err != nil:
		return connResult{job: job, err: fmt.Errorf("attach: %w", err)}
	default:
		return connResult{job: job, conn: conn, hello: conn.Hello()}
	}
	refused, startErr := a.provision(job)
	if refused != "" {
		// Nothing was started and no runner exists: nothing to attach to.
		return connResult{job: job, refused: refused}
	}
	return connResult{job: job, started: startErr == nil, reattach: true, startErr: startErr}
}

// provision makes sure the runner binary is on the machine and starts the
// agent for the run whose row job.launch is.
//
// Starting an agent acts on a person's behalf as much as writing their line
// does: the process starts in the run's permission mode (with full access it
// runs whatever its start-up does unasked). So a launch passes the hub's
// dispatch gate with the launch row's stored authorisation (12 T7), ordered
// against a revocation exactly as a write is: the gate is asked immediately
// before Start and held until Start has returned, and the context is checked
// after it, so an actor being shut down starts nothing. It is asked once
// before the install too, without holding it through the upload (which can
// take long, and a revocation must not wait for it), so a refused run
// installs nothing either. refused is the gate's reason when it refused:
// nothing was started. Attach and replay never pass the gate: they are
// read-only, and they decide whether a launch is needed at all.
//
// Lock order (reviews/chat-wire-d039b30.md, blocking 1): the gate's read
// side is never held while a transport is acquired. Acquiring may verify a
// new connection, and one that reaches another machine quarantines it, which
// takes the gate's write side: under the read side that would never return.
// So the transport is leased (acquired, verified, and on a mismatch
// quarantined) here, before either gate question, and the install and the
// Start both run on that lease, which never acquires again. The context
// given to Start under the gate is marked (runner.WithGateHeld): an
// acquisition attempted with it is refused before dialling, so even a path
// that forgot this rule fails with an error instead of deadlocking. A lease
// whose connection died fails Start (nothing is started); the next attempt
// takes a new lease, outside the gate.
func (a *actor) provision(job connJob) (refused string, err error) {
	rc, t := a.m.cfg.Runners, job.target
	gate := a.m.cfg.DispatchGate
	ask := func() (release func(), refused string) {
		if gate == nil {
			return func() {}, ""
		}
		d := dispatchInfo(t.Host, job.launch)
		d.Launch = true
		release, ok, reason := gate(a.ctx, d)
		if !ok {
			return nil, cmp.Or(reason, reasonUntrusted)
		}
		return release, ""
	}
	release, refused := ask()
	if refused != "" {
		return refused, nil
	}
	release()
	lease, err := runner.LeaseOf(a.ctx, rc, t)
	if err != nil {
		return "", &provisionError{fmt.Errorf("prepare runner: %w", err)}
	}
	defer lease.Close()
	if _, err := lease.EnsureBinary(a.ctx); err != nil {
		return "", &provisionError{fmt.Errorf("prepare runner: %w", err)}
	}
	release, refused = ask()
	if refused != "" {
		return refused, nil
	}
	defer release()
	if err := a.ctx.Err(); err != nil {
		return "", err
	}
	if err := lease.Start(runner.WithGateHeld(a.ctx), job.spec); err != nil {
		return "", &provisionError{fmt.Errorf("start agent: %w", err)}
	}
	return "", nil
}

// agentRunning reports whether hello shows an agent process.
func agentRunning(h runner.RunnerFrame) bool {
	return h.Proc != "" && h.State != runner.StateStopped
}

// attachPoint is where a session with no memory must start reading the log,
// given the hello of an attach after runnerSeq. The session interprets a
// process's lines only from that process's start record, so it starts at the
// start record of the process the first uncommitted line belongs to
// (hello.ResumeSeq): that line may be the result or the exit of a process
// that has ended since. With no such line, it starts at the running
// process's start record (hello.ProcSeq), so the session knows everything
// that process has open. When that start record is after runnerSeq, reading
// on from runnerSeq reaches it anyway. Lines at or below runnerSeq only
// rebuild the session's memory; they are never committed again.
func attachPoint(h runner.RunnerFrame, runnerSeq int64) int64 {
	start := h.ResumeSeq
	if start == 0 {
		start = h.ProcSeq
	}
	if start > 0 && start-1 < runnerSeq {
		return start - 1
	}
	return runnerSeq
}

func (a *actor) handleConnResult(r connResult) {
	a.connecting = false
	if r.refused != "" {
		// The launch was refused for its run's authorisation (or the
		// machine): that run's row is settled and the run cancelled as a
		// refused write is, and the next queued run is judged on its own
		// when pump looks again.
		a.startAsked, a.launchMode = false, ""
		if err := a.refuseDispatch(r.job.launch, r.refused); err != nil {
			a.fail(err)
			return
		}
		a.pump()
		return
	}
	if r.reattach {
		if r.startErr != nil {
			a.startAsked, a.launchMode = false, ""
		}
		a.launch(connJob{target: r.job.target, attach: true, after: r.job.after, check: r.job.check,
			logID: r.job.logID, startErr: r.startErr, hold: r.hold})
		return
	}
	if r.err != nil {
		if r.job.start || r.job.startErr != nil {
			a.startAsked = false
		}
		// No runner for a thread that is not asking for one: nothing runs and
		// there is no log to replay.
		if !r.job.start && r.job.startErr == nil && errors.Is(r.err, runner.ErrNotFound) {
			a.attempt = 0
			a.proc = ""
			a.forgetProc()
			if a.thread.ActiveRunID != "" {
				// The machine has no runner state for the thread any more
				// (a reboot that lost it, or a removal): the run can never
				// end by itself.
				a.failStart(errors.New("the agent's runner is gone from the machine"), false)
			}
			a.setWarm()
			return
		}
		// An attach after a start that failed finding no runner still: the
		// start's failure is the reason.
		cause := r.err
		if r.job.startErr != nil && errors.Is(r.err, runner.ErrNotFound) {
			cause = r.job.startErr
		}
		a.connFailed(cause, r.job.attach)
		return
	}
	if r.job.start && !r.started {
		// The agent was already running: no start of ours is on its way.
		a.startAsked, a.launchMode = false, ""
	}
	if r.conn == nil {
		// A start with no attach (the connection is up) succeeded. A
		// connection counts as reached only once it has caught up (synced).
		a.reachedRunner()
		a.pump()
		return
	}
	// Stored sequence numbers mean something only against the log they were
	// read from. Nothing from another log is applied (12 R1).
	if a.thread.RunnerLogID != "" && r.hello.LogID != a.thread.RunnerLogID {
		r.conn.Close()
		a.logReplaced(r.hello.LogID)
		return
	}
	if a.thread.RunnerLogID == "" && r.hello.LogID != "" {
		b := a.newBatch()
		b.keepStatus = true
		b.t.RunnerLogID = r.hello.LogID
		if err := a.commit(b); err != nil {
			r.conn.Close()
			a.fail(fmt.Errorf("store the runner log id: %w", err))
			return
		}
	}
	if r.job.startErr != nil && !agentRunning(r.hello) {
		// The start failed and nothing runs: try again later.
		r.conn.Close()
		a.connFailed(r.job.startErr, true)
		return
	}
	if r.job.check {
		if from := attachPoint(r.hello, a.thread.RunnerSeq); from != r.job.after {
			r.conn.Close()
			a.launch(connJob{target: r.job.target, attach: true, after: from})
			return
		}
	}
	a.installLink(r.conn)
	a.link.stopped = !agentRunning(r.hello)
	if agentRunning(r.hello) {
		// An agent runs: whatever failed to start it before is over.
		a.provFail = provFailure{}
	}
	if a.provFail.n == 0 && !a.lostProc() {
		// While starts keep failing, the stopped runner they left behind
		// is no sign that the agent can be reached: the thread stays offline.
		a.setOffline(false)
	}
	a.stopRetired()
	a.pump()
}

// settleOrphan ends a run that nothing can end any more: the runner has no
// process, its log is read to the end, and the run's message is not waiting
// for a process either. Its process's exit was read as a line already dealt
// with (a power cut lost the log's last lines, and the exit written since took
// a number this hub had read; 2026-12-23), so no line will ever close it, and
// the chat showed working, with no agent, for ever.
func (a *actor) settleOrphan() {
	if a.broken != nil || a.link == nil || !a.link.stopped || a.proc != "" || a.startAsked || a.thread.ActiveRunID == "" {
		return
	}
	rows, err := a.store().PendingOutbox(a.ctx, a.id)
	if err != nil {
		a.fail(fmt.Errorf("read outbox: %w", err))
		return
	}
	b := a.newBatch()
	run := b.runs[b.t.ActiveRunID]
	turn := msgOfItem(a.id, run.UserItemID)
	if slices.ContainsFunc(rows, func(r store.OutboxEntry) bool { return r.ID == turn && r.Kind == kindTurn }) {
		return // the next process gets it
	}
	status, why := agent.RunFailed, &agent.Failure{Class: agent.FailAgentExit, Message: msgOrphan}
	forced := a.forced
	if forced != nil && forced.runID == run.ID {
		// It was being stopped: that is how it ended.
		status, why = agent.RunInterrupted, nil
		b.settleForced(forced)
		b.t.LastError, b.t.LastErrorClass = "", ""
	}
	// What it asked has nobody left to hear the answer.
	open, err := a.store().ListPendingRequests(a.ctx, a.id)
	if err != nil {
		a.fail(fmt.Errorf("read requests: %w", err))
		return
	}
	for _, r := range open {
		if err := b.cancelRequest(r.ID, b.now); err != nil {
			a.fail(err)
			return
		}
	}
	b.t.RunnerProc = ""
	if err := b.endRun(status, why, nil); err != nil {
		a.fail(err)
		return
	}
	if err := a.commit(b); err != nil {
		a.fail(err)
		return
	}
	if forced != nil {
		a.forcedOver(forced)
	}
}

const msgOrphan = "the agent ended while Papaya could not reach its machine; send a message to go on from there"

// logReplaced stops the thread for good in this actor: the runner's log has
// another identity than the one the stored progress refers to, so none of its
// lines can be placed. The thread fails visibly and sends are refused.
func (a *actor) logReplaced(logID string) {
	a.foreignLog = true
	if a.thread.Status == agent.ThreadFailed && a.thread.LastError == msgLogReplaced {
		return // already recorded, by this hub or before a restart
	}
	b := a.newBatch()
	b.keepStatus = true
	b.t.Status, b.t.LastError, b.t.LastErrorClass = agent.ThreadFailed, msgLogReplaced, agent.FailUnknown
	b.t.RunnerProc = "" // nothing of that log is followed, its process included
	b.putItem(b.notice(noticeID(a.id, "log", logID), b.managerPos(), "warn", msgLogReplaced))
	if err := a.commit(b); err != nil {
		a.fail(err)
	}
}

// lostProc reports whether the connection is to a runner that has ended while
// the log, as far as it was read, shows its process running: the end was
// never written, and the runner could not prove it either (it writes it when
// it can: cmd/papaya-runner lost.go). Reaching such a runner is no recovery:
// the backoff goes on and the thread stays offline, instead of going back and
// forth at the shortest wait for ever.
func (a *actor) lostProc() bool { return a.link != nil && a.link.stopped && a.proc != "" }

func (a *actor) installLink(conn runner.Conn) {
	a.linkSeq++
	ctx, cancel := context.WithCancel(a.ctx)
	l := &link{id: a.linkSeq, conn: conn, ctx: ctx, cancel: cancel, jobs: make(chan sendJob, 1), machine: a.thread.Machine}
	l.gate.fenced = a.retired // a retirement outlives the connection it was decided on
	a.link = l
	a.linkSynced = false
	a.hold = holdNone
	l.wg.Add(2)
	go func() { // reader: the only caller of Next
		defer l.wg.Done()
		for {
			f, err := conn.Next(ctx)
			select {
			case a.frames <- frameMsg{link: l.id, frame: f, err: err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	before := a.m.beforeHandoff
	go func() { // sender: one write at a time, in the order the actor hands them
		defer l.wg.Done()
		for job := range l.jobs {
			if before != nil {
				before(job.row.ID)
			}
			if ctx.Err() != nil {
				return // the link is being dropped: nothing more is written on it
			}
			res, live := a.dispatch(ctx, l, job)
			if !live {
				return
			}
			select {
			case a.sendRes <- res:
			case <-ctx.Done():
				return
			}
		}
	}()
}

// dispatch hands one row to the transport, on the sender goroutine: the
// hub's dispatch gate, then the reservation, then Conn.Write, the gate held
// until Write returned (the protocol at the top of this file). live is false
// when the link was dropped while the gate was awaited: nothing is written.
func (a *actor) dispatch(ctx context.Context, l *link, job sendJob) (res sendResult, live bool) {
	res = sendResult{link: l.id, row: job.row, proc: job.proc}
	after := a.m.afterHandoff
	line := job.row.Line
	if len(job.inline) > 0 {
		// The images' bytes go into the line only here, on their way out:
		// the stored row never holds them (attachments.go). They are read
		// from the hub's disk and checked against the size and sha256
		// recorded at upload BEFORE the gate is asked: no disk I/O under it.
		full, err := inflate(line, job.inline, a.m.cfg.Attachments)
		if err != nil {
			res.refused = reasonAttachPrefix + "an image " + err.Error()
			return res, true
		}
		line = full
	}
	if job.session != "" {
		// The native session id goes into the line only here: it was not
		// known when the row was stored (agent.SessionPlaceholder).
		full, err := placeSession(line, a.id, job.session)
		if err != nil {
			res.refused = "the message could not be addressed to the agent's session: " + err.Error()
			return res, true
		}
		line = full
	}
	if gate := a.m.cfg.DispatchGate; gate != nil {
		// The row's own stored authorisation goes with the question
		// (12 T7): a revocation since its decision refuses it here.
		release, ok, reason := gate(ctx, dispatchInfo(l.machine, job.row))
		if !ok {
			if after != nil {
				after(job.row.ID, false)
			}
			res.refused = cmp.Or(reason, reasonUntrusted)
			return res, true
		}
		defer release()
		if ctx.Err() != nil {
			return res, false
		}
	}
	if exp := job.row.QuoteExpires; exp != 0 && a.m.now() > exp {
		// The last check before the write: a verified selection past its
		// expiry is never written with its header, however late the row
		// reaches the runner (offline, queued, retried).
		if after != nil {
			after(job.row.ID, false)
		}
		res.refused = ReasonQuoteExpired
		return res, true
	}
	// The reservation (top of this file): a row of a fenced process, or a
	// cancelled row, is withheld and never written.
	handed := l.gate.reserve(job.row.ID, job.proc)
	if after != nil {
		after(job.row.ID, handed)
	}
	res.withheld = !handed
	if handed {
		// Under the gate: Conn.Write sends on the attachment's own channel
		// and acquires nothing; the mark makes any acquisition refuse
		// rather than wait for a quarantine (provision, lock order).
		res.seq, res.err = l.conn.Write(runner.WithGateHeld(ctx), job.proc, job.row.ID, line, job.row.Redact)
	}
	return res, true
}

// dropLink closes the connection and waits for its goroutines. The agent
// keeps running; the session keeps its state and continues from a.applied.
func (a *actor) dropLink() {
	l := a.link
	if l == nil {
		return
	}
	a.link = nil
	a.linkSynced = false
	a.inflight = nil
	a.stopOut = false
	l.cancel()
	close(l.jobs)
	l.conn.Close()
	l.wg.Wait()
}

// detach handles a broken connection: the thread keeps its state, shows
// offline, and the actor reattaches with backoff. A notice says why only if
// reattaching fails too (connFailed): a connection replaced at the first try
// is not worth one.
//
// A connection that ends after it has replayed the log to its end, with the
// log showing no process running, has not been lost: the runner ends every
// connection once its process has exited (an idle close, a stop, a crash; a
// stopped runner's attach ends after its replay), and that exit has been
// read. Nothing is unreachable, so the thread is not offline and no outage
// begins (expectedEnd).
func (a *actor) detach() {
	expected := a.linkSynced && a.proc == ""
	// The link goes first: flushQuiet calls the store, and nothing more may
	// be handed to a connection that is being given up meanwhile.
	a.dropLink()
	a.flushQuiet()
	if expected {
		if a.provFail.n == 0 {
			a.setOffline(false) // the end may have been read after synced (lostProc)
		}
		a.expectedEnd()
		return
	}
	a.setOffline(true)
	if a.connecting {
		// A start is under way (the only attempt made while a link is up),
		// and its result decides: a failure arms the wait (connFailed) and
		// clears startAsked; a success keeps startAsked, so the attach that
		// follows reads the new process's start record in the mode it was
		// launched in instead of asking for a second start before that
		// record is read. Arming a wait here too would count one failure
		// twice.
		return
	}
	a.startAsked = false
	a.scheduleRetry()
}

// expectedEnd handles the end of a connection to a runner whose process is
// known to have ended (detach). The hub simply has no process for the thread
// now: the thread keeps its offline flag as it is (false, since the
// connection was up), and nothing is retried unless something still needs
// the runner. A start of ours that succeeded meanwhile is attached to at
// once. When something else does (a row waits, or a run is active), the
// next connection is made through the usual wait, which caughtUp reset when
// this connection reached its synced point, so it comes at the first wait,
// quietly: only a failure of that attempt begins an outage (connFailed).
func (a *actor) expectedEnd() {
	if a.connecting {
		// A start on this connection is under way: its result decides
		// (detach).
		return
	}
	if a.startAsked {
		// A start of ours succeeded and its process's start record has not
		// been read yet (a stopped runner's connection ends after its
		// replay, while the start runs): attach now to read it. The attach
		// finds the process running and starts nothing.
		a.pump()
		return
	}
	if a.thread.ActiveRunID == "" && a.thread.QueuedCount == 0 {
		rows, err := a.store().PendingOutbox(a.ctx, a.id)
		if err != nil {
			a.fail(fmt.Errorf("read outbox: %w", err))
			return
		}
		if len(rows) == 0 {
			return // no process and nothing for one: nothing to reach
		}
	}
	a.scheduleRetry()
}

func (a *actor) handleFrame(f frameMsg) {
	if a.link == nil || f.link != a.link.id {
		return
	}
	if f.err != nil {
		a.detach() // the transport failed: the connection is gone
		return
	}
	switch f.frame.Kind {
	case "line":
		a.applyLine(f.frame)
		a.pump()
	case "mcp_call":
		a.answerMCP(f.frame)
	case "synced":
		a.linkSynced = true
		if !a.lostProc() {
			a.caughtUp()
			if a.provFail.n == 0 {
				// The process a stopped runner's log showed running has its
				// end now (handleConnResult left the thread offline for it).
				a.setOffline(false)
			}
		}
		a.settleOrphan()
		a.setWarm()
	case "err":
		// An error no request claimed: it drops the connection only when it
		// says the connection is unusable (retry.go).
		a.runnerErr(f.frame.Msg)
	}
	// hello, state, ack, tail and pong carry nothing this slice
	// acts on: process lifecycle is read from the log's own records, which
	// replay identically after a restart.
}

// setWarm marks the session caught up, releases the commands that waited for
// that, and resumes delivery.
func (a *actor) setWarm() {
	if !a.warm {
		a.warm = true
		if err := a.resumeModeWait(); err != nil {
			a.fail(err)
			return
		}
		// The mode the log shows the running process at is known only now,
		// after the whole tail: a process above its setting is fenced before
		// anything is dispatched to it.
		if err := a.fenceOverSettingNow(); err != nil {
			a.fail(err)
			return
		}
		a.reconcileBackground()
		// A message may arrive during replay, after turn/started was already
		// committed. Replayed lines rebuild the session without applying
		// their updates again, so drain that burst once the tail is current.
		if a.thread.QueuedCount > 0 && a.thread.ActiveRunID != "" {
			b := a.newBatch()
			if err := b.joinOnStart(); err != nil {
				a.fail(err)
				return
			}
			if len(b.outbox) > 0 {
				if err := a.commit(b); err != nil {
					a.fail(err)
					return
				}
			}
		}
		parked := a.parked
		a.parked = nil
		for _, c := range parked {
			a.handleCmd(c)
		}
	}
	a.pump()
}

// reconcileBackground makes the stored list of background work the live
// process's, once the log has been read to its end: a list stored by
// another hub (an older one that did not clear it at an exit, say) or left
// from a process that ended is replaced (Sol on c16f85b). No live process:
// nothing runs.
func (a *actor) reconcileBackground() {
	want := agent.BackgroundList("")
	if br, ok := a.sess.(agent.BackgroundRoster); ok && a.proc != "" {
		want = agent.EncodeBackground(br.Background())
	}
	if a.thread.Background == want {
		return
	}
	b := a.newBatch()
	b.keepStatus = true
	b.t.Background = want
	if err := a.commit(b); err != nil {
		a.fail(fmt.Errorf("store the background work: %w", err))
	}
}

// ---- retiring a process that broke the protocol ----

// retiredRunning reports whether the running process is one that must get
// nothing more.
func (a *actor) retiredRunning() bool { return a.proc != "" && a.proc == a.retired }

// stopRetired asks the runner, once per connection, to stop a retired process
// that is still running. The stop names that process, so a stop still on its
// way when the process has ended and a new message has started another can
// never reach the new one: the runner refuses it (runner.ErrStaleProcess). A
// stop that fails otherwise drops the connection, and the next one asks again;
// so does a hub that learns of the retirement by replaying the log after a
// restart.
func (a *actor) stopRetired() {
	if !a.retiredRunning() || a.link == nil || a.stopLink == a.link.id {
		return
	}
	if a.link.stopped {
		// No process runs there: there is nothing to stop, and the log says
		// how it ended. A stop asked of such a runner fails as its connection
		// ends, and dropped the connection before that end was read, each
		// time anew (2026-12-23: a chat stopped while its Mac was down).
		return
	}
	l, proc := a.link, a.retired
	a.stopLink, a.stopOut = l.id, true
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		err := l.conn.Stop(l.ctx, proc, true)
		select {
		case a.stopRes <- stopResult{link: l.id, proc: proc, err: err}:
		case <-l.ctx.Done():
		}
	}()
}

// handleStopResult reacts to the runner's answer to a stop of a retired
// process. A stale-process refusal means that process is no longer running:
// there is nothing left to stop, and its exit record settles the rest. Any
// other failure may leave it running, so, while it is still the running
// process, a fresh connection asks again.
//
// The answer also settles a forced stop of that process (forcestop.go): an
// accepted stop or a stale refusal is its outcome. A stale refusal changes
// nothing about the process running now: no fence on it, no detach.
func (a *actor) handleStopResult(r stopResult) {
	if a.link != nil && r.link == a.link.id {
		a.stopOut = false
	}
	a.forcedAnswer(r)
	if r.err == nil || errors.Is(r.err, runner.ErrStaleProcess) {
		return
	}
	if a.link != nil && r.link == a.link.id && r.proc == a.proc && a.retiredRunning() {
		a.detach()
	}
}

// fenceNow retires proc in memory and fences it under the sender's lock,
// capturing the row the sender had already reserved (the reservation protocol
// at the top of this file). It makes no call that can block, so it is the
// first thing done on any event that must stop dispatch to proc; the rows are
// read and classified only afterwards (fenceWithOutbox). A replayed violation,
// whose rows' states are stored already, only fences.
func (a *actor) fenceNow(proc, reason string) {
	a.retired, a.retiredReason, a.retiredHeld = proc, reason, ""
	if a.link != nil {
		a.retiredHeld = a.link.gate.fence(proc)
	}
}

// fenceWithOutbox fences proc, unless it is fenced already, and only then
// reads the pending outbox and classifies the rows of proc with the
// reservation captured by the fence: a row logged for proc, or reserved when
// the fence went up, has an unknown outcome; every other row addressed to
// proc is undeliverable, and a row for no process in particular waits for the
// next one. The marks are committed afterwards, with the retirement.
//
// A failed read leaves the fence in place and is returned for the caller to
// fail the actor on (the top of this file): nothing unreserved is written in
// the meantime, and a fresh actor classifies the rows on recovery.
func (a *actor) fenceWithOutbox(proc, reason string) ([]mark, error) {
	if a.retired != proc {
		a.fenceNow(proc, reason)
	}
	a.retiredReason = reason
	rows, err := a.store().PendingOutbox(a.ctx, a.id)
	if err != nil {
		return nil, fmt.Errorf("read outbox: %w", err)
	}
	var marks []mark
	for _, r := range rows {
		rec, logged := a.logged[r.ID]
		switch {
		case (logged && rec.proc == proc) || (a.retiredHeld != "" && r.ID == a.retiredHeld):
			marks = append(marks, mark{row: r, state: store.OutboxUnknown, reason: reasonUnconfirmed})
		case r.Proc == proc:
			marks = append(marks, mark{row: r, state: store.OutboxUndeliverable, reason: reasonRetired(reason)})
		}
	}
	return marks, nil
}

// fatalNotice records on the thread that the running process broke the
// approval protocol: a notice and the thread's last error.
func (b *batch) fatalNotice(f agent.FatalOutcome) {
	text := "The agent broke the approval protocol (" + f.Reason + "). Papaya is stopping its process; " +
		"answers and changes not yet delivered to it were cancelled. Send a message to continue in a new process."
	b.t.LastError, b.t.LastErrorClass = text, agent.FailUnknown
	b.putItem(b.notice(noticeID(b.a.id, "fatal", f.Proc), b.managerPos(), "warn", text))
}

// handedToRunner reports whether a row may already be with the runner: logged,
// or handed to the sender.
func (a *actor) handedToRunner(id string) bool {
	_, logged := a.logged[id]
	return logged || (a.inflight != nil && a.inflight.ID == id)
}

func fatalOf(ups []agent.Update) *agent.FatalOutcome {
	for _, u := range ups {
		if u.Fatal != nil {
			return u.Fatal
		}
	}
	return nil
}

// ---- applying runner lines ----

// applyLine feeds one runner line to the session and commits what it changed
// as one batch that advances runner_seq to the line (03 section 3.6), with
// the outbox states the line reveals. A line that changes nothing has its
// sequence stored later (the cursor rule at the top of batch.go). Lines at or
// below the stored runner_seq were committed before: they only rebuild the
// session's memory, and commit nothing but outbox states the store does not
// have yet (re-derived from the log, so a lost state is recovered after a
// restart).
func (a *actor) applyLine(f runner.RunnerFrame) {
	line := runner.Line{Seq: f.Seq, Time: f.Time, Src: f.Src, Line: f.Line, ID: f.ID, Proc: f.Proc}
	if a.broken != nil || line.Seq <= a.applied {
		return
	}
	ups, err := a.sess.Apply(line)
	if err != nil {
		a.fail(fmt.Errorf("apply runner line %d: %w", line.Seq, err))
		return
	}
	a.applied = line.Seq
	replay := line.Seq <= a.thread.RunnerSeq
	if !replay {
		// A line the hub had not applied is activity (idle.go). One read
		// while catching up happened when the runner logged it, not now.
		at := a.m.now()
		if !a.linkSynced {
			at = min(at, line.Time)
		}
		a.noteActivity(at)
	}
	b := a.newBatch()
	var marks []mark
	// A process that broke the approval protocol is fenced before anything
	// else is done with the line, before the outbox is read and before its
	// retirement is committed: a row the sender has not reserved by now is
	// never written (the reservation protocol at the top of this file).
	fatal := fatalOf(ups)
	if fatal != nil && fatal.Proc != a.proc {
		fatal = nil // about a process that is not the running one: nothing to retire
	}
	if fatal != nil {
		// The fence and the capture of the reservation come before any call
		// that can block: the outbox read below may take its time, and the
		// sender must already be refusing this process's rows while it does.
		a.fenceNow(fatal.Proc, fatal.Reason)
		if !replay { // a replayed line's rows were settled when it was committed
			m, err := a.fenceWithOutbox(fatal.Proc, fatal.Reason)
			if err != nil {
				a.fail(err)
				return
			}
			marks = append(marks, m...)
		}
	}
	// What the line can teach about the permission mode is judged against
	// what the active run was allowed before the line.
	authorised := a.authorised()
	var ended *runner.Event
	// stopped is the forced stop of the process this line ends, if any.
	var stopped *forcedStop
	started := ""
	var startOpt agent.LaunchOptions
	switch line.Src {
	case runner.SrcHub:
		if line.ID != "" {
			a.logged[line.ID] = logRec{proc: line.Proc, seq: line.Seq}
			if _, _, ok := parseModeRow(line.ID); ok {
				a.modeSent = line.ID
			}
			if !a.warm && b.mode.wait == nil && line.Proc != "" && line.Proc == a.proc {
				if err := b.catchUpModeLine(line.ID, line.Proc); err != nil {
					a.fail(err)
					return
				}
			}
		}
	case runner.SrcRunner:
		var ev runner.Event
		if json.Unmarshal(line.Line, &ev) != nil || ev.Proc == "" || (line.Proc != "" && line.Proc != ev.Proc) {
			break
		}
		switch ev.Event {
		case runner.EventWritten:
			if rec, ok := a.logged[ev.ID]; ok && rec.proc == ev.Proc {
				delete(a.logged, ev.ID)
				marks = append(marks, mark{row: store.OutboxEntry{ID: ev.ID}, state: store.OutboxSent, seq: rec.seq})
			}
		case runner.EventWriteFailed:
			// The runner stops a process whose input is in an undefined
			// state and logs its exit (12 R1); the exit settles this line as
			// unknown, with a notice, like every other unwritten one.
		case runner.EventStart:
			if ev.Proc == a.proc {
				break
			}
			if a.proc != "" {
				// The exit of the previous process was never logged; it is
				// settled as replaced, as the session does.
				old := runner.Event{Event: runner.EventExit, Proc: a.proc, Reason: "replaced"}
				m, err := a.endProc(old)
				if err != nil {
					a.fail(err)
					return
				}
				marks = append(marks, m...)
				ended = &old
				stopped = a.forcedOf(old.Proc)
				b.endModeWait(replay)
			}
			// A process this actor asked for runs in the mode it was
			// launched in; any other one tells its mode first thing.
			launched := ""
			if a.startAsked {
				launched = a.launchMode
			}
			startOpt = agent.LaunchOptions{AllowFullAccess: launched == agent.ModeFull, PapayaTools: a.m.cfg.PapayaTools}
			b.mode.processStarted(launched, b.t.PermMode)
			a.proc, a.retired, a.retiredReason, a.retiredHeld = ev.Proc, "", "", ""
			a.startAsked, a.launchMode, a.hold = false, "", holdNone
			started = ev.Proc
			if a.forcedOf(ev.Proc) != nil {
				// A forced stop of this process, decided before a restart:
				// it is fenced again before anything can be dispatched to it
				// (forcestop.go). Nothing has been read or written for the
				// line yet.
				a.fenceNow(ev.Proc, reasonStopped)
			}
		case runner.EventExit:
			if ev.Proc != a.proc {
				break
			}
			m, err := a.endProc(ev)
			if err != nil {
				a.fail(err)
				return
			}
			marks = append(marks, m...)
			ended = &ev
			stopped = a.forcedOf(ev.Proc)
			b.endModeWait(replay)
			b.mode = modeState{}
			a.proc, a.startAsked, a.hold = "", false, holdNone
		}
	}
	// The answer to a permission change of ours, if this line is one.
	var settled *modeChange
	mo := modeOutcomeOf(ups)
	if mo != nil {
		settled = b.resolveMode(mo, !replay)
		if settled == nil || settled.fails {
			b.modeHandled = mo.oc.ID // its notice is the mode machinery's
		}
	}
	if !replay {
		// A process this line leaves above what it is allowed is fenced now,
		// before applyUpdates and the rest call the store (the reservation
		// protocol at the top of this file); retireOver classifies its rows
		// later in this batch. Only an agent line tells a mode, and such a
		// line has made no store call by this point. What it reports is taken
		// here for the decision; applyUpdates takes it again, to the same end.
		b.noteReports(ups)
		var unconfirmed *modeChange
		if settled != nil && !mo.confirmed() {
			unconfirmed = settled
		}
		b.fenceIfOver(unconfirmed, authorised, a.warm)
	}
	if replay {
		a.sess.Flush(line.Time) // text of a committed past: nothing to show
		b.noteReports(ups)
		if fatal != nil {
			b.endModeWait(replay)
		}
		if err := b.settleRows(marks, &line); err != nil {
			a.fail(err)
			return
		}
		// What is new here is outbox states the store lacks and what the line
		// teaches about the agent's mode, which lives in memory only.
		b.keepStatus = true
		if err := a.commit(b); err != nil {
			a.fail(fmt.Errorf("commit outbox states of runner line %d: %w", line.Seq, err))
			return
		}
		if stopped != nil {
			// Its end was committed with the line before; so was the stop's.
			a.forcedOver(stopped)
		}
		a.stopRetired()
		return
	}
	activeBefore := b.t.ActiveRunID
	// The end of a force-stopped process ends the run it stopped, whether
	// the session reports the turn over or never saw it open: interrupted
	// ("you stopped it"), or cancelled if its message never reached the
	// agent (forcestop.go). The runs after it continue in the next process.
	halt := stopped != nil && !stopped.stale && activeBefore != "" && activeBefore == stopped.runID
	if halt {
		ups = asInterrupted(ups)
	}
	if err := b.applyUpdates(ups, line); err != nil {
		a.fail(err)
		return
	}
	if halt && b.t.ActiveRunID == stopped.runID {
		status, err := b.stoppedStatus(stopped.runID, marks)
		if err != nil {
			a.fail(err)
			return
		}
		marks = append(marks, b.stoppedTurn(stopped.runID))
		if err := b.endRun(status, nil, nil); err != nil {
			a.fail(err)
			return
		}
	}
	if stopped != nil {
		b.settleForced(stopped)
	}
	if ended != nil {
		if err := b.processEnded(*ended, activeBefore, marks); err != nil {
			a.fail(err)
			return
		}
	}
	if started != "" {
		if err := b.processStarted(startOpt); err != nil {
			a.fail(err)
			return
		}
	}
	if settled != nil && !mo.confirmed() {
		m, err := b.modeNotConfirmed(settled, mo.why(), authorised)
		if err != nil {
			a.fail(err)
			return
		}
		marks = append(marks, m...)
	}
	if settled == nil && mo != nil && mo.purpose == modeBySet {
		b.lateModeAnswer(mo)
	}
	if fatal != nil {
		b.fatalNotice(*fatal)
		// No answer from the retired process counts: a permission change in
		// flight is void.
		b.voidMode()
	}
	if a.warm {
		m, err := b.fenceOverSetting()
		if err != nil {
			a.fail(err)
			return
		}
		marks = append(marks, m...)
	}
	m, err := b.retireOwed()
	if err != nil {
		a.fail(err)
		return
	}
	marks = append(marks, m...)
	if err := b.settleRows(marks, &line); err != nil {
		a.fail(err)
		return
	}
	b.streams = append(b.streams, streamsOf(a.sess.Flush(line.Time))...)
	// The process the log shows running, as of this line, is stored with it:
	// after a restart it says which idle threads still hold one (idle.go).
	b.t.RunnerProc = a.proc
	seq := line.Seq
	b.advance = &seq
	if err := a.commit(b); err != nil {
		a.fail(fmt.Errorf("commit runner line %d: %w", line.Seq, err))
		return
	}
	if stopped != nil {
		a.forcedOver(stopped)
	}
	a.stopRetired()
}

// endProc works out what the end of a process means for its outbox rows (12
// R1): a row the runner logged but never reported written is unknown; a row
// addressed to that process and never logged is undeliverable. Neither is
// ever re-sent. Rows addressed to no process in particular belong to a run,
// and are settled by pump when their run has ended.
func (a *actor) endProc(ev runner.Event) ([]mark, error) {
	rows, err := a.store().PendingOutbox(a.ctx, a.id)
	if err != nil {
		return nil, fmt.Errorf("read outbox: %w", err)
	}
	var marks []mark
	for _, r := range rows {
		rec, logged := a.logged[r.ID]
		switch {
		case logged && rec.proc == ev.Proc:
			marks = append(marks, mark{row: r, state: store.OutboxUnknown, reason: reasonUnconfirmed})
		case !logged && r.Proc == ev.Proc:
			marks = append(marks, mark{row: r, state: store.OutboxUndeliverable, reason: reasonEnded})
		}
	}
	for id, rec := range a.logged {
		if rec.proc == ev.Proc {
			delete(a.logged, id)
		}
	}
	return marks, nil
}

// settleRows adds to the batch the state changes of rows that are still
// pending; a row the store has already settled keeps its state, except that
// a row recorded unknown becomes sent on the proof of an acknowledgement or a
// written record (store.Store allows exactly that move). With a line, the
// person is told about each row that did not, or may not have, reached the
// agent.
func (b *batch) settleRows(marks []mark, line *runner.Line) error {
	if len(marks) == 0 {
		return nil
	}
	rows, err := b.a.store().PendingOutbox(b.a.ctx, b.a.id)
	if err != nil {
		return fmt.Errorf("read outbox: %w", err)
	}
	if slices.ContainsFunc(marks, func(mk mark) bool {
		return mk.state == store.OutboxSent && !slices.ContainsFunc(rows, func(r store.OutboxEntry) bool { return r.ID == mk.row.ID })
	}) {
		unknown, err := b.a.store().UnknownOutbox(b.a.ctx, b.a.id)
		if err != nil {
			return fmt.Errorf("read outbox: %w", err)
		}
		rows = append(rows, unknown...)
	}
	for i, mk := range marks {
		j := slices.IndexFunc(rows, func(r store.OutboxEntry) bool { return r.ID == mk.row.ID })
		if j < 0 || slices.ContainsFunc(b.states, func(st store.OutboxState) bool { return st.ID == mk.row.ID }) {
			continue
		}
		if rows[j].State == store.OutboxUnknown && mk.state != store.OutboxSent {
			continue
		}
		mk.row = rows[j]
		b.states = append(b.states, mk.change())
		if line != nil {
			b.noticeUndelivered(mk, *line, i)
		}
	}
	return nil
}

// settle commits outbox state changes, for the rows still pending, in a batch
// of their own.
func (a *actor) settle(marks []mark) error {
	if len(marks) == 0 || a.broken != nil {
		return nil
	}
	b := a.newBatch()
	b.keepStatus = true
	if err := b.settleRows(marks, nil); err != nil {
		return err
	}
	if err := a.commit(b); err != nil {
		return fmt.Errorf("commit outbox states: %w", err)
	}
	return nil
}

// ---- delivery ----

// pump hands the next outbox row to the sender. Rows go in insertion order,
// except that the initialize line of the running process goes first: it must
// be the first line every process receives. Rows found dead on the way are
// settled in one batch before the next row is handed over. While a
// permission change is unconfirmed, turns and steers wait and the rows after
// them go ahead (mode.go); before a turn is handed over, the agent is brought
// to its run's effective mode.
func (a *actor) pump() {
	if a.broken != nil || a.foreignLog {
		return
	}
	if a.link == nil {
		a.connect()
		return
	}
	if !a.warm || a.inflight != nil || a.hold != holdNone {
		return
	}
	for {
		rows, err := a.store().PendingOutbox(a.ctx, a.id)
		if err != nil {
			a.fail(fmt.Errorf("read outbox: %w", err))
			return
		}
		if len(rows) == 0 {
			return
		}
		if a.proc == "" {
			a.connect()
			return
		}
		var dead []mark
		if a.retiredRunning() {
			// Nothing more goes to this process. Rows addressed to it can
			// never be delivered; rows for no process in particular wait for
			// the next.
			for _, r := range rows {
				if _, logged := a.logged[r.ID]; !logged && r.Proc == a.proc {
					dead = append(dead, mark{row: r, state: store.OutboxUndeliverable, reason: reasonRetired(a.retiredReason)})
				}
			}
			if err := a.settle(dead); err != nil {
				a.fail(err)
			}
			return
		}
		if !a.credReady() {
			// A process on a hub account is handed its credential before
			// anything is written to it, the handshake included (cred.go).
			// A retry already armed is waited for.
			if a.cred.timer == nil {
				a.ensureCred()
			}
			return
		}
		if i := slices.IndexFunc(rows, func(r store.OutboxEntry) bool { return r.Kind == kindInit && r.Proc == a.proc }); i > 0 {
			first := rows[i]
			rows = append([]store.OutboxEntry{first}, slices.Delete(rows, i, i+1)...)
		}
		var next *store.OutboxEntry
		for _, r := range rows {
			if _, logged := a.logged[r.ID]; logged {
				// The runner has it; its written record or the process exit
				// settles it. Re-sending would only be deduplicated.
				continue
			}
			if r.Proc != "" && r.Proc != a.proc {
				dead = append(dead, mark{row: r, state: store.OutboxUndeliverable, reason: reasonEnded})
				continue
			}
			live, reason, err := a.rowLive(r)
			if err != nil {
				a.fail(err)
				return
			}
			if !live {
				dead = append(dead, mark{row: r, state: store.OutboxUndeliverable, reason: reason})
				continue
			}
			if a.mode.wait != nil && (r.Kind == kindTurn || r.Kind == kindSteer) {
				continue // waits for the agent to confirm its mode
			}
			if a.needsSession(r) && a.openSession() == "" {
				continue // waits for the running process to open its session
			}
			row := r
			next = &row
			break
		}
		if err := a.settle(dead); err != nil {
			a.fail(err)
			return
		}
		if next == nil {
			return
		}
		if next.Kind == kindTurn {
			if purpose, target := a.modeNeeded(a.runs[a.thread.ActiveRunID]); purpose != "" {
				if err := a.requestMode(purpose, target, a.runs[a.thread.ActiveRunID].Decider); err != nil {
					a.fail(err)
					return
				}
				continue // the turn now waits for the change, which goes first
			}
		}
		job := sendJob{link: a.link.id, row: *next, proc: a.proc}
		inl, problem, err := a.rowAttachments(*next)
		if err != nil {
			a.fail(err)
			return
		}
		if problem != "" {
			if err := a.refuseDispatch(*next, problem); err != nil {
				a.fail(err)
				return
			}
			continue
		}
		job.inline = inl
		if a.needsSession(*next) {
			job.session = a.openSession()
		}
		a.inflight = next
		a.link.jobs <- job
		return
	}
}

// needsSession reports whether a row's line names the native session by its
// placeholder, so it can only be written once the running process has opened
// the session.
//
// Only for an agent kind whose session says it uses the placeholder
// (agent.SessionOpener): for any other kind the string is ordinary text, and
// a person's message that happens to consist of it must not wait for a
// session that will never be reported.
func (a *actor) needsSession(r store.OutboxEntry) bool {
	if _, ok := a.sess.(agent.SessionOpener); !ok {
		return false
	}
	return bytes.Contains(r.Line, sessionQuoted(a.id))
}

// openSession is the native session id the running process has confirmed
// open, or "" (an agent kind that takes its id from the hub never has rows
// that ask).
func (a *actor) openSession() string {
	if so, ok := a.sess.(agent.SessionOpener); ok {
		return so.NativeSession()
	}
	return ""
}

func sessionQuoted(threadID string) []byte {
	return []byte(`"` + agent.SessionPlaceholder(threadID) + `"`)
}

// placeSession returns line with the session placeholder of threadID
// replaced by id. The placeholder must occur exactly once, as a JSON string,
// and the id, which the agent process reported, must be one that cannot
// change the line's structure.
func placeSession(line []byte, threadID, id string) ([]byte, error) {
	if !agent.ValidNativeSession(id) {
		return nil, errors.New("the agent reported a session id that is not valid")
	}
	quoted := sessionQuoted(threadID)
	if bytes.Count(line, quoted) != 1 {
		return nil, errors.New("the line does not hold the session's place exactly once")
	}
	return bytes.Replace(line, quoted, []byte(`"`+id+`"`), 1), nil
}

// rowLive reports whether a row still means something to the agent. A turn,
// steer or interrupt belongs to a run and is pointless once the run ended
// (for example when its process exited first); an answer is pointless once
// its request is no longer open in the running process.
func (a *actor) rowLive(r store.OutboxEntry) (bool, string, error) {
	switch r.Kind {
	case kindTurn:
		run, ok := a.runs[a.thread.ActiveRunID]
		if !ok || run.UserItemID != userItemID(a.id, r.ID) {
			return false, reasonRunEnded, nil
		}
	case kindSteer, kindInterrupt:
		itemID := userItemID(a.id, r.ID)
		if r.Kind == kindInterrupt {
			itemID = interruptItemID(a.id, r.ID)
		}
		it, err := a.store().GetItem(a.ctx, itemID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return false, "", fmt.Errorf("read item %s: %w", itemID, err)
		}
		if err != nil || it.RunID == "" || it.RunID != a.thread.ActiveRunID {
			return false, reasonRunEnded, nil
		}
	case kindTaskStop:
		// A task's stop is pointless once the task ended (or its process).
		var l struct {
			Request struct {
				TaskID string `json:"task_id"`
			} `json:"request"`
		}
		if json.Unmarshal(r.Line, &l) != nil || !a.liveTask(l.Request.TaskID) {
			return false, reasonRunEnded, nil
		}
	case kindRespond:
		req, err := a.store().GetRequest(a.ctx, r.RequestID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return false, "", fmt.Errorf("read request %s: %w", r.RequestID, err)
		}
		if err != nil || req.Status != agent.ReqPending || req.Proc != a.proc {
			return false, reasonRequestClosed, nil
		}
	}
	return true, "", nil
}

// handleSendResult records the runner's answer to a write. An ack (logged and
// written to the process, 12 R1) marks the row sent in a batch of its own; the
// log's written record, when it is applied, then finds nothing left to do.
func (a *actor) handleSendResult(r sendResult) {
	if a.link == nil || r.link != a.link.id {
		return // a write on a connection that is gone: the log settles it
	}
	a.inflight = nil
	a.link.gate.done(r.row.ID)
	switch {
	case r.refused != "":
		if err := a.refuseDispatch(r.row, r.refused); err != nil {
			a.fail(err)
			return
		}
	case r.withheld:
		// The row's process was fenced, or the row cancelled, before the
		// sender reserved it; whoever did that settled the row.
	case r.err == nil:
		a.reachedRunner()
		if _, _, ok := parseModeRow(r.row.ID); ok {
			a.modeSent = r.row.ID
		}
		// Also a row recorded unknown while this write was in flight (a
		// permission change given up on): the acknowledgement proves it sent.
		if err := a.settle([]mark{{row: r.row, state: store.OutboxSent, seq: r.seq}}); err != nil {
			a.fail(err)
			return
		}
	case errors.Is(r.err, runner.ErrStaleProcess), errors.Is(r.err, runner.ErrClosing):
		// ErrClosing: the runner is closing the process (an idle close, or a
		// stop) and refused the line before logging it, so it never reaches
		// the dying process. Like a stale refusal, the log's exit record
		// decides what follows: a turn goes to the next process, a row
		// addressed to this one is settled by its exit (idle.go).
		switch {
		case r.row.Proc != "" && r.row.Proc != a.proc:
			if err := a.settle([]mark{{row: r.row, state: store.OutboxUndeliverable, reason: reasonStale}}); err != nil {
				a.fail(err)
				return
			}
		case r.proc == a.proc:
			// The runner is on another process than the log has shown so
			// far; its start or exit record is on the way and decides.
			a.hold = holdLifecycle
		}
		// Otherwise the log has already shown the change of process: the
		// row waits for the next one.
	case errors.Is(r.err, runner.ErrReadOnly):
		a.detach()
		return
	default:
		a.hold = holdRetry
		a.scheduleRetry()
		return
	}
	a.pump()
}

// ---- failure ----

// fail stops the thread after a store error: no further line is applied, so
// none can be lost or applied twice. The failure is recorded on the thread as
// soon as a commit succeeds; then the actor ends, and the next use starts a
// fresh one that replays the log from the last committed line.
func (a *actor) fail(err error) {
	if a.ctx.Err() != nil {
		return // shutting down: a cancelled call is not a store failure
	}
	if a.broken == nil {
		a.broken = err
		a.dropLink()
	}
	a.recordFailure()
}

func (a *actor) recordFailure() {
	b := a.newBatch()
	b.keepStatus = true
	b.t.Status = agent.ThreadFailed
	b.t.LastError = "Papaya could not save this thread's progress and stopped it; it resumes from the last saved point when used again."
	b.t.LastErrorClass = agent.FailUnknown
	b.putItem(b.notice(noticeID(a.id, "store", a.m.cfg.NewID("n")), b.managerPos(), "warn", b.t.LastError))
	if mc := a.givenUp; mc != nil {
		// The durable record that this change was given up on, and withdrawn
		// from the sender: a fresh actor gives it up again (resumeModeWait,
		// catchUpModeLine) instead of sending it after all.
		b.putItem(b.notice(noticeID(a.id, "mode", mc.id), b.managerPos(), "warn", msgModeTimedOut))
	}
	if a.commit(b) == nil {
		a.finished = true
	}
}

// failStart records that the agent cannot be launched at all (its launch spec
// is refused, or its runner is gone): the run that needed it fails. notReady:
// the machine or the thread must be fixed before an agent can start there,
// which the thread's row says until one does (agent.AttentionNotReady).
func (a *actor) failStart(cause error, notReady bool) {
	b := a.newBatch()
	if err := b.endRun(agent.RunFailed, &agent.Failure{Class: agent.FailStartup, Message: cause.Error()}, nil); err != nil {
		a.fail(err)
		return
	}
	if notReady {
		b.attend(agent.AttentionNotReady, "The agent cannot be started here: "+clip(cause.Error())+".")
	}
	if err := a.commit(b); err != nil {
		a.fail(err)
	}
}

// setOffline stores whether the machine is reachable. The status keeps its
// last value; a subscriber sees both, also after a hub restart.
func (a *actor) setOffline(off bool) {
	if a.thread.Offline == off || a.broken != nil {
		return
	}
	b := a.newBatch()
	b.t.Offline = off
	if err := a.commit(b); err != nil {
		a.fail(err)
	}
}

func streamsOf(ups []agent.Update) []agent.StreamUpdate {
	var out []agent.StreamUpdate
	for _, u := range ups {
		if u.Stream != nil {
			out = append(out, *u.Stream)
		}
	}
	return out
}

// refuseDispatch records a row the hub's dispatch gate refused for reason
// (Config.DispatchGate). It was never reserved, so never written: it is
// undeliverable, never unknown, and final. The thread says so. A refused
// answer leaves its request undeliverable (answered, and the answer never
// reached the agent; agent.ReqUndeliverable), so the card does not claim it
// was delivered. A refused turn never reached the agent: its run ends
// cancelled, and the queue goes on. A row settled meanwhile by a fence or a
// cancel is left as it is.
func (a *actor) refuseDispatch(row store.OutboxEntry, reason string) error {
	if a.broken != nil {
		return nil
	}
	b := a.newBatch()
	if err := b.settleRows([]mark{{row: row, state: store.OutboxUndeliverable, reason: reason, quiet: true}}, nil); err != nil {
		return err
	}
	if len(b.states) == 0 {
		return nil // not pending any more: whoever settled it said so
	}
	what := map[string]string{
		kindTurn: "Your message", kindSteer: "Your message", kindRespond: "Your answer",
		kindInterrupt: "Your stop request", kindTaskStop: "Your stop of a background task", kindSet: "A settings change", kindInit: "The agent's setup",
		// A change made for the active run's turn, which goes with it.
		kindMode: "Your message",
	}[row.Kind]
	if what == "" {
		what = "A line for the agent"
	}
	next := " New commands work again once the machine is verified."
	switch {
	case reason == reasonUntrusted:
	case strings.HasPrefix(reason, reasonAttachPrefix):
		next = " Attach the images again and send it again."
	default:
		next = " Send it again from a device with an active session."
	}
	b.putItem(b.notice(noticeID(a.id, "untrusted", row.ID), b.managerPos(), "warn", what+" was not sent: "+reason+"."+next))
	switch row.Kind {
	case kindTurn, kindSteer, kindRespond, kindMode:
		// A person's message or answer that never left: the row says so
		// until their next message is accepted (decideSend).
		b.attend(agent.AttentionNotSent, what+" was not sent: "+reason+".")
	}
	if row.Kind == kindInterrupt {
		// A stop that never left: the run goes on, so the thread is not
		// stopping, and a later urgent message may ask again.
		for run, id := range a.cancels {
			if id == row.ID {
				delete(a.cancels, run)
			}
		}
		if b.t.Status == agent.ThreadStopping {
			b.t.Status = agent.ThreadRunning
		}
	}
	switch row.Kind {
	case kindRespond:
		req, err := b.getRequest(row.RequestID)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return err
		case req.Status == agent.ReqPending:
			req.Status, req.ResolvedAt = agent.ReqUndeliverable, b.now
			b.putRequest(req)
			b.notePending(req)
		}
	case kindTurn:
		if run, ok := b.runs[b.t.ActiveRunID]; ok && run.UserItemID == userItemID(a.id, row.ID) {
			if err := b.endRun(agent.RunCancelled, nil, nil); err != nil {
				return err
			}
		}
	case kindMode:
		// A permission change made for the active run's turn, refused for
		// the run's authorisation (or the machine). It was never written, so
		// nothing waits for an answer, and the turn, which carries the same
		// authorisation and waited for it, is withdrawn with it: the run
		// ends cancelled and the queue goes on, each run judged on its own.
		if w := b.mode.wait; w != nil && w.id == row.ID {
			b.mode.wait = nil
		}
		if err := b.withdrawActiveTurn(reason); err != nil {
			return err
		}
	}
	return a.commit(b)
}

// withdrawActiveTurn ends the active run cancelled when its turn is still
// pending in the outbox and was never handed to the runner: the turn's row
// is recorded undeliverable for reason, without a notice of its own (the
// caller gives one).
func (b *batch) withdrawActiveTurn(reason string) error {
	run, ok := b.runs[b.t.ActiveRunID]
	if !ok {
		return nil
	}
	rows, err := b.a.store().PendingOutbox(b.a.ctx, b.a.id)
	if err != nil {
		return fmt.Errorf("read outbox: %w", err)
	}
	i := slices.IndexFunc(rows, func(r store.OutboxEntry) bool {
		return r.Kind == kindTurn && run.UserItemID == userItemID(b.a.id, r.ID)
	})
	if i < 0 || b.a.handedToRunner(rows[i].ID) {
		return nil
	}
	if err := b.settleRows([]mark{{row: rows[i], state: store.OutboxUndeliverable, reason: reason, quiet: true}}, nil); err != nil {
		return err
	}
	return b.endRun(agent.RunCancelled, nil, nil)
}
