package threads

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// needsSession reports whether deciding the command depends on the session
// having replayed the runner log: an answer goes to a request the session
// must know, a model or mode change goes to the agent only if a process is
// running, and a forced stop names the process that runs. Such commands wait
// until the actor has caught up.
func needsSession(cmd agent.ClientCommand) bool {
	return cmd.Type == agent.CmdRequestRespond || isForceStop(cmd) || cmd.Type == agent.CmdTaskStop ||
		(cmd.Type == agent.CmdThreadSet && (cmd.Model != nil || cmd.PermMode != nil))
}

func (a *actor) handleCmd(c cmdMsg) {
	if a.broken != nil {
		a.recordFailure()
		c.reply <- nack(c.cmd, CodeBusy, "the thread stopped after a storage error; retry with the same clientId")
		return
	}
	if !a.warm && needsSession(c.cmd) {
		if len(a.parked) >= maxParked {
			c.reply <- nack(c.cmd, CodeBusy, "the thread is catching up with its agent; retry")
			return
		}
		a.parked = append(a.parked, c)
		// Catching up needs the runner: a wait for it is cut short.
		a.kick()
		return
	}
	c.reply <- a.execute(c)
	if a.wantRunner {
		a.wantRunner = false
		a.kick()
	}
	a.pump()
}

// execute decides a command and records its receipt (12 R1). A repeat is
// found first and answered from its receipt, so it does nothing else even
// when deciding it again would now give another answer (a second "allow"
// finds the request already answered). A command that changes state commits
// its receipt in the same batch as its effects, so the record that it was
// handled exists exactly when its effects do; a refused command has no batch
// and stores its receipt alone. A forced stop too is answered at its
// decision, its receipt in the decision batch (forcestop.go).
func (a *actor) execute(c cmdMsg) agent.Ack {
	cmd := c.cmd
	if !a.m.visible(c.caller, a.thread) {
		return notFound(cmd)
	}
	hash, err := payloadHash(cmd)
	if err != nil {
		return nack(cmd, CodeInvalid, err.Error())
	}
	stored, found, err := a.store().GetReceipt(a.ctx, c.caller.Login, cmd.ClientID)
	if err != nil {
		return nack(cmd, CodeBusy, "could not read the command's receipt: "+err.Error())
	}
	if found {
		return fromReceipt(cmd, stored, hash)
	}
	b := a.newBatch()
	if cmd.Mutates() {
		// The store refuses the batch if the policy moved since the caller
		// was built (12 T7): a revocation that lands while this command
		// waits or is decided cannot be crossed at the commit.
		b.policy = c.caller.Policy
		b.login, b.node = c.caller.Login, c.caller.Node
		// A caller who may approve now may be deciding with that authority
		// (an approval, a raised mode, a send that may run with full access).
		// The session's end is then a commit-boundary deadline: a session
		// that expires by the clock alone between this decision and the
		// commit moves no policy version, so only the store's own clock at
		// the commit can refuse it. MayApprove holds while now is before the
		// expiry, so the last allowed commit is one millisecond before it.
		b.notAfter = notAfterOf(c.caller, b.now)
		// And its commit passes the hub's commit fence (Config.CommitGate),
		// so a policy transition that could not raise the version (a
		// quarantine whose bump failed) still stops it.
		b.gated = true
	}
	if isForceStop(cmd) && !a.foreignLog {
		return a.forceStop(c, b, hash)
	}
	return a.conclude(c, b, hash, a.decide(c, b))
}

// conclude records the decision ack of command c, decided in b: a refusal
// stores its receipt alone, anything else commits b with the receipt.
func (a *actor) conclude(c cmdMsg, b *batch, hash string, ack agent.Ack) agent.Ack {
	cmd := c.cmd
	ack.Type, ack.ClientID = agent.FrameAck, cmd.ClientID
	if ack.Code == CodeBusy {
		return ack // nothing was decided: a retry must be carried out, not answered from a receipt
	}
	rc, err := receiptOf(c, hash, ack, b.now)
	if err != nil {
		return nack(cmd, CodeInvalid, err.Error())
	}
	if !ack.OK {
		return a.refuse(c, rc, ack)
	}
	ack, _ = a.commitWith(c, b, hash, rc, ack)
	return ack
}

// commitDecided commits b, the decision of command c, with the receipt that
// records ack as its answer. It reports whether b was committed; if not, the
// answer to give instead (the forced stop's decision, forcestop.go).
func (a *actor) commitDecided(c cmdMsg, b *batch, hash string, ack agent.Ack) (agent.Ack, bool) {
	ack.Type, ack.ClientID = agent.FrameAck, c.cmd.ClientID
	rc, err := receiptOf(c, hash, ack, b.now)
	if err != nil {
		return nack(c.cmd, CodeInvalid, err.Error()), false
	}
	return a.commitWith(c, b, hash, rc, ack)
}

// commitWith commits b with the receipt rc of answer ack, and maps a refused
// commit to the answer every mutating command gets for it.
func (a *actor) commitWith(c cmdMsg, b *batch, hash string, rc store.Receipt, ack agent.Ack) (agent.Ack, bool) {
	cmd := c.cmd
	b.receipt = &rc
	if err := a.commit(b); err != nil {
		if errors.Is(err, store.ErrExpired) {
			// Refused without a receipt, so the retry, after the person
			// confirms again, is decided afresh.
			return nack(cmd, CodeForbidden, msgExpired), false
		}
		if errors.Is(err, errCommitRefused) {
			// The hub's fence refused it (approvals are paused): nothing was
			// stored, no receipt, so a retry once they resume is decided
			// afresh, and the request stays pending.
			return nack(cmd, CodeForbidden, refusedMsg(err)), false
		}
		if errors.Is(err, store.ErrConflict) {
			return a.afterConflict(c, hash, b.now), false
		}
		// Nothing was stored, the receipt included: a retry with the same
		// clientId is carried out normally.
		return nack(cmd, CodeBusy, "the change could not be saved: "+err.Error()), false
	}
	if len(b.outbox) > 0 {
		a.wantRunner = true // a line for the agent: a wait for the runner is cut short
	}
	return ack, true
}

// payloadHash identifies what a command asks, so a reused clientId with a
// different command is told apart from a retry.
func payloadHash(cmd agent.ClientCommand) (string, error) {
	payload, err := json.Marshal(cmd)
	if err != nil {
		return "", fmt.Errorf("threads: hash command: %w", err)
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:]), nil
}

func receiptOf(c cmdMsg, hash string, ack agent.Ack, now int64) (store.Receipt, error) {
	result, err := json.Marshal(ack)
	if err != nil {
		return store.Receipt{}, fmt.Errorf("threads: encode the result: %w", err)
	}
	return store.Receipt{Principal: c.caller.Login, ClientID: c.cmd.ClientID, PayloadHash: hash, ResultJSON: result, CreatedAt: now}, nil
}

// fromReceipt answers a repeat: the first result for the same command, a
// conflict for a different one under the same clientId.
func fromReceipt(cmd agent.ClientCommand, r store.Receipt, hash string) agent.Ack {
	if r.PayloadHash != hash {
		return nack(cmd, CodeConflict, "this clientId was already used for a different command")
	}
	var first agent.Ack
	if err := json.Unmarshal(r.ResultJSON, &first); err != nil {
		return nack(cmd, CodeBusy, "the stored result of this command is unreadable: "+err.Error())
	}
	return first
}

