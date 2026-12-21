package threads

// Switching a thread to another agent, with the conversation handed over
// (docs/chat/19-providers.md 19.8; the T3 Code study in the henry briefs).
//
// Choosing. thread.set with an agent (or account) other than the thread's
// stores the choice (agent.Thread.Switch*) and changes nothing else: the
// running process is never cut off by a picker change. The page shows the
// choice as pending. Choosing the thread's own agent again clears it.
//
// The old process. While a switch is pending the idle close has no wait
// (idle.go): the old process is closed as soon as nothing is open in it.
// A run asked for meanwhile is queued and held (errSwitchHeld): its turn is
// written by the new agent's session, never the old one's.
//
// Switching. Once no process runs and the session has caught up with the
// runner log (canSwitch), one batch of its own (syncSwitch, never a
// command's, so a refused command cannot leave the actor on another agent):
//   - keeps the old agent's native session in the thread's Natives, with the
//     last run it took part in;
//   - takes the new agent's earlier session from Natives when it has one
//     (switching back: it is resumed and gets only the runs it missed), or
//     mints a new one;
//   - sets the thread's agent, account, model and effort, clears the choice,
//     and puts the new adapter and its session in the actor;
//   - starts the held run, whose turn begins with the handoff (handoff
//     item, HandoffItemID).
// After a hub restart the actor is made with the adapter of the stored
// agent. The old process's exit was committed before the switch, so the
// runner log is never replayed from inside it into the new session
// (attachPoint starts at the running process, and none runs).
//
// A new session that never opened (its first turn failed before the agent
// took it) gets the handoff again with the next message: a run carries a
// handoff whenever the thread had other agents and its session has not
// opened yet. The handoff item says whether it reached the agent: completed
// once the run is running, failed with the run's failure otherwise.

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
	ho "github.com/martoast/papaya/internal/threads/handoff"
)

// errSwitchHeld: the run waits for a pending switch of agent.
var errSwitchHeld = errors.New("threads: the run waits for the switch of agent")

// switchPending reports whether the thread has a switch of agent waiting.

func switchPending(t agent.Thread) bool { return t.SwitchAgent != "" }

// modeRefusal is why agent kind (adapter ad) cannot run a thread in mode,
// or "" when it can.
func modeRefusal(ad agent.Adapter, kind, mode string) string {
	switch {
	case mode == agent.ModePlan && !ad.Capabilities().Plans:
		return fmt.Sprintf("plan mode is not available for %s chats; choose another permission mode first.", kind)
	case mode == agent.ModeFull && !ad.Capabilities().LiveModeSwitch:
		return fmt.Sprintf("full access is not available for %s chats yet; lower the permission mode first.", kind)
	}
	return ""
}

// switchMode is the permission mode a thread in mode has with adapter ad: full
// access becomes auto where the agent cannot run it. Most chats run in full
// access, and refusing them kept every one from leaving Claude (found
// 2026-12-21). A switch only ever lowers a mode; the person raises it.
func switchMode(ad agent.Adapter, mode string) string {
	if mode == agent.ModeFull && !ad.Capabilities().LiveModeSwitch {
		return agent.ModeAuto
	}
	return mode
}

