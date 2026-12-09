package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/conductor"
	"github.com/martoast/papaya/internal/store"
)

// The watcher (Alex, 2026-12-09): agents get stuck and nobody notices for
// hours. The hub looks at every person's chats on a tick, with no model
// involved, and when one looks wrong it wakes that person's Conductor with
// a short report, so the Conductor can unblock it, steer it back, or ping
// the person's phone (notify_person). A person with no Conductor gets the
// phone notification directly, and so does a stuck Conductor.
//
// What looks wrong:
//   - waiting: an approval or a question has waited on the person for
//     watchWaitingAfter;
//   - failed / limited: the chat failed, or hit a usage limit;
//   - silent: a turn has been running for watchSilentAfter with nothing new
//     in the chat (a hung command, a password prompt, a dead connection).
//
// Each episode (a chat entering one of these states) is reported once;
// waiting and silent again every watchRepeatAfter while they last. A chat
// already failed when the watcher first sees it is not reported. State lives in memory: after
// a hub restart an episode that is still going is reported once more.

// Thresholds (variables for tests).
var (
	watchWaitingAfter = 5 * time.Minute
	watchSilentAfter  = 20 * time.Minute
	watchRepeatAfter  = 2 * time.Hour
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
	sigWaiting = "waiting"
	sigFailed  = "failed"
	sigLimited = "limited"
	sigSilent  = "silent"
)

// watchSignal is one chat that looks wrong.
type watchSignal struct {
	ChatID, Name, Machine string
	Kind                  string
	For                   time.Duration
	Detail                string
	Self                  bool // the Conductor itself
}

// chatWatch is what the watcher remembers about one chat.
type chatWatch struct {
	state   string
	stateAt time.Time
	seq     int64
	seqAt   time.Time
	// episode and last are, per signal kind, when the episode reported
	// began and when it was last reported.
	episode map[string]time.Time
	last    map[string]time.Time
	seen    bool // seen on the last pass
}

type watcher struct {
	mu    sync.Mutex
	chats map[string]*chatWatch
}

// runWatcher looks at every person's chats on each tick until the Chat
// closes.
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

// watchPass is one look at everyone's chats.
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
	for _, owner := range sortedSet(owners) {
		snap, err := c.conductorSnapshot(ctx, owner)
		if err != nil {
			continue // removed from the team, or chat not ready: nothing to watch
		}
		if sigs := c.sentry.observe(snap.Chats, now); len(sigs) > 0 {
			c.deliverSignals(ctx, s, owner, sigs, now)
		}
	}
	c.sentry.forgetUnseen()
}