// refuse stores the receipt of a command that was decided but not carried out.
// If the same command was stored meanwhile (another hub), its answer wins.
func (a *actor) refuse(c cmdMsg, rc store.Receipt, ack agent.Ack) agent.Ack {
	stored, existed, err := a.store().PutReceipt(a.ctx, rc)
	switch {
	case errors.Is(err, store.ErrConflict):
		return nack(c.cmd, CodeConflict, "this clientId was already used for a different command")
	case err != nil:
		return nack(c.cmd, CodeBusy, "could not record the command: "+err.Error())
	case existed:
		return fromReceipt(c.cmd, stored, rc.PayloadHash)
	}
	return ack
}

// afterConflict explains a batch the store refused as contradicting what it
// holds. A receipt stored meanwhile means the same command won a race: its
// answer is returned. A request answered meanwhile makes this answer
// already_answered (12 T6), which is a refusal and gets its own receipt.
func (a *actor) afterConflict(c cmdMsg, hash string, now int64) agent.Ack {
	cmd := c.cmd
	stored, found, err := a.store().GetReceipt(a.ctx, c.caller.Login, cmd.ClientID)
	if err != nil {
		return nack(cmd, CodeBusy, "could not read the command's receipt: "+err.Error())
	}
	if found {
		return fromReceipt(cmd, stored, hash)
	}
	// A revocation committed after the caller was built: the command is
	// refused without a receipt, so a retry with the same clientId is decided
	// again for a caller built afresh.
	if a.m.policyMoved(a.ctx, c.caller) {
		return nack(cmd, CodeForbidden, msgPolicyMoved)
	}
	if cmd.Type == agent.CmdRequestRespond {
		req, err := a.store().GetRequest(a.ctx, cmd.RequestID)
		if err != nil {
			return nack(cmd, CodeBusy, "could not read the request: "+err.Error())
		}
		if req.AnsweredBy != "" || len(req.Answer) > 0 || req.Status != agent.ReqPending {
			ack := alreadyAnswered(cmd, req)
			rc, err := receiptOf(c, hash, ack, now)
			if err != nil {
				return nack(cmd, CodeInvalid, err.Error())
			}
			return a.refuse(c, rc, ack)
		}
	}
	return nack(cmd, CodeConflict, "the change contradicts what is stored; retry")
}

// msgExpired is the refusal of a change decided under a person session that
// ended before it could be saved.
const msgExpired = "your confirmation expired; confirm it is you and try again"

// MsgExpired and MsgPolicyMoved are the refusals a caller may be told as
// they are (they name nothing but the caller's own standing).
const (
	MsgExpired     = msgExpired
	MsgPolicyMoved = msgPolicyMoved
)

// msgPaused is the refusal of a change the hub's commit fence refused:
// approvals are paused install-wide (a quarantine that could not be
// recorded), and nothing that carries a caller's authority commits.
const msgPaused = "approvals are paused; try again"

// errCommitRefused: Config.CommitGate refused a batch; nothing was written.
var errCommitRefused = errors.New("threads: the commit was refused by the policy gate")

// CommitInfo is what Config.CommitGate may learn about the batch it fences,
// from its context (CommitInfoFrom): the thread, and whether the batch
// carries a person session's authority (an outbox row decided with it: an
// answer, a raised mode, a message that may run with full access; or a
// commit deadline taken from the session). A gate that refuses may set
// Refusal: the words the command is refused with instead of msgPaused.
type CommitInfo struct {
	Thread    string
	Authority bool
	Refusal   string
}

type commitInfoKey struct{}

// CommitInfoFrom returns the batch description gatedCommit put in ctx.
func CommitInfoFrom(ctx context.Context) (*CommitInfo, bool) {
	info, ok := ctx.Value(commitInfoKey{}).(*CommitInfo)
	return info, ok
}

// commitRefusedError is errCommitRefused with the gate's words.
type commitRefusedError struct{ msg string }

func (e commitRefusedError) Error() string { return errCommitRefused.Error() + ": " + e.msg }

func (e commitRefusedError) Is(target error) bool { return target == errCommitRefused }

// refusedMsg is what a command refused by the commit gate is told.
func refusedMsg(err error) string {
	var r commitRefusedError
	if errors.As(err, &r) && r.msg != "" {
		return r.msg
	}
	return msgPaused
}

// gatedCommit commits sb for threadID through Config.CommitGate when one is
// set: the gate is taken immediately before CommitBatch and held until it
// returns, so a policy transition is wholly before the commit (and refuses
// it, by the gate or by ExpectPolicy) or wholly after it. The gate and the
// store are given ctx.
func (m *Manager) gatedCommit(ctx context.Context, threadID string, sb store.Batch) ([]agent.Event, error) {
	if g := m.cfg.CommitGate; g != nil {
		info := &CommitInfo{Thread: threadID, Authority: sb.NotAfter != 0}
		for _, o := range sb.Outbox {
			if o.Authority == store.AuthorityPerson {
				info.Authority = true
			}
		}
		release, ok := g(context.WithValue(ctx, commitInfoKey{}, info))
		if !ok {
			if info.Refusal != "" {
				return nil, commitRefusedError{info.Refusal}
			}
			return nil, errCommitRefused
		}
		defer release()
	}
	return m.cfg.Store.CommitBatch(ctx, threadID, sb)
}

// msgPolicyMoved is the refusal of a change whose caller's authority was
// revoked or changed while it was being decided.
const msgPolicyMoved = "your access changed while this was being decided; retry"

// notAfterOf is the commit-boundary deadline of a change caller decides at
// nowMs: one millisecond before its person session ends when it may approve
// (MayApprove holds strictly before the expiry), else none.
func notAfterOf(caller agent.Caller, nowMs int64) int64 {
	if caller.MayApprove(nowMs) {
		return caller.SessionExpiresAt - 1
	}
	return 0
}

// policyMoved reports whether the store's policy version is no longer the
// one c was authorised under. A caller with no version (0) was not
// authorised against one. A failed read answers yes: unknown is refused.
func (m *Manager) policyMoved(ctx context.Context, c agent.Caller) bool {
	if c.Policy == 0 {
		return false
	}
	v, err := m.cfg.Store.PolicyVersion(ctx)
	return err != nil || v != c.Policy
}

func alreadyAnswered(cmd agent.ClientCommand, req agent.Request) agent.Ack {
	ack := nack(cmd, CodeAlreadyAnswered, "this request has already been answered")
	ack.By = req.AnsweredBy
	return ack
}

func (a *actor) decide(c cmdMsg, b *batch) agent.Ack {
	if a.foreignLog && c.cmd.Type != agent.CmdThreadSet && c.cmd.Type != agent.CmdThreadSettle && c.cmd.Type != agent.CmdThreadUnsettle {
		return nack(c.cmd, CodeConflict, msgLogReplaced)
	}
	switch c.cmd.Type {
	case agent.CmdMessageSend:
		return a.decideSend(c, b)
	case agent.CmdRunInterrupt:
		return a.decideInterrupt(c, b)
	case agent.CmdTaskStop:
		return a.decideTaskStop(c, b)
	case agent.CmdRequestRespond:
		return a.decideRespond(c, b)
	case agent.CmdThreadSet:
		return a.decideSet(c, b)
	case agent.CmdThreadSettle, agent.CmdThreadUnsettle:
		return a.decideSettle(c, b)
	case agent.CmdQueueEdit:
		return a.decideQueueEdit(c, b)
	case cmdNote:
		return a.decideNote(c, b)
	}
	return nack(c.cmd, CodeInvalid, c.cmd.Type+" is not a command for Do")
}

const (
	// msgNotQueued answers a queue.edit for a run that is not waiting: it
	// started (or ended, or was removed) before the command was decided.
	msgNotQueued = "this message is no longer waiting: it was already sent to the agent or removed"
	// msgEditNotYours refuses an edit that would put new words under an
	// authorisation the caller does not hold now.
	msgEditNotYours = "only the person who queued this message can change it, from a device with the same rights; remove it and send it again instead"
)