// decideSwitch handles the agent and account of a thread.set. It reports
// whether the command is answered (refused) and whether a switch was chosen;
// on a switch, the model and effort of the command are the new agent's and
// are taken here.
func (a *actor) decideSwitch(c cmdMsg, b *batch) (ack agent.Ack, answered, chosen bool) {
	cmd := c.cmd
	kind := b.t.Agent
	if cmd.Agent != nil {
		kind = *cmd.Agent
	}
	account := b.t.Account
	switch {
	case cmd.Account != nil:
		account = *cmd.Account
	case cmd.Agent != nil && kind != b.t.Agent:
		account = "" // another agent on the machine's own sign-in
	}
	// A choice for the chat is its new default (driver.go): a default kept
	// while a message's own driver ran is let go.
	b.t.HomeAgent, b.t.HomeAccount, b.t.HomeModel, b.t.HomeEffort, b.t.SwitchFor = "", "", "", "", ""
	if kind == b.t.Agent && account == b.t.Account {
		// The thread's own agent: a pending choice is withdrawn.
		b.t.SwitchAgent, b.t.SwitchAccount, b.t.SwitchModel, b.t.SwitchEffort = "", "", "", ""
		return agent.Ack{}, false, false
	}
	ad, ok := a.m.cfg.Adapters[kind]
	if !ok {
		return nack(cmd, CodeInvalid, fmt.Sprintf("there is no %q agent on this hub", kind)), true, false
	}
	// The mode the thread will have, this command's own included (it is
	// applied after the agent's choice): its launch would refuse a mode the
	// new agent cannot run (Sol on f05ee6d).
	mode := b.t.PermMode
	if cmd.PermMode != nil {
		mode = *cmd.PermMode
	}
	if msg := modeRefusal(ad, kind, switchMode(ad, mode)); msg != "" {
		return nack(cmd, CodeInvalid, msg), true, false
	}
	if check := a.m.cfg.SwitchCheck; check != nil {
		if msg := check(a.ctx, c.caller, b.t, kind, account); msg != "" {
			return nack(cmd, CodeForbidden, msg), true, false
		}
	}
	b.t.SwitchAgent, b.t.SwitchAccount = kind, account
	b.t.SwitchModel, b.t.SwitchEffort = "", ""
	if cmd.Model != nil && *cmd.Model != "default" {
		b.t.SwitchModel = *cmd.Model
	}
	if cmd.Effort != nil {
		b.t.SwitchEffort = *cmd.Effort
	}
	return agent.Ack{}, false, true
}

// canSwitch reports whether the actor may change agent now: no process
// runs or is being started, and the session knows that for certain.
func (a *actor) canSwitch() bool {
	return a.warm && a.proc == "" && !a.startAsked && a.broken == nil && !a.finished && a.forced == nil &&
		a.inflight == nil && len(a.logged) == 0 && a.thread.ActiveRunID == ""
}

