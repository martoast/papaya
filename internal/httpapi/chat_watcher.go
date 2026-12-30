package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/conductor"
	"github.com/martoast/papaya/internal/store"
)

// The watcher (Alex, 2026-12-09): agents get stuck and nobody notices for
// hours. The hub looks at every person's chats and terminal tabs on a short
// tick, with no model involved, and when one looks wrong it wakes that
// person's Conductor with a report that carries what the Conductor needs to
// act at once (the question and its options, the agent's last words), so it
// can unblock the agent, answer for the person within their standing
// rules, steer it back, or ping the person's phone (notify_person). A person
// with no Conductor gets the phone notification directly, and so does a
// stuck Conductor. It has to be fast: detection is plain code, and one
// report carries everything one pass found.
//
// What looks wrong (and "stalled": a chat with a goal that stopped short of
// it, asking nothing, idle with nothing running for watchStalledAfter):
//   - waiting: an approval or a question card has waited on the person for
//     watchWaitingAfter (a chat, or a terminal tab whose agent reports
//     needs-you);
//   - asked: a turn ended on a question asked in plain text, or on a promise
//     to report back with nothing left running, and nothing happened for
//     watchAskedAfter: the chat looks finished, but it waits on someone;
//   - failed / limited: the chat failed, or hit a usage limit;
//   - silent: a turn has been running for watchSilentAfter with nothing new
//     in the chat (a hung command, a password prompt, a dead connection);
//   - offline: the chat's machine has not answered for watchOfflineAfter.
//
// Each episode (a chat entering one of these states) is reported once;
// waiting, silent and offline again every watchRepeatAfter while they last.
// A chat already failed when the watcher first sees it is not reported.
// State lives in memory: after a hub restart an episode that is still going
// is reported once more.
//
// Every watchReviewEvery, a person whose Conductor set goals for working
// chats gets a progress review: those chats, their goals and what they last
// said, for the Conductor to judge whether each is still on course.

// Thresholds (variables for tests).
var (
	watchWaitingAfter = 3 * time.Minute
	watchAskedAfter   = 2 * time.Minute
	watchSilentAfter  = 15 * time.Minute
	watchOfflineAfter = 10 * time.Minute
	watchRepeatAfter  = 2 * time.Hour
	watchReviewEvery  = 30 * time.Minute
	watchStalledAfter = 5 * time.Minute
)

// watcherID marks the watcher as a message sender (agent.Caller.AgentOf,
// agent.Sender.ThreadID): the receiving agent is told it is Papaya, not an
// agent or the person (threads.agentSenderNote).
const (
	watcherID   = agent.WatcherSender
	watcherName = "Papaya watcher"
)

// Signal kinds.
const (
	sigWaiting  = "waiting"
	sigQuestion = "question" // asked in plain text
	sigPromise  = "promise"  // promised to report back, nothing running
	sigFailed   = "failed"
	sigLimited  = "limited"
	sigSilent   = "silent"
	sigOffline  = "offline"
	sigDisk     = "disk"    // the hub's own disk is nearly full
	sigStalled  = "stalled" // has a goal, stopped short of it
	sigClaims   = "claims"  // says its goal is done: check before it is believed
	sigBudget   = "budget"  // ran past its goal's budget
	sigRepeat   = "repeat"  // re-runs the same step with nothing changed
)

// The hub's disk is low below both of these (variables for tests).
var (
	watchDiskMinFree    = uint64(5 << 30) // 5 GiB
	watchDiskMinPercent = 5.0
	// diskFree reports the free and total bytes of the disk holding dir.
	diskFree = statDisk
)

// watchSignal is one chat or tab that looks wrong.
type watchSignal struct {
	ChatID, Name, Machine string
	Tab                   bool // a terminal tab, not a chat
	Kind                  string
	For                   time.Duration
	Detail                string
	Goal                  string // what the Conductor set it to work toward
	GoalDone              string // how to tell it is met
	GoalText, GoalState   string // the goal whatever its state (Goal is set only while it is active)
	GoalRev               int64
	GoalSince             int64 // when the goal's revision began (ms)
	Self                  bool  // the Conductor itself
}

// chatWatch is what the watcher remembers about one chat or tab.
type chatWatch struct {
	state   string
	stateAt time.Time
	seq     int64
	seqAt   time.Time
	offAt   time.Time // when its machine went offline; zero when online
	// repeatAt is when its steps were last read for repeats (chat_repeat.go).
	repeatAt time.Time
	// repeatSent: a repeat was reported since the file change repeatEdit
	// (its item id) was seen; another needs a newer change.
	repeatSent bool
	repeatEdit string
	// repeating: the last read of its steps found one re-run 3+ times with
	// no recorded file change (the overview's REPEATING).
	repeating bool
	// endChecked is the seq whose ending (question, promise) was read.
	endChecked int64
	// episode and last are, per signal kind, when the episode reported
	// began and when it was last reported.
	episode map[string]time.Time
	last    map[string]time.Time
	seen    bool // seen on the last pass
}