// decideQueueEdit takes a queued message off the queue or replaces its words
// (03 section 3.5). Only a run still queued can be changed: nothing of it has
// been written for the agent (startRun writes its turn), so both are changes
// to the store alone, and a run that started first is refused as a conflict.
//
// Removing is open to whoever may use the thread, like stopping the active
// run. The run ends cancelled, its message is marked removed (and so is not
// shown as one that failed to send), and the queue closes up.
//
// Changing the words keeps the run's place and its attachments. The run still
// starts under the authorisation it was queued with (its decider is written
// once and never changed), so new words are accepted only from that same
// person, holding now at least what the run was queued with; anyone else
// removes it and sends their own.
func (a *actor) decideQueueEdit(c cmdMsg, b *batch) agent.Ack {
	cmd := c.cmd
	run, ok := b.runs[cmd.RunID]
	if !ok {
		return nack(cmd, CodeNotFound, msgNotQueued)
	}
	if run.Status != agent.RunQueued {
		return nack(cmd, CodeConflict, msgNotQueued)
	}
	it, err := b.getItem(run.UserItemID)
	if err != nil {
		return nack(cmd, CodeBusy, err.Error())
	}
	var um agent.UserMessage
	if err := json.Unmarshal(it.Payload, &um); err != nil {
		return nack(cmd, CodeBusy, fmt.Sprintf("user item %s: %v", it.ID, err))
	}
	switch cmd.Op {
	case agent.QueuePromote:
		if c.caller.AgentOf != "" || c.caller.Linked != nil || c.caller.Login != b.t.Owner ||
			run.Decider.Login != c.caller.Login || (run.Decider.Authority == store.AuthorityPerson && !c.caller.MayApprove(b.now)) ||
			!b.canJoin(senderMode(c.caller, b.now)) {
			return nack(cmd, CodeForbidden, "this message must wait for its own turn")
		}
		id, err := b.promote(run, it, um)
		if err != nil {
			return nack(cmd, CodeInvalid, err.Error())
		}
		if err = b.startNextQueued(); err != nil {
			return nack(cmd, CodeBusy, err.Error())
		}
		b.audit = append(b.audit, auditOf(c.caller, a.thread, b.now, cmd.Type+"."+cmd.Op, run.ID))
		return agent.Ack{OK: true, RunID: b.t.ActiveRunID, ItemID: id}
	case agent.QueueCancel:
		um.Removed = true
		it.Status, it.CompletedAt = agent.ItemCancelled, b.now
		run.Status, run.QueuePos, run.CompletedAt = agent.RunCancelled, 0, b.now
		b.putRun(run)
	case agent.QueueEdit:
		if b.t.PermMode == agent.ModeFull && !c.caller.MayApprove(b.now) {
			return nack(cmd, CodeForbidden, "this thread runs with full access: change the message from an enrolled device")
		}
		if um.Sender.Kind != agent.OriginHuman || run.Decider.Login != c.caller.Login ||
			(run.Decider.Authority == store.AuthorityPerson && !c.caller.MayApprove(b.now)) {
			return nack(cmd, CodeForbidden, msgEditNotYours)
		}
		text := strings.TrimRight(cmd.NewText, " \t\r\n")
		if strings.TrimSpace(text) == "" && len(um.Attachments) == 0 {
			return nack(cmd, CodeInvalid, "the message would be empty: remove it instead")
		}
		if text == um.Text {
			return agent.Ack{OK: true, RunID: run.ID, ItemID: it.ID}
		}
		um.Text = text
	default:
		return nack(cmd, CodeInvalid, "moving a queued message is not available yet")
	}
	if it.Payload, err = marshal(um); err != nil {
		return nack(cmd, CodeInvalid, err.Error())
	}
	it.UpdatedAt = b.now
	b.putItem(it)
	// Renumbers the queue; with a run active, as there is whenever one is
	// queued, it starts nothing.
	if err := b.startNextQueued(); err != nil {
		return nack(cmd, CodeBusy, err.Error())
	}
	b.audit = append(b.audit, auditOf(c.caller, a.thread, b.now, cmd.Type+"."+cmd.Op, run.ID))
	return agent.Ack{OK: true, RunID: run.ID, ItemID: it.ID}
}