// syncSwitch makes a pending switch once a run waits for it and the old
// process is gone. It runs after everything the actor does.
func (a *actor) syncSwitch() {
	if !(switchPending(a.thread) || a.rotateDue(a.thread)) || a.thread.QueuedCount == 0 || !a.canSwitch() {
		return
	}
	b := a.newBatch()
	if len(b.queued()) == 0 {
		return
	}
	if !switchPending(b.t) {
		a.rotate(b)
		return
	}
	old := b.currentSession()
	kind, account := b.t.SwitchAgent, b.t.SwitchAccount
	ad, ok := a.m.cfg.Adapters[kind]
	why := ""
	switch {
	case !ok:
		why = fmt.Sprintf("The %s agent is no longer on this hub; the chat stays with %s.", kind, b.t.Agent)
	case modeRefusal(ad, kind, switchMode(ad, b.t.PermMode)) != "":
		// The mode changed since the switch was chosen (Sol on 8ff6f8f):
		// the new agent could not be launched in it.
		why = fmt.Sprintf("The switch to %s was not made: %s The chat stays with %s.", kind, modeRefusal(ad, kind, switchMode(ad, b.t.PermMode)), b.t.Agent)
	case b.t.SwitchFor != "":
		// A message's own driver is judged again now (driver.go), for whoever
		// pays for it: an account taken away, or a share withdrawn, while it
		// waited is not used.
		msg := ""
		d := b.runDriver(b.t.SwitchFor)
		if check := a.m.cfg.DriverCheck; check != nil && d != nil {
			payer := cmpOr(d.Payer, b.t.Owner)
			caller := agent.Caller{Login: payer}
			if payer != b.t.Owner {
				caller = agent.Caller{Login: "linked:local:" + payer, AgentOf: "fed:local:share:" + payer, Linked: &agent.LinkedSender{Link: "local", Owner: payer, Person: true}}
			}
			if p, m := check(a.ctx, caller, b.t, agent.Driver{Agent: kind, Account: account, Model: b.t.SwitchModel, Effort: b.t.SwitchEffort}); m != "" {
				msg = m
			} else if p != payer {
				msg = "the account's owner changed."
			}
		} else if check := a.m.cfg.SwitchCheck; check != nil {
			msg = check(a.ctx, agent.Caller{Login: b.t.Owner}, b.t, kind, account)
		}
		if msg != "" {
			why = fmt.Sprintf("The message's own model (%s) could not be used: %s It is answered with the chat's own.", agentLabel(kind, b.t.SwitchModel), msg)
		}
	}
	if why != "" {
		// The choice is dropped and the held runs go to the thread's own
		// agent; a message that asked for it is answered by the default.
		if b.t.SwitchFor != "" {
			if d := b.runDriver(b.t.SwitchFor); d != nil && d.Payer != "" && d.Payer != b.t.Owner {
				// A teammate's own account: their message is cancelled,
				// never answered on the owner's quota.
				if run, ok := b.runs[b.t.SwitchFor]; ok {
					if err := b.dropQueued(run, "not sent: "+why); err != nil {
						a.fail(err)
						return
					}
				}
				why = ""
			} else if err := b.dropDriver(b.t.SwitchFor); err != nil {
				a.fail(err)
				return
			}
		}
		b.t.SwitchFor = ""
		b.t.SwitchAgent, b.t.SwitchAccount, b.t.SwitchModel, b.t.SwitchEffort = "", "", "", ""
		if why != "" {
			b.putItem(b.notice(noticeID(a.id, "switch", a.m.cfg.NewID("n")), b.managerPos(), "warn", why))
		}
		if err := b.startNextQueued(); err != nil {
			a.fail(err)
			return
		}
		a.commitSwitch(b, nil)
		return
	}
	// A teammate's own Claude account runs in a config dir of its own (P1),
	// so it never shares the owner's native session: a handoff instead.
	targetPayer := ""
	if d := b.runDriver(b.t.SwitchFor); b.t.SwitchFor != "" && d != nil && d.Payer != b.t.Owner {
		targetPayer = d.Payer
	}
	sameClaudeSession := kind == agent.KindClaude && b.t.Agent == agent.KindClaude && sharesClaudeConfigDir(b.t.Account, account) &&
		targetPayer == "" && b.t.Payer == ""
	if sameClaudeSession {
		// Claude 1 <-> Claude 2 <-> machine login all share ~/.claude/projects/:
		// resume the exact same native session id with the new token, no handoff.
		b.t.Account = account
		if b.t.SwitchModel != "" {
			b.t.Model = b.t.SwitchModel
		}
		b.t.Effort = b.t.SwitchEffort
		b.t.SwitchAgent, b.t.SwitchAccount, b.t.SwitchModel, b.t.SwitchEffort = "", "", "", ""
	} else {
		natives := b.t.Natives
		if old.ID != "" || old.Opened {
			natives = natives.With(old)
		}
		b.switchFrom = &old
		// An engine that compacted its own context meanwhile changes nothing
		// here: what the returning one missed comes from Papaya's transcript,
		// which is never compacted, so its session is resumed (Alex's review,
		// 2026-12-21; T3 starts fresh).
		if prev, ok := savedSession(natives, kind, account, targetPayer); ok {
			b.t.NativeSessionID, b.t.NativeOpened, b.t.ProjectSeen = prev.ID, true, prev.Seen
			b.resumeAfter = prev.LastRun
			natives = natives.Without(prev.Agent, prev.Account)
		} else {
			b.t.NativeSessionID, b.t.NativeOpened, b.t.ProjectSeen = ad.NewSessionID(), false, ""
		}
		b.t.Natives = natives.Without(kind, account)
		b.t.Agent, b.t.Account = kind, account
		b.t.Model, b.t.Effort = b.t.SwitchModel, b.t.SwitchEffort
		b.t.SwitchAgent, b.t.SwitchAccount, b.t.SwitchModel, b.t.SwitchEffort = "", "", "", ""
		// The context counters were the old agent's; the new one reports
		// its own (Gemini reports none, so they stay empty there).
		b.t.ContextTokens, b.t.ContextWindow = 0, 0
	}
	if mode := switchMode(ad, b.t.PermMode); mode != b.t.PermMode {
		b.t.PermMode = mode
		b.putItem(b.notice(noticeID(a.id, "switchmode", a.m.cfg.NewID("n")), b.managerPos(), "info",
			fmt.Sprintf("%s cannot run in full access, so this chat is in Auto now. After switching back to Claude you can turn full access on again.", agentLabel(kind, ""))))
	}
	// A switch the person chose for the chat makes it the default; one made
	// for a message keeps the default to go back to (driver.go).
	b.t.Payer = ""
	if b.t.SwitchFor == "" {
		b.t.HomeAgent, b.t.HomeAccount, b.t.HomeModel, b.t.HomeEffort = "", "", "", ""
	} else if d := b.runDriver(b.t.SwitchFor); d != nil && d.Payer != b.t.Owner {
		// Run on a teammate's own account: its process closes after the run.
		b.t.Payer = d.Payer
	}
	b.t.SwitchFor = ""
	settleHome(&b.t)
	swap := &adapterSwap{adapter: a.adapter, sess: a.sess}
	a.adapter, a.sess = ad, ad.NewSession(b.t, batchWriter{a})
	if err := b.startNextQueued(); err != nil {
		a.adapter, a.sess = swap.adapter, swap.sess
		a.fail(err)
		return
	}
	a.commitSwitch(b, swap)
}

