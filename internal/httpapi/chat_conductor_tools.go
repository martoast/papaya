package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/conductor"
	"github.com/martoast/papaya/internal/hub"
	"github.com/martoast/papaya/internal/peers"
	"github.com/martoast/papaya/internal/store"
)

// The Conductor's own tools, the hub's end (peers.ConductorBackend): the
// overview, the ledger and watch_agent. peers answers them for a conductor
// thread only; each method checks that again.

var _ peers.ConductorBackend = peerBackend{}

var errNotConductor = errors.New("only the Conductor has this tool")

func (b peerBackend) Overview(ctx context.Context, me agent.Thread, since int64) (string, int64, error) {
	if !me.Conductor {
		return "", 0, errNotConductor
	}
	if _, err := b.ownerScope(me); err != nil {
		return "", 0, err
	}
	text, v := b.s.chat.Diff(ctx, me.Owner, since)
	return text, v, nil
}

func (b peerBackend) LedgerGet(ctx context.Context, me agent.Thread) (string, error) {
	if !me.Conductor {
		return "", errNotConductor
	}
	l, err := b.s.chat.ledger(ctx, me.Owner)
	if err != nil {
		return "", err
	}
	out, _ := json.MarshalIndent(l, "", "  ")
	return string(out), nil
}

func (b peerBackend) LedgerSet(ctx context.Context, me agent.Thread, raw json.RawMessage) (string, error) {
	if !me.Conductor {
		return "", errNotConductor
	}
	var l conductor.Ledger
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		return "", fmt.Errorf("invalid arguments: %v", err)
	}
	body, err := l.Encode()
	if err != nil {
		return "", err
	}
	if err := b.s.chat.opts.Store.PutLedger(ctx, me.Owner, body, b.s.chat.now().UnixMilli()); err != nil {
		return "", errors.New("could not keep the ledger")
	}
	return "ledger saved (" + fmt.Sprint(len(body)) + " bytes)", nil
}

// ledger is owner's ledger; an empty one when there is none yet.
func (c *Chat) ledger(ctx context.Context, owner string) (conductor.Ledger, error) {
	body, _, err := c.opts.Store.GetLedger(ctx, owner)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return conductor.Ledger{}, errors.New("could not read the ledger")
	}
	l, perr := conductor.ParseLedger(body)
	if perr != nil {
		return conductor.ParseLedger("")
	}
	return l, nil
}

// ConductorSeed is what a Conductor starting a fresh session is given
// (rotation, threads.Config.RotationSeed): its ledger and the overview.
func (c *Chat) ConductorSeed(ctx context.Context, t agent.Thread) string {
	l, _ := c.ledger(ctx, t.Owner)
	ov, _ := c.Overview(ctx, t.Owner)
	return "Your ledger (kept by Papaya; keep it current with ledger_set):\n" + l.Text() + "\n\n" + ov
}

// ---- watch_agent ----

// watchTick is how often a watch looks (a variable for tests).
var watchTick = 2 * time.Second

const (
	watchLifetime = 24 * time.Hour
	maxWatches    = 16
	// watchAnswerRunes caps the answer a notice quotes.
	watchAnswerRunes = 2000
)

// watches are the live watch_agent watches, per Conductor thread.
type watches struct {
	mu  sync.Mutex
	set map[string]map[string]context.CancelFunc // conductor id -> watch key -> stop
}

func (b peerBackend) Watch(ctx context.Context, me agent.Thread, name, runID string) (string, error) {
	if !me.Conductor {
		return "", errNotConductor
	}
	sc, err := b.ownerScope(me)
	if err != nil {
		return "", err
	}
	tg, err := b.resolve(ctx, sc, name)
	if err != nil {
		return "", err
	}
	c := b.s.chat
	var key, about string
	switch {
	case tg.tab != nil:
		about = tg.tab.View().Name
		key = "tab:" + tg.tab.ID
	default:
		t := *tg.chat
		if t.ID == me.ID {
			return "", errors.New("the Conductor cannot watch itself")
		}
		about = peers.ThreadName(t)
		if runID == "" {
			runID = t.ActiveRunID
		}
		if runID == "" && chatState(t) != "needs-you" {
			return fmt.Sprintf("%s is %s now, with no run to watch; the overview shows it.", about, chatState(t)), nil
		}
		if runID != "" {
			r, err := c.opts.Store.GetRun(ctx, runID)
			if err != nil || r.ThreadID != t.ID {
				return "", errors.New("that run is not this chat's")
			}
		}
		key = "chat:" + t.ID + "/" + runID
	}
	c.watch.mu.Lock()
	if c.watch.set == nil {
		c.watch.set = map[string]map[string]context.CancelFunc{}
	}
	mine := c.watch.set[me.ID]
	if mine == nil {
		mine = map[string]context.CancelFunc{}
		c.watch.set[me.ID] = mine
	}
	if _, ok := mine[key]; ok {
		c.watch.mu.Unlock()
		return "already watching " + about, nil
	}
	if len(mine) >= maxWatches {
		c.watch.mu.Unlock()
		return "", fmt.Errorf("at most %d watches at once; some must end first", maxWatches)
	}
	wctx, cancel := context.WithTimeout(c.ctx, watchLifetime)
	mine[key] = cancel
	c.watch.mu.Unlock()

	c.bg.Add(1)
	go func() {
		defer c.bg.Done()
		defer func() {
			cancel()
			c.watch.mu.Lock()
			delete(c.watch.set[me.ID], key)
			c.watch.mu.Unlock()
		}()
		var kind, text string
		if tg.tab != nil {
			kind, text = b.watchTab(wctx, tg.tab)
		} else {
			kind, text = b.watchChat(wctx, tg.chat.ID, runID)
		}
		if kind == "" {
			return // the hub is closing, or 24 hours passed
		}
		b.s.chat.conductorNotice(context.WithoutCancel(wctx), me, about, kind, text)
	}()
	what := "its run ends"
	if tg.tab != nil {
		what = "it stops working"
	}
	return fmt.Sprintf("watching %s: you will get a Papaya notice here when %s or it waits on the person.", about, what), nil
}