// decideSend starts a run, queues one, or steers the active run (03 section
// 3.5). The run, its message and the line for the agent are one batch.
func (a *actor) decideSend(c cmdMsg, b *batch) agent.Ack {
	cmd := c.cmd
	// Using a thread that runs with full access is authority-bearing (12 T1):
	// a worker machine, an agent or an expired session may not, and is
	// refused before anything is written.
	// That includes another agent (agent-to-agent messaging): its message
	// to a full-access thread is refused like a worker's.
	// Since "Full everywhere" (Alex, 2026-12-09) another agent may message a
	// full-access thread; its turn runs at the thread's setting.
	fromAgent := c.caller.AgentOf != ""
	if g := b.t.Goal.Decode(); fromAgent && (c.caller.AgentConductor || c.caller.AgentOf == agent.WatcherSender) &&
		g != nil && g.State == agent.GoalPaused && g.PausedBy == "you" {
		// The owner paused this chat's goal: no unattended instruction (a
		// report the Conductor acts on late) starts it again (Sol,
		// goals-d09a899 2). Other agents' messages still reach it.
		return nack(cmd, CodeForbidden, "the person paused this chat's goal; only they can restart it")
	}
	if b.t.PermMode == agent.ModeFull && !fromAgent && !c.caller.MayApprove(b.now) {
		return nack(cmd, CodeForbidden, "this thread runs with full access: send from an enrolled device, or lower the thread's permission mode first")
	}
	sm := senderMode(c.caller, b.now)
	sender := agent.Sender{Kind: agent.OriginHuman, Login: c.caller.Login, Verbatim: c.caller.Verbatim, Composed: c.caller.Composed}
	if c.caller.Via == agent.OriginVoice && !fromAgent {
		sender.Via = agent.OriginVoice
	}
	if fromAgent {
		if c.caller.AgentOf == a.id {
			return nack(cmd, CodeInvalid, "a chat cannot send a message to itself")
		}
		sender = agent.Sender{Kind: agent.OriginAgent, Name: c.caller.AgentName, Machine: c.caller.AgentMachine, Login: c.caller.Login,
			Conductor: c.caller.AgentConductor}
		if l := c.caller.Linked; l != nil {
			// Another person's agent on a linked Papaya: named with that hub
			// and the owner it reports; never a Conductor of this hub.
			sender.Login, sender.Hub, sender.HubOwner, sender.Conductor, sender.Shared = l.Owner, l.Hub, l.HubOwner, false, l.Person
		}
		if q := c.caller.PersonQuote; q != nil && c.caller.Linked == nil && !c.caller.TeamMessage && q.Login == c.caller.Login && q.Login == b.t.Owner && q.ToID == a.id &&
			(c.caller.AgentConductor || q.Via != "decision") &&
			(q.Via != "decision" || (q.Expires != 0 && b.now <= q.Expires)) {
			cp := *q
			sender.Approved = &cp
		}
		if !strings.HasPrefix(c.caller.AgentOf, "tab:") {
			sender.ThreadID = c.caller.AgentOf
		}
	}
	if cmd.Driver != nil {
		d, refused := a.checkDriver(c, b, *cmd.Driver)
		if refused != nil {
			return *refused
		}
		b.driver = d
	}
	b.reply = nil
	if cmd.ReplyTo != "" {
		if sender.Kind != agent.OriginHuman {
			return nack(cmd, CodeInvalid, "only a person replies to one message")
		}
		r, why := b.replyRef(cmd.ReplyTo)
		if r == nil {
			return nack(cmd, CodeInvalid, why)
		}
		b.reply = r
	}
	active := b.t.ActiveRunID
	ack := agent.Ack{OK: true}
	steer := cmd.Mode == agent.SendSteer
	joinOnStart := false
	if !fromAgent && (cmd.Mode == agent.SendAuto || steer) {
		steer = c.caller.Linked == nil && c.caller.Login == b.t.Owner && len(cmd.Attachments) == 0 &&
			b.driver == nil && b.canJoin(sm)
		if sr, ok := a.sess.(agent.SteerReady); steer && ok && !sr.SteerReady() {
			// Keep a durable, editable fallback until the adapter knows the turn ID.
			joinOnStart = true
			steer = false
		}
	}
	if b.driver != nil {
		// A message with its own driver is a turn of its own: it queues.
		steer = false
	}
	urgent := false
	if sr, isSR := a.sess.(agent.SteerReady); steer && active != "" && isSR && !sr.SteerReady() {
		steer = false // the agent cannot take one yet (Codex before its turn is announced): it queues
	}
	if r, ok := b.runs[active]; steer && ok && r.Payer != "" && r.Payer != b.t.Owner {
		// A turn on a teammate's own account (P1): nothing else joins it, so
		// no one spends their quota but them; it queues.
		steer = false
	}
	if r, ok := b.runs[active]; steer && ok && strings.HasPrefix(r.SenderThreadID, agent.LinkedSenderPrefix) {
		// A turn a linked Papaya's message started: its last answer goes to
		// that hub, so nothing of this hub's is steered into it (an answer
		// to it would cross too); it queues.
		steer = false
	}
	if steer && fromAgent && active != "" {
		// An agent's message joins a running turn (Alex, 2026-12-08:
		// messages from the team must reach a working agent) only when the
		// agent kind can take one, no privileged action holds the turn's
		// person authority, and the turn runs no higher than the agent may:
		// its effective mode and the mode its process may be at (an
		// unconfirmed raise counts). Otherwise it queues, as before.
		r, ok := b.runs[active]
		running := higher(effectiveMode(b.t.PermMode, r), a.mode.agent)
		if w := a.mode.wait; w != nil {
			// A raise accepted and not confirmed yet counts as in force
			// (Sol on e2cd0c1). One confirmed after admission cannot lift
			// this turn: the steer lowers its ceiling below.
			running = higher(running, w.target)
		}
		allowed := ok && a.personHolds[active] == 0 && agent.ModeRank(running) <= agent.ModeRank(sm)
		caps := a.adapter.Capabilities()
		if !allowed || !caps.Steer {
			steer = false
		}
		// A kind that cannot take a message mid-turn (Gemini) has its turn
		// interrupted instead, so the message runs next (Alex, 2026-12-08),
		// under the same conditions a steer would join.
		urgent = allowed && !caps.Steer && caps.Interrupt && !a.retiredRunning() && len(cmd.Attachments) == 0
	}
	switch {
	// A retired process gets nothing more: a steer for it becomes the next run.
	case active != "" && steer && !a.retiredRunning() && len(cmd.Attachments) > 0:
		return nack(cmd, CodeInvalid, "attachments cannot be sent into a running turn yet; send the message without steering to queue it")
	case active != "" && steer && !a.retiredRunning():
		itemID, err := b.joinTurn(cmd.Text, sender, sm, b.reply)
		b.reply = nil
		if err != nil {
			return nack(cmd, CodeInvalid, err.Error())
		}
		if fromAgent {
			// The turn carries an agent's words now: it loses the person's
			// authority for good (taint, rebuilt from this item at load),
			// and its ceiling drops to the agent's, so a later raise of the
			// thread's mode cannot lift what runs on the agent's words.
			a.taint(active)

		}
		ack.RunID, ack.ItemID = active, itemID
	case active != "" && urgent:
		// First in the queue, then the running turn is interrupted: the
		// message runs as soon as it stops. A stop that cannot be sent
		// leaves it queued first, as any message.
		runID, itemID, err := b.addUrgentRun(cmd.Text, sender, sm, active)
		if err != nil {
			return nack(cmd, CodeInvalid, err.Error())
		}
		for run := range a.cancels {
			if run != active {
				delete(a.cancels, run) // stops of runs that ended
			}
		}
		if id := a.cancels[active]; id != "" {
			ack.Interrupting = true // that run was asked to stop already: one stop per run
			b.setStopOf(itemID, id)
		} else if reqID := a.m.cfg.NewID("o"); b.write(kindInterrupt, "", func() error { return a.sess.Interrupt(reqID) }) == nil {
			// The stop is staged: its item records the attempt (the outcome
			// is how the run ends).
			if payload, err := marshal(agent.Interrupt{By: sender.Name}); err == nil {
				b.putItem(agent.Item{
					ID: interruptItemID(a.id, reqID), RunID: active, Pos: b.managerPos(), Type: agent.ItemInterrupt,
					Status: agent.ItemCompleted, Payload: payload, StartedAt: b.now, CompletedAt: b.now, UpdatedAt: b.now,
				})
			}
			if a.cancels == nil {
				a.cancels = map[string]string{}
			}
			a.cancels[active] = reqID
			b.setStopOf(itemID, reqID)
			b.t.Status = agent.ThreadStopping
			ack.Interrupting = true
		}
		ack.RunID, ack.ItemID = runID, itemID
	case active != "" || len(b.queued()) > 0:
		// Behind the active run, or behind runs held for a switch of agent
		// (a message's own driver, switch.go): in order, never ahead.
		runID, itemID, err := b.addRun(agent.RunQueued, len(b.queued())+1, cmd.Text, sender, sm, agent.IntentQueued, b.decider())
		if err != nil {
			return nack(cmd, CodeInvalid, err.Error())
		}
		if joinOnStart {
			it := b.items[itemID]
			var msg agent.UserMessage
			if err := json.Unmarshal(it.Payload, &msg); err != nil {
				return nack(cmd, CodeInvalid, err.Error())
			}
			msg.JoinRun = active
			it.Payload, err = marshal(msg)
			if err != nil {
				return nack(cmd, CodeInvalid, err.Error())
			}
			b.putItem(it)
		}
		if refused := a.withAttachments(c, b, itemID); refused != nil {
			return *refused
		}
		ack.RunID, ack.ItemID = runID, itemID
	default:
		runID, itemID, err := b.addRun(agent.RunQueued, 0, cmd.Text, sender, sm, agent.IntentTurn, b.decider())
		if err != nil {
			return nack(cmd, CodeInvalid, err.Error())
		}
		if refused := a.withAttachments(c, b, itemID); refused != nil {
			return *refused
		}
		var refused errDriverRefused
		if err := b.startRun(b.runs[runID]); errors.Is(err, errSwitchHeld) {
			// It waits for the switch of agent to the next agent (switch.go).
			if err := b.startNextQueued(); err != nil {
				return nack(cmd, CodeBusy, err.Error())
			}
		} else if errors.As(err, &refused) {
			return nack(cmd, CodeForbidden, refused.why)
		} else if err != nil {
			return nack(cmd, CodeBusy, err.Error())
		}
		if r := b.runs[runID]; r.Status == agent.RunFailed {
			return nack(cmd, CodeInvalid, r.Failure.Message)
		}
		ack.RunID, ack.ItemID = runID, itemID
	}
	// The first message of a thread nobody named titles it (titleFrom), in
	// this batch, so the title is committed with the message and reaches the
	// sidebar as the thread's update. A later message never changes it; a
	// person's name (thread.set name) is shown before it.
	if r, ok := b.runs[ack.RunID]; ok && r.Ordinal == 1 && r.UserItemID == ack.ItemID &&
		sender.Kind == agent.OriginHuman && b.t.Name == "" && b.t.Title == "" {
		b.t.Title = titleFrom(cmd.Text)
	}
	// A message accepted in the thread answers for one that was not sent:
	// the person has seen it and sent again (agent.AttentionNotSent).
	b.unattend(agent.AttentionNotSent)
	// A message to a settled thread brings it back.
	b.t.SettledAt = 0
	b.audit = append(b.audit, auditOf(c.caller, a.thread, b.now, cmd.Type, ack.RunID))
	return ack
}