// sharesClaudeConfigDir reports whether two Claude accounts use the machine's
// default ~/.claude directory (empty machine sign-in or hub:<id> pipe token),
// so switching between them resumes the same native session file without handoff.
func sharesClaudeConfigDir(a, b string) bool {
	isShared := func(acct string) bool {
		if acct == "" || acct == agent.AccountMachine {
			return true
		}
		_, hub := agent.HubAccountID(acct)
		return hub
	}
	return isShared(a) && isShared(b)
}

// currentSession is the loaded engine's native session as it is kept when the
// engine changes: what it has been told, and how far it followed the chat.
func (b *batch) currentSession() agent.NativeSession {
	s := agent.NativeSession{
		Agent: b.t.Agent, Account: b.t.Account, ID: b.t.NativeSessionID, Opened: b.t.NativeOpened,
		Payer: b.t.Payer, Seen: b.t.ProjectSeen, LastRun: b.lowestQueued() - 1,
	}
	// A delta it never received: it still knows only what came before it.
	if h, ok := b.undelivered(); ok && h.Strategy == agent.HandoffDelta {
		s.LastRun = min(s.LastRun, h.After)
	}
	return s
}

// lowestQueued is the lowest ordinal still waiting to run (one past the last
// run when none waits). An urgent message runs before older ones, so the
// next run is not always the lowest.
func (b *batch) lowestQueued() int {
	low, last := 0, 0
	for _, r := range b.runs {
		last = max(last, r.Ordinal)
		if r.Status == agent.RunQueued && (low == 0 || r.Ordinal < low) {
			low = r.Ordinal
		}
	}
	if low == 0 {
		return last + 1
	}
	return low
}

// undelivered is the handoff the loaded engine should have begun with when
// it never reached it: no run since has reached the agent.
func (b *batch) undelivered() (agent.Handoff, bool) {
	var runs []agent.Run
	for _, r := range b.runs {
		if r.Status != agent.RunQueued {
			runs = append(runs, r)
		}
	}
	slices.SortFunc(runs, func(x, y agent.Run) int { return y.Ordinal - x.Ordinal })
	for _, r := range runs {
		// As settleHandoffs judges it.
		if r.StartedAt != 0 || r.Status == agent.RunRunning || r.Status == agent.RunWaiting || r.Status == agent.RunCompleted {
			return agent.Handoff{}, false
		}
		if r.HandoffItemID == "" {
			continue
		}
		it, err := b.getItem(r.HandoffItemID)
		var h agent.Handoff
		if err != nil || json.Unmarshal(it.Payload, &h) != nil {
			return agent.Handoff{}, false
		}
		return h, true
	}
	return agent.Handoff{}, false
}

// savedSession is the session to resume for an engine: its own, or for
// Claude the newest of any account that keeps its sessions in the same place
// (sharesClaudeConfigDir). A session on a teammate's account is theirs alone.
func savedSession(natives agent.NativeList, kind, account, payer string) (agent.NativeSession, bool) {
	var best agent.NativeSession
	found := false
	for _, s := range natives.List() {
		if s.Agent != kind || !s.Opened || s.Broken || s.Payer != payer {
			continue
		}
		if s.Account != account && !(kind == agent.KindClaude && payer == "" && sharesClaudeConfigDir(s.Account, account)) {
			continue
		}
		if !found || s.LastRun > best.LastRun || (s.LastRun == best.LastRun && s.Account == account) {
			best, found = s, true
		}
	}
	return best, found
}