// watchChat waits until the run ends or the chat waits on the person, and
// says which ("done", "failed", "waiting") with the words of the notice.
// "" when ctx ends first.
func (b peerBackend) watchChat(ctx context.Context, threadID, runID string) (kind, text string) {
	st := b.s.chat.opts.Store
	tick := time.NewTicker(watchTick)
	defer tick.Stop()
	for {
		t, err := st.GetThread(ctx, threadID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return "failed", "the chat was deleted"
		case err != nil:
		case t.PendingRequestID != "":
			return "waiting", b.s.chat.pendingWords(ctx, t)
		case runID != "":
			if r, err := st.GetRun(ctx, runID); err == nil && runEnded(r.Status) {
				ans := clipRunes(b.lastAnswer(ctx, threadID, runID), watchAnswerRunes)
				if r.Status == agent.RunCompleted {
					return "done", ans
				}
				why := string(r.Status)
				if r.Failure != nil && r.Failure.Message != "" {
					why += ": " + r.Failure.Message
				}
				return "failed", strings.TrimSpace(why + "\n" + ans)
			}
		case chatState(t) != "working":
			return "done", clipRunes(t.LastLine, watchAnswerRunes)
		}
		select {
		case <-ctx.Done():
			return "", ""
		case <-tick.C:
		}
	}
}

// watchTab waits until the tab's agent stops working.
func (b peerBackend) watchTab(ctx context.Context, sess *hub.Session) (kind, text string) {
	tick := time.NewTicker(watchTick)
	defer tick.Stop()
	for {
		switch st, msg := sess.AgentStatus(); {
		case st == "needs-you":
			return "waiting", msg
		case st != "" && st != "working":
			return "done", msg
		case sess.View().State == hub.StateClosed:
			return "failed", "the tab was closed"
		}
		select {
		case <-ctx.Done():
			return "", ""
		case <-tick.C:
		}
	}
}

// conductorNotice tells the Conductor me what a watch saw (a message from
// Papaya itself, origin wake, queued after its current turn) and its
// person's open pages (conductor.notice).
func (c *Chat) conductorNotice(ctx context.Context, me agent.Thread, about, kind, text string) {
	verb := map[string]string{"done": "finished", "waiting": "is waiting on the person", "failed": "stopped"}[kind]
	msg := fmt.Sprintf("watch_agent: %s %s.", about, verb)
	if strings.TrimSpace(text) != "" {
		msg += "\n\n" + text
	}
	c.SendToOwner(me.Owner, me.ID, map[string]any{"type": "conductor.notice", "threadId": me.ID, "about": about, "kind": kind, "text": clipRunes(text, 300)})
	cur, err := c.opts.Store.GetThread(ctx, me.ID)
	if err != nil {
		return
	}
	caller := agent.Caller{Login: cur.Owner, AgentOf: agent.WakeCallerPrefix + cur.ID, AgentName: "Papaya", AgentMode: cur.PermMode}
	if s := c.srv.Load(); s != nil {
		if st := s.store(); st == nil || !st.IsMember(cur.Owner) {
			caller.Admin = true
		}
	}
	ack := c.opts.Manager.Do(ctx, caller, agent.ClientCommand{Type: agent.CmdMessageSend, ClientID: clientID(), ThreadID: cur.ID, Text: msg})
	if !ack.OK {
		log.Printf("chat: watch notice to %s not delivered: %s", cur.ID, ack.Error)
	}
}

// SendToOwner sends frame to every open chat socket of login that may see
// thread threadID, under the same guard as the thread's own frames
// (conductor.notice; conductor-voice's voice.state and voice.caption).
func (c *Chat) SendToOwner(login, threadID string, frame any) {
	gen := c.gen.Load()
	c.sockMu.Lock()
	socks := make([]*chatSocket, 0, len(c.open))
	for k := range c.open {
		if k.facts.login == login {
			socks = append(socks, k)
		}
	}
	c.sockMu.Unlock()
	for _, k := range socks {
		k.sendProtected(frame, threadID, nil, gen)
	}
}

func clipRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