type watcher struct {
	mu     sync.Mutex
	chats  map[string]*chatWatch
	review map[string]time.Time // owner -> last progress review
}

// runWatcher looks at everyone's chats on each tick until the Chat closes.
func (c *Chat) runWatcher(s *Server) {
	defer c.bg.Done()
	t := c.opts.NewWatchTicker(c.opts.WatchEvery)
	defer t.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-t.C():
			c.watchPass(c.ctx, s)
		}
	}
}

// watchPass is one look at everyone's chats and tabs.
func (c *Chat) watchPass(ctx context.Context, s *Server) {
	ts, err := c.opts.Store.ListThreads(ctx, store.ThreadFilter{IncludeSettled: true})
	if err != nil {
		log.Printf("chat: watcher: list chats: %v", err)
		return
	}
	owners := map[string]bool{}
	for _, t := range ts {
		if t.Owner != "" && t.ArchivedAt == 0 && t.DeletingAt == 0 {
			owners[t.Owner] = true
		}
	}
	now := c.now()
	c.fireTimers(ctx, s, now)
	c.retryDecisions(ctx, s, now)
	for _, owner := range sortedSet(owners) {
		snap, err := c.conductorSnapshot(ctx, owner)
		if err != nil {
			continue // removed from the team, or chat not ready: nothing to watch
		}
		sigs := c.sentry.observe(snap, now)
		for _, ch := range c.sentry.endings(snap.Chats, now) {
			// Read only for a chat that went quiet after a turn, once per
			// turn: the store, not the agent.
			text, last, at := c.lastAgentWords(ctx, ch.ID)
			if sg, ok := c.sentry.endingAt(ch, text, last, at, now); ok {
				sigs = append(sigs, sg)
			}
		}
		for i, sg := range sigs {
			if sg.Kind == sigWaiting && !sg.Tab {
				if full := c.pendingFull(ctx, sg.ChatID); full != "" {
					sigs[i].Detail = full
				}
			}
		}
		for _, ch := range snap.Chats {
			if sg, ok := c.repeatSignal(ctx, ch, now); ok {
				sigs = append(sigs, sg)
			}
		}
		if sg, ok := c.diskSignal(s, owner, now); ok {
			sigs = append(sigs, sg)
		}
		if len(sigs) > 0 {
			c.deliverSignals(ctx, s, owner, sigs, now)
			c.markBudgetsNoticed(ctx, s, owner, sigs)
		}
		c.maybeReview(ctx, s, owner, snap, now)
	}
	c.sentry.forgetUnseen()
}

// observe records what the chats and tabs look like now and returns what to
// report, except endings (endings, ending).
func (w *watcher) observe(snap conductor.Snapshot, now time.Time) []watchSignal {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.chats == nil {
		w.chats = map[string]*chatWatch{}
	}
	var out []watchSignal
	for _, ch := range snap.Chats {
		cw := w.track(ch.ID, ch.State, ch.Seq, now)
		switch {
		case !ch.Offline:
			cw.offAt = time.Time{}
		case cw.offAt.IsZero():
			cw.offAt = now
		}
		kind, since, detail := "", time.Time{}, ""
		switch ch.State {
		case "needs-you":
			if now.Sub(cw.stateAt) >= watchWaitingAfter {
				kind, since, detail = sigWaiting, cw.stateAt, ch.Question
			}
		case string(agent.ThreadFailed):
			kind, since, detail = sigFailed, cw.stateAt, ch.Failure
		case string(agent.ThreadLimited):
			kind, since, detail = sigLimited, cw.stateAt, ch.Failure
		case "working":
			quiet := cw.seqAt
			if cw.stateAt.After(quiet) {
				quiet = cw.stateAt
			}
			if now.Sub(quiet) >= watchSilentAfter {
				kind, since, detail = sigSilent, quiet, ch.LastAnswer
			}
		}
		if kind == "" && !cw.offAt.IsZero() && now.Sub(cw.offAt) >= watchOfflineAfter && ch.State != "idle" {
			// An idle chat on a machine that is off (a laptop asleep) waits
			// on nothing; one that was working or waiting is stuck.
			kind, since, detail = sigOffline, cw.offAt, ch.Machine
		}
		if ch.Goal != "" && ch.GoalBudgetMin > 0 {
			end := time.UnixMilli(ch.GoalSetAt).Add(time.Duration(ch.GoalBudgetMin) * time.Minute)
			// One notice per goal revision, whatever the deadline or budget
			// does after (Sol, goals-d09a899 3), recorded on the goal once
			// given (markBudgetsNoticed), so a restart does not repeat it.
			key := time.UnixMilli(ch.GoalRev)
			if now.After(end) && ch.GoalBudgetNoticed != ch.GoalRev && cw.due(sigBudget, key, now, true) {
				out = append(out, withGoal(watchSignal{ChatID: ch.ID, Name: ch.Name, Machine: ch.Machine, Kind: sigBudget,
					For: now.Sub(end), Detail: ch.LastAnswer, Self: ch.Self}, ch))
			}
		}
		if kind == "" || !cw.due(kind, since, now, endState(ch.State) != "") {
			continue
		}
		out = append(out, withGoal(watchSignal{ChatID: ch.ID, Name: ch.Name, Machine: ch.Machine, Kind: kind,
			For: now.Sub(since), Detail: detail, Self: ch.Self}, ch))
	}
	for _, tb := range snap.Tabs {
		id := "tab:" + strings.ToLower(tb.Machine+"/"+tb.Name)
		cw := w.track(id, tb.State, 0, now)
		if tb.State != "needs-you" || now.Sub(cw.stateAt) < watchWaitingAfter || !cw.due(sigWaiting, cw.stateAt, now, false) {
			continue
		}
		out = append(out, watchSignal{ChatID: id, Name: tb.Name, Machine: tb.Machine, Tab: true, Kind: sigWaiting,
			For: now.Sub(cw.stateAt), Detail: tb.Message})
	}
	return out
}