// adapterSwap is what the actor ran with before a switch, to go back to if
// the switch cannot be stored.
type adapterSwap struct {
	adapter agent.Adapter
	sess    agent.Session
}

func (a *actor) commitSwitch(b *batch, swap *adapterSwap) {
	if err := a.commit(b); err != nil {
		if swap != nil {
			a.adapter, a.sess = swap.adapter, swap.sess
		}
		a.fail(fmt.Errorf("switch agent: %w", err))
		return
	}
	a.wantRunner = false
	a.kick()
	a.pump()
}

// composeHandoff puts the handoff text before the person's message.
func composeHandoff(text, message string) string { return ho.Compose(text, message) }

// handoffItemID names the handoff a run begins with.
func handoffItemID(threadID, runID string) string { return threadID + "/handoff:" + runID }

// needsHandoff reports whether run must begin with a handoff: the thread
// has just switched (switchFrom), it had other agents and its session has
// not opened yet, or the handoff it should have had never arrived.
func (b *batch) needsHandoff(run agent.Run) bool {
	if run.HandoffItemID != "" || run.Origin == agent.OriginSelf {
		return false
	}
	if b.switchFrom != nil {
		return true
	}
	if !b.t.NativeOpened && b.t.Natives != "" {
		return true
	}
	_, ok := b.undelivered()
	return ok
}