// observe records what the chats look like now and returns what to report.
func (w *watcher) observe(chats []conductor.Chat, now time.Time) []watchSignal {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.chats == nil {
		w.chats = map[string]*chatWatch{}
	}
	var out []watchSignal
	for _, ch := range chats {
		cw := w.chats[ch.ID]
		if cw == nil {
			cw = &chatWatch{state: ch.State, stateAt: now, seq: ch.Seq, seqAt: now,
				episode: map[string]time.Time{}, last: map[string]time.Time{}}
			w.chats[ch.ID] = cw
			// A chat already failed when first seen (after a restart, an
			// old chat nobody uses) is not news: only a failure seen
			// happening is reported.
			if k := endState(ch.State); k != "" {
				cw.episode[k], cw.last[k] = now, now
			}
		}
		cw.seen = true
		if cw.state != ch.State {
			cw.state, cw.stateAt = ch.State, now
		}
		if cw.seq != ch.Seq {
			cw.seq, cw.seqAt = ch.Seq, now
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
		if kind == "" {
			continue
		}
		if ep, ok := cw.episode[kind]; ok && ep.Equal(since) && (endState(ch.State) != "" || now.Sub(cw.last[kind]) < watchRepeatAfter) {
			continue // this episode was reported (a failure once, the others not again for a while)
		}
		cw.episode[kind], cw.last[kind] = since, now
		out = append(out, watchSignal{ChatID: ch.ID, Name: ch.Name, Machine: ch.Machine, Kind: kind,
			For: now.Sub(since), Detail: detail, Self: ch.Self})
	}
	return out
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

// forgetUnseen drops chats that were not seen on the pass just made
// (deleted, archived), so the memory does not grow.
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
	if condID != "" && len(self) == 0 && len(others) > 0 {
		if err := c.wakeConductor(ctx, s, owner, condID, others, now); err == nil {
			return
		} else {
			log.Printf("chat: watcher: could not reach the Conductor: %v", err)
		}
	}
	// No Conductor, a Conductor that is itself stuck, or one that could not
	// be reached: the person hears it directly.
	for _, sg := range append(self, others...) {
		title := sg.Name + " " + signalWords(sg)
		c.pushPerson(ctx, owner, pushNote{Title: title, Body: oneLine(sg.Detail, 160), ChatID: sg.ChatID, Tag: "watch:" + sg.ChatID + ":" + sg.Kind})
	}
}

// wakeConductor sends the Conductor the watcher's report as a message from
// Papaya (never the person's): it joins the Conductor's running turn or
// starts one.
func (c *Chat) wakeConductor(ctx context.Context, s *Server, owner, condID string, sigs []watchSignal, now time.Time) error {
	b := peerBackend{s: s}
	sc, err := b.scopeOfOwner(owner)
	if err != nil {
		return err
	}
	caller := agent.Caller{Login: owner, Admin: !sc.member, AgentOf: watcherID, AgentName: watcherName,
		AgentMode: agent.ModeAuto, Policy: sc.policy}
	ack := c.opts.Manager.Do(ctx, caller, agent.ClientCommand{
		Type: agent.CmdMessageSend, ClientID: clientID(), ThreadID: condID, Text: watchReport(sigs, now, c.loc()), Mode: agent.SendSteer,
	})
	if !ack.OK {
		return fmt.Errorf("%s", cmpOr(ack.Error, "the report was not accepted"))
	}
	return nil
}

// watchReport is the Conductor's message: what looks wrong, and what to do.
func watchReport(sigs []watchSignal, now time.Time, loc *time.Location) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Papaya's watcher found chats that may need help (%s):\n", now.In(loc).Format("15:04"))
	for _, sg := range sigs {
		fmt.Fprintf(&sb, "- %q", sg.Name)
		if sg.Machine != "" {
			fmt.Fprintf(&sb, " on %s", sg.Machine)
		}
		fmt.Fprintf(&sb, ": %s", signalWords(sg))
		if d := oneLine(sg.Detail, 240); d != "" {
			fmt.Fprintf(&sb, " (%s)", d)
		}
		sb.WriteString("\n")
	}
	sb.WriteString("Look at each with read_agent and decide. If an agent is stuck, unblock it: send_message a concrete next step, " +
		"or interrupt_agent and then send_message to restart it on the same goal. If it drifted from its goal, steer it back. " +
		"If only the person can fix it (an approval or a question you cannot answer, a usage limit, a machine offline, " +
		"anything outward such as emails or deploys someone else owns), call notify_person with one line: what is wrong and what you already tried. " +
		"If nothing is actually wrong (a long build that is still printing, say), do nothing. Note what you did in your ledger.")
	return sb.String()
}

// signalWords says what a signal is, in a few words.
func signalWords(sg watchSignal) string {
	d := roundDur(sg.For)
	switch sg.Kind {
	case sigWaiting:
		return "has waited on you for " + d
	case sigFailed:
		return "failed"
	case sigLimited:
		return "hit a usage limit"
	case sigSilent:
		return "has been working with nothing new for " + d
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
	if sent == 0 {
		return "not delivered: the person has no device with notifications turned on (they can turn them on in Papaya's settings). Tell them in this chat instead.", nil
	}
	return fmt.Sprintf("sent to %d device(s)", sent), nil
}