// withGoal is sg with ch's goal, whatever its state.
func withGoal(sg watchSignal, ch conductor.Chat) watchSignal {
	sg.Goal, sg.GoalDone, sg.GoalText, sg.GoalState, sg.GoalRev = ch.Goal, ch.GoalDone, ch.GoalText, ch.GoalState, ch.GoalRev
	sg.GoalSince = ch.GoalSince
	return sg
}

// track is the memory of one chat or tab, brought up to date.
func (w *watcher) track(id, state string, seq int64, now time.Time) *chatWatch {
	cw := w.chats[id]
	if cw == nil {
		cw = &chatWatch{state: state, stateAt: now, seq: seq, seqAt: now, endChecked: seq,
			episode: map[string]time.Time{}, last: map[string]time.Time{}}
		w.chats[id] = cw
		// A chat already failed when first seen (after a restart, an old
		// chat nobody uses) is not news: only a failure seen happening is
		// reported. Likewise an ending already there is not read again.
		if k := endState(state); k != "" {
			cw.episode[k], cw.last[k] = now, now
		}
	}
	cw.seen = true
	if cw.state != state {
		cw.state, cw.stateAt = state, now
	}
	if cw.seq != seq {
		cw.seq, cw.seqAt = seq, now
	}
	return cw
}

// due reports whether an episode of kind that began at since is to be
// reported now, and marks it reported: a new episode at once, the same one
// again only after watchRepeatAfter, and never again when once is set.
func (cw *chatWatch) due(kind string, since, now time.Time, once bool) bool {
	if ep, ok := cw.episode[kind]; ok && ep.Equal(since) && (once || now.Sub(cw.last[kind]) < watchRepeatAfter) {
		return false
	}
	cw.episode[kind], cw.last[kind] = since, now
	return true
}

// endings are the idle chats whose last turn ended watchAskedAfter ago with
// nothing since, whose ending has not been read yet.
func (w *watcher) endings(chats []conductor.Chat, now time.Time) []conductor.Chat {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []conductor.Chat
	for _, ch := range chats {
		cw := w.chats[ch.ID]
		if cw == nil || ch.State != "idle" || cw.endChecked == ch.Seq {
			continue
		}
		quiet := cw.seqAt
		if cw.stateAt.After(quiet) {
			quiet = cw.stateAt
		}
		if now.Sub(quiet) >= watchAskedAfter {
			out = append(out, ch)
		}
	}
	return out
}

// ending judges how the turn of ch ended, from the agent's last words (last:
// they are the newest message in the chat), and marks the turn read.
func (w *watcher) ending(ch conductor.Chat, text string, last bool, now time.Time) (watchSignal, bool) {
	return w.endingAt(ch, text, last, 0, now)
}