// addHandoff builds the handoff for run, stores its item just before the
// run's message, and names it on the run.
func (b *batch) addHandoff(run *agent.Run, um agent.UserMessage) error {
	strategy, after := agent.HandoffFull, 0
	switch lost, again := b.undelivered(); {
	case b.switchFrom != nil && !b.rotation && b.t.NativeOpened:
		strategy, after = agent.HandoffDelta, b.resumeAfter
	case b.switchFrom == nil && again:
		// The last one never arrived: the same again, with what has been
		// said since, and the project's brief it carried.
		b.t.ProjectSeen = ""
		if lost.Strategy == agent.HandoffDelta && b.t.NativeOpened {
			strategy, after = agent.HandoffDelta, lost.After
		}
		if lost.Rotation && b.a.m.cfg.RotationSeed != nil {
			b.rotation, b.seed = true, b.a.m.cfg.RotationSeed(b.a.ctx, b.t)
		}
	}
	// A run still waiting is not part of what happened yet.
	past := min(run.Ordinal, b.lowestQueued()) - 1
	state, err := b.chatState(past)
	if err != nil {
		return err
	}
	knew := after // what a delta's agent already has
	window := b.targetWindow()
	capTokens := ho.CapFor(window)
	// A larger handoff carries more of the newest runs in full.
	keep := DigestKeepRecent * capTokens / ho.DefaultCapTokens
	// The older runs go over as a digest and the newer ones in full
	// (digest.go): the chat's own, extended when it lags, or for a delta one
	// of the runs that agent missed.
	digest, digestTo := "", 0
	if strategy == agent.HandoffFull {
		if upTo := past - keep; upTo-b.t.DigestTo >= DigestEvery {
			if err := b.extendDigest(upTo); err != nil {
				return err
			}
		}
		if b.t.DigestTo > 0 && b.t.Digest != "" {
			digest, digestTo = b.t.Digest, b.t.DigestTo
			after = max(0, min(b.t.DigestTo, past-keep))
		}
	} else if upTo := past - keep; upTo-after >= DigestEvery {
		lines, err := b.digestLines(after, upTo)
		if err != nil {
			return err
		}
		digest, digestTo, after = trimDigest(lines, DigestMax), upTo, upTo
	}
	ordinal := map[string]int{}
	label := map[string]string{}
	fromSet := map[string]bool{}
	var from []agent.HandoffEnd
	var fromNames []string
	for _, r := range b.runs {
		if r.Ordinal <= after || r.ID == run.ID || r.Status == agent.RunQueued {
			continue
		}
		ordinal[r.ID] = r.Ordinal
		end := agent.HandoffEnd{Agent: r.Agent, Account: r.Account, Model: r.Model}
		if end.Agent == "" && b.switchFrom != nil {
			// A run from before runs kept their agent: the old one's.
			end = agent.HandoffEnd{Agent: b.switchFrom.Agent, Account: b.switchFrom.Account}
		}
		label[r.ID] = agentLabel(end.Agent, end.Model)
		key := end.Agent + "\x00" + end.Account + "\x00" + end.Model
		if !fromSet[key] && end.Agent != "" && (end.Agent != b.t.Agent || end.Account != b.t.Account) {
			fromSet[key] = true
			from = append(from, end)
			fromNames = append(fromNames, agentLabel(end.Agent, end.Model))
		}
	}
	items, err := b.coveredItems(ordinal)
	if err != nil {
		return err
	}
	msgBytes := len(um.Text)
	for _, at := range um.Attachments {
		if strings.HasPrefix(at.Mime, "image/") {
			msgBytes += ho.ImageBytes
		} else {
			msgBytes += ho.FileBytes
		}
	}
	res := ho.Build(ho.Input{
		ThreadID: b.a.id, From: fromNames, To: agentLabel(b.t.Agent, b.t.Model), Items: items,
		RunOrdinal: ordinal, RunAgent: label, WindowTokens: window, CapTokens: capTokens, MessageBytes: msgBytes,
		ReservedBytes: len(state) + len(digest) + len(b.seed),
	})
	if upTo := past - DigestKeepRecent; strategy == agent.HandoffFull && (len(res.Omitted) > 0 || res.OmittedMore > 0) && upTo > b.t.DigestTo {
		// What is not digested yet would not fit: digest more, and build
		// again from after it.
		if err := b.extendDigest(upTo); err != nil {
			return err
		}
		return b.addHandoff(run, um)
	}
	if digest != "" {
		res.Text = fmt.Sprintf("Earlier in this chat, runs %d to %d, as Papaya's digest (what was asked and finally answered; quoted):\n%s\n", knew+1, digestTo, digest) + res.Text
		res.Bytes = len(res.Text)
	}
	if state != "" {
		res.Text = state + "\n" + res.Text
		res.Bytes = len(res.Text)
	}
	h := agent.Handoff{
		From: from, To: agent.HandoffEnd{Agent: b.t.Agent, Account: b.t.Account, Model: b.t.Model},
		Strategy: strategy, FromRun: res.FromRun, ToRun: res.ToRun, Included: res.Included,
		Omitted: res.Omitted, OmittedMore: res.OmittedMore, Bytes: res.Bytes, Text: res.Text, After: knew,
	}
	if b.rotation {
		h.Rotation = true
		h.Text = rotationText(b.seed, res.Text)
		h.Bytes = len(h.Text)
	}
	payload, err := marshal(h)
	if err != nil {
		return err
	}
	id := handoffItemID(b.a.id, run.ID)
	b.putItem(agent.Item{
		ID: id, ThreadID: b.a.id, RunID: run.ID, Pos: b.managerPos(), Type: agent.ItemHandoff,
		Status: agent.ItemPending, Payload: payload, StartedAt: b.now, UpdatedAt: b.now,
	})
	// The run's message moves after the handoff, so the timeline reads in
	// the order the new agent was given them.
	if msg, err := b.getItem(run.UserItemID); err == nil {
		msg.Pos, msg.UpdatedAt = b.managerPos(), b.now
		b.putItem(msg)
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	run.HandoffItemID = id
	return nil
}

// targetWindow is the context window of the engine a handoff is for: what it
// reported here, else what the same model last reported in another of the
// owner's chats (0: not known).
func (b *batch) targetWindow() int {
	if b.t.ContextWindow > 0 {
		return b.t.ContextWindow
	}
	ts, err := b.a.store().ListThreads(b.a.ctx, store.ThreadFilter{Owners: []string{b.t.Owner}, IncludeSettled: true})
	if err != nil {
		return 0
	}
	window, at := 0, int64(-1)
	for _, t := range ts {
		if t.Agent == b.t.Agent && t.Model == b.t.Model && t.ContextWindow > 0 && t.UpdatedAt > at {
			window, at = t.ContextWindow, t.UpdatedAt
		}
	}
	return window
}

// coveredItems reads the thread's items of the covered runs, oldest first.
func (b *batch) coveredItems(ordinal map[string]int) ([]agent.Item, error) {
	if len(ordinal) == 0 {
		return nil, nil
	}
	lowest := 0
	for _, o := range ordinal {
		if lowest == 0 || o < lowest {
			lowest = o
		}
	}
	var pages [][]agent.Item
	cursor := ""
	for {
		page, next, err := b.a.store().ListItems(b.a.ctx, b.a.id, 200, cursor)
		if err != nil {
			return nil, fmt.Errorf("read items: %w", err)
		}
		pages = append(pages, page)
		// Pages go back in time; once a page is wholly before the covered
		// runs, nothing older is needed.
		older := len(page) > 0
		for _, it := range page {
			if o, ok := b.runOrdinal(it.RunID); !ok || o >= lowest {
				older = false
				break
			}
		}
		if next == "" || older {
			break
		}
		cursor = next
	}
	var out []agent.Item
	for i := len(pages) - 1; i >= 0; i-- {
		for _, it := range pages[i] {
			if _, ok := ordinal[it.RunID]; !ok {
				// What was asked and answered on a linked Papaya belongs to no
				// run; it goes with the runs around it.
				if it.Type != agent.ItemAway || len(out) == 0 {
					continue
				}
			}
			if cur, ok := b.items[it.ID]; ok {
				it = cur
			}
			out = append(out, it)
		}
	}
	return out, nil
}

func (b *batch) runOrdinal(runID string) (int, bool) {
	r, ok := b.runs[runID]
	return r.Ordinal, ok
}

// settleHandoffs marks the handoff of each run in the batch delivered once
// the agent has taken the run, or failed when the run ended first.
func (b *batch) settleHandoffs() error {
	for _, e := range b.order {
		if e.kind != agent.EventRun {
			continue
		}
		run := b.runs[e.id]
		if run.HandoffItemID == "" {
			continue
		}
		it, err := b.getItem(run.HandoffItemID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if it.Status != agent.ItemPending {
			continue
		}
		switch {
		case run.StartedAt != 0 || run.Status == agent.RunRunning || run.Status == agent.RunWaiting || run.Status == agent.RunCompleted:
			it.Status, it.CompletedAt, it.UpdatedAt = agent.ItemCompleted, b.now, b.now
		case run.Status == agent.RunFailed || run.Status == agent.RunInterrupted || run.Status == agent.RunCancelled:
			var h agent.Handoff
			if err := json.Unmarshal(it.Payload, &h); err != nil {
				return fmt.Errorf("handoff item %s: %w", it.ID, err)
			}
			h.Error = "The conversation did not reach the agent; it is handed over again with the next message."
			if run.Failure != nil && run.Failure.Message != "" {
				h.Error = run.Failure.Message + ". " + h.Error
			}
			if it.Payload, err = marshal(h); err != nil {
				return err
			}
			it.Status, it.CompletedAt, it.UpdatedAt = agent.ItemFailed, b.now, b.now
		default:
			continue
		}
		b.putItem(it)
	}
	return nil
}

// agentLabel names an agent and its model for a person and for the new
// agent: "Claude (opus)", "Codex (gpt-6-astra)".
func agentLabel(kind, model string) string {
	name := map[string]string{agent.KindClaude: "Claude", agent.KindCodex: "Codex"}[kind]
	if name == "" && kind != "" {
		name = strings.ToUpper(kind[:1]) + kind[1:]
	}
	if model != "" && model != "default" {
		return name + " (" + model + ")"
	}
	return name
}

// dropDriver takes the driver off run's message: it is answered by the
// chat's default (a driver that can no longer be used).
func (b *batch) dropDriver(runID string) error {
	run, ok := b.runs[runID]
	if !ok {
		return nil
	}
	it, err := b.getItem(run.UserItemID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var um agent.UserMessage
	if err := json.Unmarshal(it.Payload, &um); err != nil {
		return fmt.Errorf("user item %s: %w", it.ID, err)
	}
	if um.Driver == nil {
		return nil
	}
	um.Driver = nil
	if it.Payload, err = marshal(um); err != nil {
		return err
	}
	it.UpdatedAt = b.now
	b.putItem(it)
	return nil
}

// runDriver is the driver run's message asked for, or nil.
func (b *batch) runDriver(runID string) *agent.Driver {
	run, ok := b.runs[runID]
	if !ok {
		return nil
	}
	it, err := b.getItem(run.UserItemID)
	if err != nil {
		return nil
	}
	var um agent.UserMessage
	if json.Unmarshal(it.Payload, &um) != nil {
		return nil
	}
	return um.Driver
}
