package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/conductor"
	"github.com/martoast/papaya/internal/peers"
	"github.com/martoast/papaya/internal/store"
)

// The Conductor, the hub's end (internal/conductor; henry
// briefs/papaya-conductor.md): one chat per person, marked conductor when it
// is created (POST /api/threads {"conductor":true}), that runs the person's
// other chats and tabs. Its Papaya tools reach only its owner's own chats
// and tabs, never a teammate's (scope.ownOnly), and add overview, the
// ledger and watch_agent (chat_conductor_tools.go).

// conductorOf is the id of login's live Conductor, or "".
func (s *Server) conductorOf(ctx context.Context, login string) (string, error) {
	ts, err := s.chat.opts.Store.ListThreads(ctx, store.ThreadFilter{IncludeSettled: true})
	if err != nil {
		return "", err
	}
	for _, t := range ts {
		if t.Conductor && t.Owner == login && t.ArchivedAt == 0 && t.DeletingAt == 0 {
			return t.ID, nil
		}
	}
	return "", nil
}

// ConductorOf is the id of login's live Conductor, or "" (conductor-voice:
// the call's thread must be the caller's Conductor).
func (c *Chat) ConductorOf(ctx context.Context, login string) (string, error) {
	s := c.srv.Load()
	if s == nil {
		return "", errors.New("chat is not ready")
	}
	return s.conductorOf(ctx, login)
}

// board is the Chat's overview board, made on first use.
func (c *Chat) board() *conductor.Board {
	c.boardOnce.Do(func() {
		c.boardV = conductor.New(conductor.SourceFunc(c.conductorSnapshot), c.now, nil)
	})
	return c.boardV
}

// Overview is owner's whole overview and its version (conductor.Board).
func (c *Chat) Overview(ctx context.Context, owner string) (string, int64) {
	return c.board().Overview(ctx, owner)
}

// Diff is what changed in owner's overview since version since.
func (c *Chat) Diff(ctx context.Context, owner string, since int64) (string, int64) {
	return c.board().Diff(ctx, owner, since)
}

// conductorSnapshot is everything owner runs: their own chats and tabs
// only, as the Conductor's tools see them.
func (c *Chat) conductorSnapshot(ctx context.Context, owner string) (conductor.Snapshot, error) {
	s := c.srv.Load()
	if s == nil {
		return conductor.Snapshot{}, errors.New("chat is not ready")
	}
	b := peerBackend{s: s}
	sc, err := b.scopeOfOwner(owner)
	if err != nil {
		return conductor.Snapshot{}, err
	}
	sc.ownOnly = true
	cs, err := b.chats(ctx, sc)
	if err != nil {
		return conductor.Snapshot{}, err
	}
	var snap conductor.Snapshot
	for _, t := range cs {
		ch := conductor.Chat{
			ID: t.ID, Name: peers.ThreadName(t), Machine: t.MachineName, Provider: t.Agent, Model: t.Model,
			State: chatState(t), Since: t.ActiveRunStartedAt, Title: t.Title, LastAnswer: t.LastLine, Self: t.Conductor, Seq: t.LastSeq,
			Background: t.Background.Count(), Offline: t.Offline,
		}
		ch.Task = c.runTask(ctx, t)
		ch.Jobs = jobsWords(t.Background.Tasks(), c.now())
		ch.LastStepAt, ch.Repeating = c.sentry.progress(t.ID)
		if g := t.Goal.Decode(); g != nil {
			ch.GoalText, ch.GoalState, ch.GoalDone, ch.GoalSetAt, ch.GoalBudgetMin = g.Text, g.State, g.Done, g.SetAt, g.BudgetMin
			ch.GoalRev, ch.GoalSince, ch.GoalBudgetNoticed = g.Rev, g.Since, g.BudgetNoticed
			if g.State == agent.GoalActive {
				ch.Goal = g.Text
			}
		}
		switch ch.State {
		case "needs-you":
			ch.Question = c.pendingWords(ctx, t)
		case "failed", string(agent.ThreadLimited):
			ch.Failure = t.LastError
		}
		snap.Chats = append(snap.Chats, ch)
	}
	for _, sess := range b.tabs(sc) {
		v := sess.View()
		state, msg := sess.AgentStatus()
		if state == "" {
			state = string(v.State)
		}
		snap.Tabs = append(snap.Tabs, conductor.Tab{Name: v.Name, Machine: v.Host, State: state, Message: msg})
	}
	snap.Machines = c.ChatAllowedMachines()
	return snap, nil
}