// endingAt is ending for words written at at (ms; 0: unknown): words older
// than the chat's current goal never claim it is done (Sol, goals-9aad0e9 3).
func (w *watcher) endingAt(ch conductor.Chat, text string, last bool, at int64, now time.Time) (watchSignal, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	cw := w.chats[ch.ID]
	if cw == nil {
		return watchSignal{}, false
	}
	cw.endChecked = ch.Seq
	if !last {
		return watchSignal{}, false
	}
	kind := endingKind(text, ch.Background)
	if kind == "" && ch.Goal != "" && at >= ch.GoalSince && doneRE.MatchString(tail(stripCode(text), 600)) {
		kind = sigClaims // it says it is finished: the Conductor checks first
	}
	if kind == "" && ch.Goal != "" && ch.Background == 0 {
		// Stopped short of its goal, asking nothing: the Conductor drives
		// it on (or clears a goal that is met). Only after a longer quiet
		// than a question, so an agent between steps is not hurried.
		quiet := cw.seqAt
		if cw.stateAt.After(quiet) {
			quiet = cw.stateAt
		}
		if now.Sub(quiet) < watchStalledAfter {
			cw.endChecked = 0 // look again on a later pass
			return watchSignal{}, false
		}
		kind = sigStalled
	}
	if kind == "" {
		return watchSignal{}, false
	}
	since := cw.seqAt
	if !cw.due(kind, since, now, true) {
		return watchSignal{}, false
	}
	return withGoal(watchSignal{ChatID: ch.ID, Name: ch.Name, Machine: ch.Machine, Kind: kind,
		For: now.Sub(since), Detail: tail(text, 700), Self: ch.Self}, ch), true
}

// promiseRE finds a promise to come back later ("I'll let you know when
// training starts", "will report back").
var promiseRE = regexp.MustCompile(`(?i)\b(i'll|i will|will|i'm going to)\b[^.!?\n]{0,60}\b(let you know|report back|tell you|update you|ping you|check back|get back to you|keep you posted|notify you)\b`)

// doneRE finds an agent saying its work is finished.
var doneRE = regexp.MustCompile(`(?i)\b(all done|it'?s done|done\.|finished|completed?|all (\d+ )?(of (the )?)?(tasks|tests|checks)? ?(pass|passed|green)|\d+/\d+ (pass|passed)|100 ?%|goal (is )?met|wrapped up|shipped|ready for (you|review))\b`)

// endingKind is what a turn's last words leave waiting: a question asked in
// plain text, a promise to report back with nothing running in the
// background to keep it, or nothing.
func endingKind(text string, background int) string {
	t := strings.TrimSpace(stripCode(text))
	if t == "" {
		return ""
	}
	end := tail(t, 400)
	if strings.Contains(lastLines(end, 3), "?") {
		return sigQuestion
	}
	if background == 0 && promiseRE.MatchString(end) {
		return sigPromise
	}
	return ""
}

// stripCode drops fenced code blocks, whose question marks ask nothing.
func stripCode(s string) string {
	var out []string
	in := false
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			in = !in
			continue
		}
		if !in {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// lastLines is the last n non-empty lines of s.
func lastLines(s string, n int) string {
	var ls []string
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) != "" {
			ls = append(ls, l)
		}
	}
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return strings.Join(ls, "\n")
}

// tail is the last n runes of s, marked when cut.
func tail(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return "…" + string(r[len(r)-n+1:])
}

// tailBlocks is tail cut at a paragraph boundary, so the markdown it shows
// (a table, a list) never starts in the middle of a row (Alex, 2026-12-18:
// Home showed "…ementary trader discovery |").
func tailBlocks(s string, n int) string {
	t := tail(s, n)
	if !strings.HasPrefix(t, "…") {
		return t
	}
	if i := strings.Index(t, "\n\n"); i >= 0 && strings.TrimSpace(t[i:]) != "" {
		return "…\n\n" + strings.TrimSpace(t[i:])
	}
	return t
}

// lastAgentWords is the newest assistant message of a chat, whether it is
// the newest message of all (nobody wrote after it), and when it was written.
func (c *Chat) lastAgentWords(ctx context.Context, threadID string) (string, bool, int64) {
	var items []agent.Item
	var err error
	if reader, ok := c.opts.Store.(interface {
		RecentDialogue(context.Context, string) ([]agent.Item, error)
	}); ok {
		items, err = reader.RecentDialogue(ctx, threadID)
	} else {
		items, _, err = c.opts.Store.ListItems(ctx, threadID, 40, "")
	}
	if err != nil {
		return "", false, 0
	}
	text, last, at := "", false, int64(0)
	for _, it := range items {
		switch it.Type {
		case agent.ItemUserMessage:
			last = false
		case agent.ItemAssistantMessage:
			var am agent.AssistantMessage
			if json.Unmarshal(it.Payload, &am) == nil && strings.TrimSpace(am.Text) != "" {
				text, last, at = am.Text, true, max(it.CompletedAt, it.StartedAt, it.UpdatedAt)
			}
		}
	}
	return text, last, at
}