// msgSettleBusy refuses to settle a thread that still has work.
const msgSettleBusy = "the thread is working, has messages waiting or a question open: stop it first"

// decideSettle settles or unsettles the thread (agent.Thread.SettledAt). A
// thread is settled only with nothing working, queued or waiting for an
// answer; its agent, idle by then, is closed at once (idle.go). Settling a
// settled thread, or unsettling one that is not, changes nothing and is
// answered ok.
func (a *actor) decideSettle(c cmdMsg, b *batch) agent.Ack {
	cmd := c.cmd
	if cmd.Type == agent.CmdThreadUnsettle {
		b.t.SettledAt = 0
	} else {
		if b.t.ActiveRunID != "" || len(b.queued()) > 0 || b.t.PendingRequestID != "" {
			return nack(cmd, CodeConflict, msgSettleBusy)
		}
		if b.t.SettledAt == 0 {
			b.t.SettledAt = b.now
		}
	}
	b.audit = append(b.audit, auditOf(c.caller, a.thread, b.now, cmd.Type, a.id))
	return agent.Ack{OK: true}
}

// withAttachments decides the attachments of message.send c for its user
// item itemID in b: the item lists them and b claims them. nil when the
// message has none or they are accepted.
func (a *actor) withAttachments(c cmdMsg, b *batch, itemID string) *agent.Ack {
	if len(c.cmd.Attachments) == 0 {
		return nil
	}
	refs, claims, refused := a.attachmentsOf(c, itemID)
	if refused != nil {
		return refused
	}
	if err := b.attachTo(itemID, refs); err != nil {
		ack := nack(c.cmd, CodeInvalid, err.Error())
		return &ack
	}
	b.claims = append(b.claims, claims...)
	return nil
}

// decideInterrupt asks the agent to stop the active run. The run ends when
// the agent reports the turn over; with no run active there is nothing to do.
// A forced stop never comes here: execute hands it to forceStop.
func (a *actor) decideInterrupt(c cmdMsg, b *batch) agent.Ack {
	cmd := c.cmd
	pauseGoalOnStop(b, c.caller)
	active := b.t.ActiveRunID
	if active == "" {
		return agent.Ack{OK: true}
	}
	reqID := a.m.cfg.NewID("o")
	payload, err := marshal(agent.Interrupt{By: c.caller.Login})
	if err != nil {
		return nack(cmd, CodeInvalid, err.Error())
	}
	it := agent.Item{
		ID: interruptItemID(a.id, reqID), RunID: active, Pos: b.managerPos(), Type: agent.ItemInterrupt,
		Status: agent.ItemCompleted, Payload: payload, StartedAt: b.now, CompletedAt: b.now, UpdatedAt: b.now,
	}
	b.putItem(it)
	if err := b.write(kindInterrupt, "", func() error { return a.sess.Interrupt(reqID) }); err != nil {
		return nack(cmd, CodeInvalid, err.Error())
	}
	b.t.Status = agent.ThreadStopping
	b.audit = append(b.audit, auditOf(c.caller, a.thread, b.now, cmd.Type, active))
	return agent.Ack{OK: true, RunID: active, ItemID: it.ID}
}

// decideTaskStop asks the agent's live process to stop one background task
// it listed (Thread.Background). The list changes when the agent reports
// the task ended; a stop it refuses is shown like any refused control.
func (a *actor) decideTaskStop(c cmdMsg, b *batch) agent.Ack {
	cmd := c.cmd
	ts, ok := a.sess.(agent.TaskStopper)
	if !ok || a.proc == "" || a.retiredRunning() {
		return nack(cmd, CodeInvalid, "this agent has no background task that can be stopped")
	}
	if !a.liveTask(cmd.TaskID) {
		return nack(cmd, CodeNotFound, "that background task is not running any more")
	}
	reqID := a.m.cfg.NewID("o")
	if err := b.write(kindTaskStop, "", func() error { return ts.StopTask(reqID, cmd.TaskID) }); err != nil {
		return nack(cmd, CodeInvalid, err.Error())
	}
	b.audit = append(b.audit, auditOf(c.caller, a.thread, b.now, cmd.Type, cmd.TaskID))
	return agent.Ack{OK: true}
}

// liveTask reports whether the live process lists background task id now
// (its session's roster, not a stored copy).
func (a *actor) liveTask(id string) bool {
	br, ok := a.sess.(agent.BackgroundRoster)
	return ok && a.proc != "" && slices.ContainsFunc(br.Background(), func(t agent.BackgroundTask) bool { return t.ID == id })
}

// raisesMode reports whether going from cur to next gives the agent more
// authority (12 T6). Plan has rank 0, so leaving plan mode is a raise.
func raisesMode(cur, next string) bool {
	return agent.ModeRank(next) > agent.ModeRank(cur)
}