// pendingWords says in a few words what waits on the person in t: the
// question asked, or what the agent asks to be allowed.
func (c *Chat) pendingWords(ctx context.Context, t agent.Thread) string {
	if t.PendingRequestID == "" {
		return t.Attention.Text
	}
	r, err := c.opts.Store.GetRequest(ctx, t.PendingRequestID)
	if err != nil {
		return t.Attention.Text
	}
	if r.Kind == agent.ReqQuestion {
		var q agent.Question
		if json.Unmarshal(r.Payload, &q) == nil && len(q.Questions) > 0 {
			return "asks: " + q.Questions[0].Question
		}
		return "has a question"
	}
	var a agent.Approval
	if json.Unmarshal(r.Payload, &a) == nil && a.Title != "" {
		w := "asks to allow: " + a.Title
		if d := strings.TrimSpace(a.Detail); d != "" {
			first, _, _ := strings.Cut(d, "\n")
			w += " (" + first + ")"
		}
		return w
	}
	return "waits for an approval"
}

// runTask is the start of the message t's running turn was asked ("" when
// nothing runs).
func (c *Chat) runTask(ctx context.Context, t agent.Thread) string {
	if t.ActiveRunID == "" {
		return ""
	}
	r, err := c.opts.Store.GetRun(ctx, t.ActiveRunID)
	if err != nil || r.UserItemID == "" {
		return ""
	}
	it, err := c.opts.Store.GetItem(ctx, r.UserItemID)
	if err != nil {
		return ""
	}
	var um agent.UserMessage
	if json.Unmarshal(it.Payload, &um) != nil {
		return ""
	}
	first, _, _ := strings.Cut(strings.TrimSpace(um.Text), "\n")
	if um.Sender.Kind == agent.OriginAgent && um.Sender.Name != "" {
		first = "(from " + um.Sender.Name + ") " + first
	}
	return first
}

// jobsWords says what is running in the background, in a few words: how
// many of each kind, and the oldest's age and description.
func jobsWords(ts []agent.BackgroundTask, now time.Time) string {
	if len(ts) == 0 {
		return ""
	}
	count := map[string]int{}
	oldest := ts[0]
	for _, t := range ts {
		count[t.Kind]++
		if t.StartedAt > 0 && (oldest.StartedAt == 0 || t.StartedAt < oldest.StartedAt) {
			oldest = t
		}
	}
	var parts []string
	for _, k := range []string{agent.BgSubagent, agent.BgCommand, agent.BgMonitor} {
		if n := count[k]; n > 0 {
			w := map[string]string{agent.BgSubagent: "subagent", agent.BgCommand: "command", agent.BgMonitor: "watcher"}[k]
			if n > 1 {
				w += "s"
			}
			parts = append(parts, fmt.Sprintf("%d %s", n, w))
		}
	}
	out := strings.Join(parts, ", ")
	if oldest.StartedAt > 0 {
		out += fmt.Sprintf(", oldest %s", roundDur(now.Sub(time.UnixMilli(oldest.StartedAt))))
		if d := oneLine(oldest.Description, 60); d != "" {
			out += ": " + d
		}
	}
	return out
}

// voiceOverview is the overview as the voice readout may carry it to the
// voice provider: without what a turn was asked or what its background work
// is described as (agents' and the person's words), only states, counts and
// times (Sol, conductor-plus-7884b82 3).
func (c *Chat) voiceOverview(ctx context.Context, owner string) string {
	b := conductor.New(conductor.SourceFunc(func(ctx context.Context, o string) (conductor.Snapshot, error) {
		snap, err := c.conductorSnapshot(ctx, o)
		for i := range snap.Chats {
			snap.Chats[i].Task, snap.Chats[i].Jobs = "", ""
		}
		return snap, err
	}), c.now, nil)
	text, _ := b.Overview(ctx, owner)
	return text
}