// diskSignal reports the hub's own disk nearly full (it runs out, and
// deploys, builds and the database fail: 2026-12-09), to admins, as one
// episode while it lasts.
func (c *Chat) diskSignal(s *Server, owner string, now time.Time) (watchSignal, bool) {
	dir := c.opts.StateDir
	if dir == "" {
		return watchSignal{}, false
	}
	if sc, err := (peerBackend{s: s}).scopeOfOwner(owner); err != nil || sc.member {
		return watchSignal{}, false
	}
	free, total, err := diskFree(dir)
	if err != nil || total == 0 {
		return watchSignal{}, false
	}
	low := free < watchDiskMinFree && float64(free)*100/float64(total) < watchDiskMinPercent*2 ||
		float64(free)*100/float64(total) < watchDiskMinPercent
	c.sentry.mu.Lock()
	defer c.sentry.mu.Unlock()
	if c.sentry.chats == nil {
		c.sentry.chats = map[string]*chatWatch{}
	}
	state := "ok"
	if low {
		state = "low"
	}
	cw := c.sentry.track("disk:"+owner, state, 0, now)
	if !low || !cw.due(sigDisk, cw.stateAt, now, false) {
		return watchSignal{}, false
	}
	return watchSignal{ChatID: "disk:" + owner, Name: "The Papaya hub", Tab: true, Kind: sigDisk,
		Detail: fmt.Sprintf("%.1f GB free of %.0f GB (%.0f%%)", float64(free)/1e9, float64(total)/1e9, float64(free)*100/float64(total))}, true
}

// markBudgetsNoticed records on each goal whose over-budget notice is in
// sigs that it was given (agent.Goal.BudgetNoticed), so the notice is given
// once per revision, across restarts and budget edits (Sol, goals-4a0987a
// 3). The watcher may change nothing else about a goal.
func (c *Chat) markBudgetsNoticed(ctx context.Context, s *Server, owner string, sigs []watchSignal) {
	for _, sg := range sigs {
		if sg.Kind != sigBudget {
			continue
		}
		rev := sg.GoalRev // the revision the notice was about
		sc, err := (peerBackend{s: s}).scopeOfOwner(owner)
		if err != nil {
			return
		}
		caller := agent.Caller{Login: owner, Admin: !sc.member, AgentOf: watcherID, AgentName: watcherName, AgentMode: agent.ModeAuto, Policy: sc.policy}
		ack := c.opts.Manager.Do(ctx, caller, agent.ClientCommand{
			Type: agent.CmdThreadSet, ClientID: clientID(), ThreadID: sg.ChatID, Goal: &agent.GoalEdit{BudgetNoticed: true, Rev: &rev},
		})
		if !ack.OK {
			log.Printf("chat: watcher: budget notice not recorded: %s", ack.Error)
		}
	}
}

// pendingFull is what waits on the person in a chat, whole: every question
// with its options (answer_question takes the question's exact text), or
// the approval asked and its detail.
func (c *Chat) pendingFull(ctx context.Context, threadID string) string {
	t, err := c.opts.Store.GetThread(ctx, threadID)
	if err != nil || t.PendingRequestID == "" {
		return ""
	}
	r, err := c.opts.Store.GetRequest(ctx, t.PendingRequestID)
	if err != nil {
		return ""
	}
	if r.Kind == agent.ReqQuestion {
		var q agent.Question
		if json.Unmarshal(r.Payload, &q) != nil || len(q.Questions) == 0 {
			return "a question card"
		}
		var parts []string
		for _, qs := range q.Questions {
			p := fmt.Sprintf("question card: %q", qs.Question)
			var opts []string
			for _, o := range qs.Options {
				opts = append(opts, fmt.Sprintf("%q", o.Label))
			}
			if len(opts) > 0 {
				p += " options: " + strings.Join(opts, ", ")
			}
			if qs.MultiSelect {
				p += " (several may be picked, comma-separated)"
			}
			parts = append(parts, p)
		}
		return strings.Join(parts, "; ")
	}
	var a agent.Approval
	if json.Unmarshal(r.Payload, &a) == nil && a.Title != "" {
		return "approval: " + a.Title + " " + oneLine(a.Detail, 300)
	}
	return "an approval"
}

// progress is when something new last happened in chat id, as the watcher
// saw it, and whether it is repeating a step with no recorded file change.
func (w *watcher) progress(id string) (lastStep int64, repeating bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	cw := w.chats[id]
	if cw == nil {
		return 0, false
	}
	return cw.seqAt.UnixMilli(), cw.repeating
}