// validEffortToken reports whether eff is empty (default) or a short lowercase
// effort identifier such as "none", "minimal", "low", "medium", "high", "xhigh", "max".
func validEffortToken(eff string) bool {
	if eff == "" {
		return true
	}
	if len(eff) > 32 {
		return false
	}
	for i := 0; i < len(eff); i++ {
		c := eff[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isLower {
				return false
			}
		} else if !isLower && !isDigit && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// decideSet changes thread settings. A model or mode change for a running
// agent is sent to it, and the stored value follows only what the agent
// confirms; with no agent running, the next launch uses the stored value.
func (a *actor) decideSet(c cmdMsg, b *batch) agent.Ack {
	cmd := c.cmd
	if c.caller.AgentOf == agent.WatcherSender && (cmd.Goal == nil || !cmd.Goal.BudgetNoticed) {
		// Papaya's watcher records a budget notice and changes nothing else
		// (Sol, goals-b7ef397).
		return nack(cmd, CodeForbidden, "only Papaya's watcher records a budget notice, and nothing else")
	}
	if cmd.Agent != nil || cmd.Account != nil {
		ack, answered, chosen := a.decideSwitch(c, b)
		if answered {
			return ack
		}
		if chosen {
			// The model and effort were the next agent's (switch.go).
			cmd.Model, cmd.Effort = nil, nil
		}
	}
	if b.t.HomeAgent != "" {
		// A message's own driver is loaded now (driver.go): the chat's
		// default is what changes, and the next run goes to it.
		if cmd.Effort != nil {
			eff := strings.TrimSpace(*cmd.Effort)
			if !validEffortToken(eff) {
				return nack(cmd, CodeInvalid, fmt.Sprintf("unknown effort %q", eff))
			}
			b.t.HomeEffort, cmd.Effort = eff, nil
		}
		if cmd.Model != nil {
			b.t.HomeModel, cmd.Model = *cmd.Model, nil
		}
	}
	if cmd.Effort != nil {
		eff := strings.TrimSpace(*cmd.Effort)
		if !validEffortToken(eff) {
			return nack(cmd, CodeInvalid, fmt.Sprintf("unknown effort %q", eff))
		}
		b.t.Effort = eff
	}
	// A retired process is being stopped: the next one is launched with the
	// stored value.
	live := a.proc != "" && !a.retiredRunning()
	caps := a.adapter.Capabilities()
	if cmd.PermMode != nil && *cmd.PermMode != b.t.PermMode && !caps.LiveModeSwitch {
		// An agent kind that cannot be shown to have changed its mode before
		// the next input reaches it (reviews/providers-design-c8c406f.md,
		// ruling 3) keeps the mode its chat was started in.
		return nack(cmd, CodeInvalid, "this chat's permission mode is fixed when it starts; start a new chat to use another")
	}
	if cmd.PermMode != nil && *cmd.PermMode != b.t.PermMode {
		mode := *cmd.PermMode
		if raisesMode(b.t.PermMode, mode) && !c.caller.MayApprove(b.now) {
			return nack(cmd, CodeForbidden, "raising the permission mode needs a person on an enrolled device")
		}
		if live {
			// One change at a time: what the agent confirms must be matched
			// to what was asked (mode.go).
			if a.mode.wait != nil {
				return nack(cmd, CodeBusy, "a permission change is still waiting for the agent to confirm it; try again in a moment")
			}
			// The running message keeps its sender's ceiling: the agent is
			// not raised above it in the middle of that run.
			if run, ok := b.runs[b.t.ActiveRunID]; ok && agent.ModeRank(mode) > agent.ModeRank(ceiling(run)) {
				return nack(cmd, CodeConflict, "the message the agent is working on was sent from a device that may not use "+mode+
					"; raise the mode when it has finished")
			}
			id := modeRowID(a.m.cfg.NewID("o"), modeBySet, mode)
			if err := b.write(kindSet, "", func() error { return a.sess.SetPermissionMode(id, mode) }); err != nil {
				return nack(cmd, CodeInvalid, err.Error())
			}
			b.mode.wait = newModeChange(id, a.proc, b.t.PermMode)
		} else {
			b.t.PermMode = mode
		}
	}
	if cmd.Model != nil && *cmd.Model != b.t.Model {
		model := *cmd.Model
		// An agent kind that takes the model with every turn has nothing to
		// be told now: the next run is pinned to the stored value
		// (agent.TurnInput.Model).
		if live && caps.LiveModelSwitch {
			id := a.m.cfg.NewID("o")
			if err := b.write(kindSet, "", func() error { return a.sess.SetModel(id, model) }); err != nil {
				return nack(cmd, CodeInvalid, err.Error())
			}
		} else {
			b.t.Model = model
		}
	}
	if cmd.Title != nil {
		b.t.Title = *cmd.Title
	}
	project := b.t.ProjectID
	if cmd.ProjectID != nil && *cmd.ProjectID != b.t.ProjectID {
		// Only the person, or their Conductor, files a chat in a project;
		// a project's lead moves a chat in no project into its own, or one
		// of its own out, never a lead and never itself.
		lead := c.caller.AgentProjectLead
		byLead := lead != "" && c.caller.AgentOf != a.id && !b.t.ProjectLead &&
			((b.t.ProjectID == "" && *cmd.ProjectID == lead) || (b.t.ProjectID == lead && *cmd.ProjectID == ""))
		if c.caller.Login != b.t.Owner || (c.caller.AgentOf != "" && !c.caller.AgentConductor && !byLead) {
			return nack(cmd, CodeForbidden, "only the chat's owner, their Conductor, or the project's lead (for a chat in no project, or in its own) may move it")
		}
		if b.t.Conductor && *cmd.ProjectID != "" {
			return nack(cmd, CodeInvalid, "the Conductor runs all your chats; it is not put in a project")
		}
		if *cmd.ProjectID != "" {
			p, err := a.store().GetProject(a.ctx, *cmd.ProjectID)
			if errors.Is(err, store.ErrNotFound) || (err == nil && p.Owner != b.t.Owner) {
				return nack(cmd, CodeNotFound, "no such project")
			}
			if err != nil {
				return nack(cmd, CodeBusy, "could not read the project: "+err.Error())
			}
		}
		project = *cmd.ProjectID
	}
	name := b.t.Name
	if cmd.Name != nil {
		name = *cmd.Name
	}
	if name != "" && (name != b.t.Name || project != b.t.ProjectID) {
		// Names are unique within a project (and among chats in none).
		taken, err := a.nameTaken(b.t.Owner, project, name)
		if err != nil {
			return nack(cmd, CodeBusy, "could not check the name: "+err.Error())
		}
		if taken {
			where := "outside any project"
			if project != "" {
				where = "in that project"
			}
			return nack(cmd, CodeConflict, fmt.Sprintf("there is already an agent named %q %s", name, where))
		}
	}
	b.t.Name = name
	if project != b.t.ProjectID {
		b.t.ProjectID = project
		// A lead that leaves its project is an ordinary chat from then on.
		b.t.ProjectLead = false
	}
	if cmd.ProjectLead != nil && *cmd.ProjectLead != b.t.ProjectLead {
		// Promoting or demoting a project's lead is the person's own call
		// (Alex: switch a lead he no longer wants for one of the others).
		if c.caller.Login != b.t.Owner || c.caller.AgentOf != "" {
			return nack(cmd, CodeForbidden, "only the person makes a chat a project's lead or takes it back")
		}
		if *cmd.ProjectLead {
			if b.t.ProjectID == "" {
				return nack(cmd, CodeInvalid, "put the chat in a project first")
			}
			other, err := a.projectLeadOf(b.t.Owner, b.t.ProjectID)
			if err != nil {
				return nack(cmd, CodeBusy, "could not read the project's chats: "+err.Error())
			}
			if other != "" {
				return nack(cmd, CodeConflict, "the project already has a lead; take that one back first")
			}
		}
		b.t.ProjectLead = *cmd.ProjectLead
	}
	if cmd.Notes != nil {
		// The chat's own agent keeps them (chat_state), nobody else.
		if c.caller.AgentOf != a.id {
			return nack(cmd, CodeForbidden, "only the chat's own agent keeps its notes")
		}
		n := strings.TrimSpace(strings.ReplaceAll(*cmd.Notes, "\x00", ""))
		if len([]rune(n)) > agent.MaxChatNotes {
			return nack(cmd, CodeInvalid, fmt.Sprintf("the notes are at most %d characters", agent.MaxChatNotes))
		}
		b.t.Notes, b.t.NotesTo = n, b.lowestQueued()-1
	}
	if cmd.Goal != nil {
		// Only the chat's owner, or their own Conductor, sets its goal
		// (Sol, goals-9aad0e9 finding 1): not an admin for a teammate, not
		// any other agent.
		watcher := c.caller.AgentOf == agent.WatcherSender
		others := cmd.Model != nil || cmd.Effort != nil || cmd.PermMode != nil || cmd.Title != nil || cmd.Name != nil ||
			cmd.Pinned != nil || cmd.ProjectID != nil || cmd.ProjectLead != nil || cmd.Agent != nil || cmd.Account != nil
		if cmd.Goal.BudgetNoticed != watcher || (watcher && others) {
			// The budget mark is the watcher's alone, and the watcher sets
			// nothing else (Sol, goals-d047e21 1).
			return nack(cmd, CodeForbidden, "only Papaya's watcher records a budget notice, and nothing else")
		}
		ledBy := c.caller.AgentProjectLead != "" && c.caller.AgentProjectLead == b.t.ProjectID && c.caller.AgentOf != a.id
		if c.caller.Login != b.t.Owner || (c.caller.AgentOf != "" && !c.caller.AgentConductor && !watcher && !ledBy) {
			return nack(cmd, CodeForbidden, "only the chat's owner, their Conductor or its project's lead may change its goal")
		}
		prev := b.t.Goal.Decode()
		g, msg := applyGoal(b.t.Goal, *cmd.Goal, c.caller, b.now)
		if msg != "" {
			return nack(cmd, CodeConflict, msg)
		}
		b.t.Goal = g
		// The Conductor marking a goal met earns its scorecard's event, in
		// this very transaction: only the real change to met, once per chat
		// and goal revision (Sol, learning-aee22f0 2).
		if now := g.Decode(); now != nil && now.State == agent.GoalMet && (prev == nil || prev.State != agent.GoalMet) && c.caller.AgentConductor {
			b.scores = append(b.scores, store.Score{Owner: b.t.Owner, Kind: "goal-met", Key: fmt.Sprintf("%s#%d", a.id, now.Rev), At: b.now})
		}
	}
	if cmd.Pinned != nil {
		switch {
		case *cmd.Pinned && b.t.PinnedAt == 0:
			b.t.PinnedAt = b.now
		case !*cmd.Pinned:
			b.t.PinnedAt = 0
		}
	}
	b.audit = append(b.audit, auditOf(c.caller, a.thread, b.now, cmd.Type, a.id))
	return agent.Ack{OK: true}
}

// decideRespond is the decision transaction of 12 T6: the stored request, the
// running process and the caller are checked, then one batch holds the record
// of who answered and what, the check that the request is still undecided and
// belongs to the process it was decided for (ExpectPending, ExpectProc), the
// audit entry, the answer line for the agent and the command's receipt. The
// request written is the stored one with only Answer and AnsweredBy added, so
// what it asks is unchanged. It stays pending until the agent's side of the
// log shows the answer delivered.
func (a *actor) decideRespond(c cmdMsg, b *batch) agent.Ack {
	cmd := c.cmd
	req, err := b.getRequest(cmd.RequestID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && req.ThreadID != a.id) || (cmd.ThreadID != "" && cmd.ThreadID != a.id) {
		return nack(cmd, CodeNotFound, "no such request")
	}
	if err != nil {
		return nack(cmd, CodeBusy, err.Error())
	}
	if req.AnsweredBy != "" || len(req.Answer) > 0 || req.Status == agent.ReqResolved {
		return alreadyAnswered(cmd, req)
	}
	if req.Status != agent.ReqPending {
		return nack(cmd, CodeConflict, "this request is no longer open ("+req.Status+")")
	}
	if req.Proc == "" || req.Proc != a.proc {
		return nack(cmd, CodeConflict, "the agent process that asked has ended")
	}
	if a.retiredRunning() {
		return nack(cmd, CodeConflict, "the agent's process is being stopped and accepts no answers; send a message to continue in a new process")
	}
	if agent.AuthorityBearing(req.Kind) && !c.caller.MayApprove(b.now) {
		return nack(cmd, CodeForbidden, "only a person on an enrolled device may answer this")
	}
	if err := cmd.FitsRequest(req.Kind); err != nil {
		return nack(cmd, CodeInvalid, err.Error())
	}
	resp := agent.Response{Decision: cmd.Decision, Feedback: cmd.Feedback, Answers: cmd.Answers, By: c.caller.Login}
	if err := b.write(kindRespond, req.ID, func() error { return a.sess.Respond(req.ID, req.Proc, resp) }); err != nil {
		return respondRefusal(cmd, req, err)
	}
	if req.Answer, err = marshal(resp); err != nil {
		return nack(cmd, CodeInvalid, err.Error())
	}
	req.AnsweredBy = c.caller.Login
	b.putRequest(req)
	b.expect, b.expProc = append(b.expect, req.ID), req.Proc
	action := "request.answer"
	if cmd.Decision != "" {
		action = "request." + cmd.Decision
	}
	b.audit = append(b.audit, auditOf(c.caller, a.thread, b.now, action, req.ID))
	return agent.Ack{OK: true, RunID: req.RunID, ItemID: req.ItemID}
}

// respondRefusal maps what the session's Respond refused with to the answer
// the person gets. req is the stored request the decision was about.
func respondRefusal(cmd agent.ClientCommand, req agent.Request, err error) agent.Ack {
	switch {
	case errors.Is(err, agent.ErrProcessRetired):
		return nack(cmd, CodeConflict, "the agent broke the approval protocol and its process is being stopped; "+
			"it accepts no answers. Send a message to continue in a new process.")
	case errors.Is(err, agent.ErrRequestClosed) && req.AnsweredBy != "":
		return alreadyAnswered(cmd, req)
	case errors.Is(err, agent.ErrRequestClosed):
		return nack(cmd, CodeConflict, "this request is no longer open")
	}
	return nack(cmd, CodeInvalid, err.Error())
}

// ---- subscriptions ----

// handleSub registers a subscriber at watermark W, the thread's last
// committed sequence (12 R2). The actor is the thread's only writer, so
// nothing can commit between reading W and registering.
func (a *actor) handleSub(r subReq) error {
	if !r.resnap && !a.m.visible(r.caller, a.thread) {
		return ErrNotFound
	}
	if a.broken != nil {
		return fmt.Errorf("threads: the thread stopped after a storage error")
	}
	w := a.thread.LastSeq
	var initial []any
	if r.afterSeq != nil && *r.afterSeq <= w && !r.resnap {
		// Only a complete replay may stand in for a snapshot: a cursor older
		// than what is still kept (pruned) or a gap too large (overflow) gets
		// a snapshot; an empty complete replay means the cursor is current.
		evs, outcome, err := a.store().ListEventsAfter(a.ctx, a.id, *r.afterSeq, 128, 1<<20)
		if err != nil {
			return fmt.Errorf("threads: read events: %w", err)
		}
		if outcome == store.ReplayOK {
			initial = make([]any, 0, len(evs))
			for _, ev := range evs {
				initial = append(initial, eventFrame(ev))
			}
		}
	}
	if initial == nil {
		snapshot := a.store().Snapshot
		if paged, ok := a.store().(interface {
			ChatSnapshot(context.Context, string, int) (store.Snapshot, error)
		}); ok {
			snapshot = paged.ChatSnapshot
		}
		snap, err := snapshot(a.ctx, a.id, 40)
		if err != nil {
			return fmt.Errorf("threads: snapshot: %w", err)
		}
		w = snap.Seq
		initial = []any{agent.SnapshotFrame{
			Type: agent.FrameThreadSnapshot, ThreadID: a.id, Seq: snap.Seq, Thread: snap.Thread,
			Runs: snap.Runs, Items: snap.Items, Requests: snap.Requests, HistoryCursor: snap.HistoryCursor,
		}}
	}
	r.sub.reset(initial, w)
	a.subs[r.sub] = struct{}{}
	return nil
}

func eventFrame(ev agent.Event) agent.EventFrame {
	f := agent.EventFrame{Type: agent.FrameThreadEvent, ThreadID: ev.ThreadID, Seq: ev.Seq}
	f.Event.Kind, f.Event.Payload = ev.Kind, ev.Payload
	return f
}

// publish hands committed events to every subscriber, in commit order.
func (a *actor) publish(evs []agent.Event) {
	for _, ev := range evs {
		f := eventFrame(ev)
		size := len(ev.Payload) + frameOverhead
		for s := range a.subs {
			if !s.push(f, size, false) {
				delete(a.subs, s)
			}
		}
	}
}

// publishStreams sends text still streaming. It is never stored; Rev rises
// per item so a browser can drop a stale frame (12 R2).
func (a *actor) publishStreams(streams []agent.StreamUpdate) {
	for _, st := range streams {
		a.streamRev[st.ItemID]++
		f := agent.StreamFrame{
			Type: agent.FrameThreadStream, ThreadID: a.id, ItemID: st.ItemID, ItemType: st.Type,
			RunID: a.thread.ActiveRunID, Pos: st.Pos, Rev: a.streamRev[st.ItemID], Text: st.Text,
		}
		for s := range a.subs {
			if !s.push(f, len(st.Text)+frameOverhead, true) {
				delete(a.subs, s)
			}
		}
	}
}

// applyGoal is the goal after edit e by caller at now (agent.GoalEdit), or
// why it is refused.
//
// The budget counts only active time: every move out of active stamps when
// it stopped (PausedAt, MetAt), every move back to active moves SetAt on by
// the time it was not active, and a pause turned straight into met first
// takes the pause off (Sol, goals-9aad0e9 finding 4).
func applyGoal(cur agent.GoalJSON, e agent.GoalEdit, caller agent.Caller, now int64) (agent.GoalJSON, string) {
	byAgent := caller.AgentOf != ""
	by := "you"
	if byAgent {
		by = "Conductor"
	}
	old := cur.Decode()
	if old != nil && byAgent && old.State == agent.GoalPaused && old.PausedBy == "you" {
		// The person paused it: no unattended action changes it until they
		// resume it (finding 2).
		return cur, "the person paused this goal; only they can resume or change it"
	}
	if e.Rev != nil && (old == nil || old.Rev != *e.Rev) {
		return cur, "the goal changed since you read it; read the current one first"
	}
	if e.BudgetNoticed {
		if old == nil || e.Rev == nil || *e.Rev != old.Rev {
			return cur, "" // about a goal that is gone: nothing to record
		}
		g := *old
		g.BudgetNoticed = g.Rev
		return agent.EncodeGoal(&g), ""
	}
	if byAgent && e.Clear && e.Rev == nil && old != nil {
		// An unattended clear is about the goal it read (Sol, goals-4a0987a 1).
		return cur, "clearing a goal needs the revision you read (rev)"
	}
	if byAgent && e.State != nil && *e.State == agent.GoalMet && (e.Text != nil || e.Done != nil) {
		// Met is for the goal that was checked, never one this same edit
		// makes (Sol, goals-4a0987a 1).
		return cur, "mark a goal met on its own, with the revision you checked; set a new goal or new criteria separately"
	}
	if e.Summary != nil && (e.State == nil || *e.State != agent.GoalMet || e.Rev == nil || (old != nil && old.State == agent.GoalMet)) {
		// What was done is told once, as the goal becomes met at the
		// revision checked: never added to, or rewritten on, a goal already
		// met (Sol, home-done-72a16bf 2 and bab4be5 2).
		return cur, "a summary is written once, as you mark the goal met with the revision you checked (state met, rev)"
	}
	if e.Clear {
		if old == nil {
			return cur, "" // nothing to clear: nothing changes (Sol)
		}
		return agent.ClearedGoalAt(cur.LastRev(), now), ""
	}
	if e.Text == nil && old == nil {
		return cur, "this chat has no goal to change; give its words to set one"
	}
	if byAgent && e.State != nil && *e.State == agent.GoalMet && e.Rev == nil {
		// Met is about one goal: the one whose criteria were checked
		// (finding 3).
		return cur, "marking a goal met needs the revision you checked (rev, from the report or the overview)"
	}
	var g agent.Goal
	if e.Text != nil {
		// New words: a new goal, from now.
		g = agent.Goal{Text: strings.TrimSpace(*e.Text), State: agent.GoalActive, SetAt: now, Since: now, SetBy: by}
		if old != nil {
			g.Done, g.BudgetMin = old.Done, old.BudgetMin
		}
	} else {
		g = *old
	}
	if e.Done != nil {
		g.Done = strings.TrimSpace(*e.Done)
	}
	if old == nil || e.Text != nil || g.Done != old.Done {
		// What "met" means changed: a new revision, never one used before,
		// not even by a goal cleared since (Sol, goals-d09a899 1). It is
		// the time it began, moved past the old one when the clock did not.
		g.Rev = now
		if last := cur.LastRev(); g.Rev <= last {
			g.Rev = last + 1
		}
		g.Since = now
		if g.State == agent.GoalMet {
			// Met was for the old criteria: the new ones are not checked
			// yet (Sol, goals-d047e21 2). The time it stood met is not
			// charged to the budget (goals-bb72dc3d 1).
			if g.MetAt > 0 {
				g.SetAt += now - g.MetAt
			}
			g.State, g.MetAt, g.Note, g.Summary, g.SummaryBy = agent.GoalActive, 0, "", "", ""
		}
	}
	if e.BudgetMin != nil {
		g.BudgetMin = *e.BudgetMin
	}
	if e.State != nil && *e.State != g.State {
		// Take whatever stopped the clock off first.
		switch g.State {
		case agent.GoalPaused:
			if g.PausedAt > 0 {
				g.SetAt += now - g.PausedAt
			}
		case agent.GoalMet:
			if g.MetAt > 0 {
				g.SetAt += now - g.MetAt
			}
		}
		g.PausedAt, g.MetAt, g.PausedBy = 0, 0, ""
		switch *e.State {
		case agent.GoalPaused:
			g.PausedAt, g.PausedBy = now, by
		case agent.GoalMet:
			g.MetAt = now
		}
		g.State = *e.State
		if e.Note == nil {
			g.Note = ""
		}
		g.Summary, g.SummaryBy = "", "" // a new state: any earlier summary was about another outcome
	}
	if e.Note != nil {
		g.Note = strings.TrimSpace(*e.Note)
	}
	if e.Summary != nil {
		if g.State != agent.GoalMet {
			return cur, "a summary goes with a met goal"
		}
		g.Summary, g.SummaryBy = strings.TrimSpace(*e.Summary), by
	}
	return agent.EncodeGoal(&g), ""
}

// pauseGoalOnStop pauses an active goal when the person stops the chat
// (any stop: normal, forced, or with nothing running): nobody drives it on
// until they resume it.
func pauseGoalOnStop(b *batch, caller agent.Caller) {
	if caller.AgentOf != "" || caller.Login != b.t.Owner {
		return // another person stopping it does not pause the owner's goal
	}
	g := b.t.Goal.Decode()
	switch {
	case g == nil:
		return
	case g.State == agent.GoalActive:
		g.State, g.PausedAt = agent.GoalPaused, b.now
	case g.State == agent.GoalPaused && g.PausedBy != "you":
		// The owner's stop makes a pause the Conductor made theirs, so only
		// they resume it (Sol, goals-d09a899 2).
	default:
		return
	}
	g.PausedBy, g.Note = "you", "paused when you stopped it"
	b.t.Goal = agent.EncodeGoal(g)
}

// nameTaken reports whether another live chat of owner in project ("" for
// none) is called name (case-insensitive).
func (a *actor) nameTaken(owner, project, name string) (bool, error) {
	ts, err := a.store().ListThreads(a.ctx, store.ThreadFilter{Owners: []string{owner}, IncludeSettled: true})
	if err != nil {
		return false, err
	}
	for _, t := range ts {
		if t.ID != a.id && t.ArchivedAt == 0 && t.ProjectID == project && strings.EqualFold(t.Name, name) {
			return true, nil
		}
	}
	return false, nil
}

// projectLeadOf is the live lead chat of owner's project, other than this
// one ("" for none).
func (a *actor) projectLeadOf(owner, project string) (string, error) {
	ts, err := a.store().ListThreads(a.ctx, store.ThreadFilter{Owners: []string{owner}, IncludeSettled: true})
	if err != nil {
		return "", err
	}
	for _, t := range ts {
		if t.ID != a.id && t.ArchivedAt == 0 && t.ProjectLead && t.ProjectID == project {
			return t.ID, nil
		}
	}
	return "", nil
}