// forgetUnseen drops chats and tabs that were not seen on the pass just made
// (deleted, archived, closed), so the memory does not grow.
func (w *watcher) forgetUnseen() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for id, cw := range w.chats {
		if !cw.seen {
			delete(w.chats, id)
			continue
		}
		cw.seen = false
	}
}

// endState is the signal of a state that stays until someone acts (failed,
// a usage limit): reported once per episode, never repeated.
func endState(state string) string {
	switch state {
	case string(agent.ThreadFailed):
		return sigFailed
	case string(agent.ThreadLimited):
		return sigLimited
	}
	return ""
}

// deliverSignals hands owner's signals to their Conductor, or straight to
// their phone when they have none or the Conductor itself is the problem.
func (c *Chat) deliverSignals(ctx context.Context, s *Server, owner string, sigs []watchSignal, now time.Time) {
	c.noteSignals(ctx, owner, sigs) // the activity feed (chat_activity.go)

	var others, self []watchSignal
	for _, sg := range sigs {
		if sg.Self {
			self = append(self, sg)
		} else {
			others = append(others, sg)
		}
	}
	condID, _ := s.conductorOf(ctx, owner)
	if condID != "" && len(others) > 0 {
		if err := c.wakeConductor(ctx, s, owner, condID, watchReport(others, now, c.loc()), agent.SendSteer); err == nil {
			others = nil
		} else {
			log.Printf("chat: watcher: could not reach the Conductor: %v", err)
		}
	}
	// No Conductor, one that could not be reached, or the Conductor itself
	// (its own question to the person, or it is stuck): the person hears it
	// directly.
	for _, sg := range append(self, others...) {
		title := sg.Name + " " + signalWords(sg)
		n := pushNote{Title: title, Body: oneLine(sg.Detail, 160), Tag: "watch:" + sg.ChatID + ":" + sg.Kind}
		if !sg.Tab {
			n.ChatID = sg.ChatID
		}
		c.pushPerson(ctx, owner, n)
	}
}

// wakeConductor sends the Conductor a message from Papaya's watcher (never
// the person's): with SendSteer it joins the Conductor's running turn or
// starts one.
func (c *Chat) wakeConductor(ctx context.Context, s *Server, owner, condID, text, mode string) error {
	b := peerBackend{s: s}
	sc, err := b.scopeOfOwner(owner)
	if err != nil {
		return err
	}
	caller := agent.Caller{Login: owner, Admin: !sc.member, AgentOf: watcherID, AgentName: watcherName,
		AgentMode: agent.ModeAuto, Policy: sc.policy}
	ack := c.opts.Manager.Do(ctx, caller, agent.ClientCommand{
		Type: agent.CmdMessageSend, ClientID: clientID(), ThreadID: condID, Text: text, Mode: mode,
	})
	if !ack.OK {
		return fmt.Errorf("%s", cmpOr(ack.Error, "the report was not accepted"))
	}
	return nil
}

// watchReport is the Conductor's message: what looks wrong, with what it
// needs to act, and what to do.
func watchReport(sigs []watchSignal, now time.Time, loc *time.Location) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Papaya's watcher found chats that may need help (%s):\n", now.In(loc).Format("15:04"))
	for _, sg := range sigs {
		what := "chat"
		if sg.Tab {
			what = "terminal tab"
		}
		fmt.Fprintf(&sb, "- %s %q", what, sg.Name)
		if sg.Machine != "" {
			fmt.Fprintf(&sb, " on %s", sg.Machine)
		}
		fmt.Fprintf(&sb, ": %s", signalWords(sg))
		switch d := strings.TrimSpace(sg.Detail); {
		case d == "":
		case sg.Kind == sigQuestion || sg.Kind == sigPromise || sg.Kind == sigStalled || sg.Kind == sigClaims:
			fmt.Fprintf(&sb, ". Its last words:\n  > %s", strings.ReplaceAll(d, "\n", "\n  > "))
		default:
			fmt.Fprintf(&sb, " (%s)", oneLine(d, 400))
		}
		sb.WriteString("\n")
		switch {
		case sg.Tab:
		case sg.GoalState == agent.GoalPaused:
			fmt.Fprintf(&sb, "  Its goal is PAUSED (%s): do not drive it on or change the goal; help only with what is asked.\n", oneLine(sg.GoalText, 200))
		case sg.GoalState == agent.GoalMet:
			fmt.Fprintf(&sb, "  Its goal is MET (%s): no more work toward it unless the person asks.\n", oneLine(sg.GoalText, 200))
		case sg.Goal != "":
			fmt.Fprintf(&sb, "  Its goal (rev %d): %s\n", sg.GoalRev, oneLine(sg.Goal, 300))
			if sg.GoalDone != "" {
				fmt.Fprintf(&sb, "  Done when: %s\n", oneLine(sg.GoalDone, 500))
			} else {
				sb.WriteString("  No done criteria: add them (set_goal done) so \"finished\" can be checked.\n")
			}
		default:
			sb.WriteString("  No goal set: work out from the chat what it is driving at (read_agent) and set_goal it.\n")
		}
	}
	sb.WriteString("Keep every agent moving toward its goal; an idle agent is wasted time. Act now, in this order, and be quick: " +
		"(1) A question or a choice between ways forward: decide it yourself, picking what best serves the goal, whenever it can be undone " +
		"(answer_question for a question card, send_message for a question asked in text), and say it was your call. " +
		"Never tell an agent to hold or wait for the person on something you can decide. " +
		"An agent that says it is finished: check every done criterion yourself (read_agent, or ask it for the proof) before believing it; " +
		"unmet, send it back with exactly what is missing; all met, set_goal state met with that rev and the evidence as note, and tell the person in one line. " +
		"Over budget: tell the person in one line how far it got and what is left, and keep it going unless it is stuck. " +
		"Busy is not progressing: an agent re-running what already passed, or spending its time on what its goal does not need, is drifting. " +
		"Ask it what new thing the next run will teach or deliver, and steer it to the next step the goal needs instead of repeating a success. " +
		"(2) An agent stuck, or stopped short of its goal: send_message the concrete next step toward the goal, or interrupt_agent and then send_message to restart it; if its goal looks met, check the done criteria and mark it met (set_goal state met, rev, note = the evidence), then tell the person in one line. " +
		"A promise to report back with nothing running: tell it to set up a real watcher or do the check now. " +
		"(3) Only the person can decide (an approval, a choice your rules do not cover, money, anything outward such as emails or deploys someone else owns, a usage limit, a machine offline): " +
		"notify_person in one line, what is wrong and what you already tried, and tell the agent to carry on with everything else toward its goal meanwhile, never to sit idle. " +
		"Use read_agent only when the lines above are not enough. If nothing is actually wrong, do nothing. " +
		"Keep what you learn: a new rule from the person goes in standing, what you learned about an agent in agent notes (note_agent).")
	return sb.String()
}

// maybeReview sends owner's Conductor a progress review when it is due: the
// working chats it set goals for, what each last said, to judge whether each
// is still on course.
func (c *Chat) maybeReview(ctx context.Context, s *Server, owner string, snap conductor.Snapshot, now time.Time) {
	var due []conductor.Chat
	for _, ch := range snap.Chats {
		if ch.Goal != "" && !ch.Self && (ch.State == "working" || ch.Background > 0) {
			due = append(due, ch)
		}
	}
	if len(due) == 0 {
		return
	}
	c.sentry.mu.Lock()
	if c.sentry.review == nil {
		c.sentry.review = map[string]time.Time{}
	}
	last, seen := c.sentry.review[owner]
	if !seen {
		// The first pass after a start only sets the clock.
		c.sentry.review[owner] = now
	}
	if !seen || now.Sub(last) < watchReviewEvery {
		c.sentry.mu.Unlock()
		return
	}
	c.sentry.review[owner] = now
	c.sentry.mu.Unlock()
	condID, _ := s.conductorOf(ctx, owner)
	if condID == "" {
		return
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Papaya's watcher: progress review (%s). For each chat below, judge from its goal and its last words whether it is on course:\n", now.In(c.loc()).Format("15:04"))
	for _, ch := range due {
		fmt.Fprintf(&sb, "- %q on %s, goal (rev %d): %s", ch.Name, ch.Machine, ch.GoalRev, oneLine(ch.Goal, 300))
		if ch.GoalDone != "" {
			fmt.Fprintf(&sb, "; done when: %s", oneLine(ch.GoalDone, 300))
		}
		if ch.Since > 0 {
			fmt.Fprintf(&sb, "; working for %s", roundDur(now.Sub(time.UnixMilli(ch.Since))))
		}
		if ch.Background > 0 {
			fmt.Fprintf(&sb, "; %d background task(s)", ch.Background)
		}
		if a := oneLine(ch.LastAnswer, 200); a != "" {
			fmt.Fprintf(&sb, "; last said: %s", a)
		}
		if ws, ok := c.recentWork(ctx, ch.ID); ok {
			if w := ws.words(); w != "" {
				fmt.Fprintf(&sb, "\n  Recent work: %s", w)
			}
		}
		sb.WriteString("\n")
	}
	sb.WriteString("Busy is not progressing: compare each chat's recent work with its goal. " +
		"If one drifted (re-running what already passed with nothing changed, busy on something its goal does not need, looping on the same failure, waiting for nothing), read_agent it and steer it back with send_message to the next step its goal needs. " +
		"If a goal looks met, check its done criteria, then set_goal state met with its rev, the evidence as note and what was done and how as summary, and tell the person in one line with notify_person. Otherwise do nothing; do not reply to this report.")
	if err := c.wakeConductor(ctx, s, owner, condID, sb.String(), agent.SendQueue); err != nil {
		log.Printf("chat: watcher: review not delivered: %v", err)
	}
}

// signalWords says what a signal is, in a few words.
func signalWords(sg watchSignal) string {
	d := roundDur(sg.For)
	switch sg.Kind {
	case sigWaiting:
		return "has waited on you for " + d
	case sigQuestion:
		return "asked a question in its reply and has waited " + d
	case sigPromise:
		return "promised to report back, but nothing is running (" + d + " ago)"
	case sigFailed:
		return "failed"
	case sigLimited:
		return "hit a usage limit"
	case sigSilent:
		return "has been working with nothing new for " + d
	case sigOffline:
		return "is on a machine that has been offline for " + d
	case sigDisk:
		return "is nearly out of disk space"
	case sigStalled:
		return "stopped short of its goal and has been idle " + d
	case sigClaims:
		return "says it is finished (check the done criteria before believing it)"
	case sigRepeat:
		return "keeps re-running the same thing with no recorded file change in between"
	case sigBudget:
		return "ran " + d + " past its goal's budget"
	}
	return sg.Kind
}

func roundDur(d time.Duration) string {
	switch {
	case d >= time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	case d >= time.Minute:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	return "under a minute"
}

// oneLine is s on one line, at most n runes.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// loc is the zone the watcher's report gives times in.
func (c *Chat) loc() *time.Location { return time.Local }

// pushNote is a phone notification for a person.
type pushNote struct {
	Title, Body string
	ChatID      string // the chat it opens, if any
	Tag         string // collapses repeats of the same thing
}

// pushPerson sends a phone notification to every device login turned
// notifications on for (Chat.Notify, chat_push.go; ChatOptions.PushHook in
// tests). It reports how many devices it reached.
func (c *Chat) pushPerson(ctx context.Context, login string, n pushNote) int {
	if c.opts.PushHook != nil {
		sent, err := c.opts.PushHook(ctx, login, n.Title, n.Body, n.ChatID, n.Tag)
		if err != nil {
			log.Printf("chat: phone notification not sent: %v", err)
		}
		return sent
	}
	u := "/"
	if n.ChatID != "" {
		u = ThreadURL(n.ChatID)
	}
	sent, err := c.Notify(ctx, login, Notification{Title: n.Title, Body: n.Body, URL: u, Tag: n.Tag})
	switch {
	case errors.Is(err, ErrPushOff):
		log.Printf("chat: no phone notifications on this hub; not sent: %s", n.Title)
	case err != nil:
		log.Printf("chat: phone notification: %v (reached %d device(s))", err, sent)
	}
	return sent
}

// NotifyPerson is the Conductor's notify_person: a phone notification to
// its owner, about one of their own chats when chat names one.
func (b peerBackend) NotifyPerson(ctx context.Context, me agent.Thread, text, chat string) (string, error) {
	if !me.Conductor {
		return "", errNotConductor
	}
	sc, err := b.ownerScope(me)
	if err != nil {
		return "", err
	}
	n := pushNote{Title: "Conductor", Body: oneLine(text, 200), Tag: "conductor"}
	if chat = strings.TrimSpace(chat); chat != "" {
		tg, err := b.resolve(ctx, sc, "chat:"+strings.TrimPrefix(chat, "chat:"))
		if err != nil {
			return "", err
		}
		if tg.chat != nil {
			n.ChatID, n.Tag = tg.chat.ID, "conductor:"+tg.chat.ID
			n.Title = "Conductor · " + chat
		}
	}
	sent := b.s.chat.pushPerson(ctx, me.Owner, n)
	if sent > 0 {
		now := b.s.chat.now()
		_, _ = b.s.chat.opts.Store.AddScore(ctx, me.Owner, "pinged", strconv.FormatInt(now.UnixNano(), 10), now.UnixMilli())
	}
	if sent == 0 {
		return "not delivered: the person has no device with notifications turned on (they can turn them on in Papaya's settings). Tell them in this chat instead.", nil
	}
	return fmt.Sprintf("sent to %d device(s)", sent), nil
}
