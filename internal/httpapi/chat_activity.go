package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/peers"
	"github.com/martoast/papaya/internal/store"
)

// The Conductor's activity feed (Alex, 2026-12-09: the Conductor should be
// a visible overseer). One line per thing the watcher noticed and per thing
// the person's Conductor did through a tool, so the person can see what it
// saw and did while they were away. Lines are recorded by the hub from what
// actually happened (a signal, a tool call that succeeded), never from what
// the model says it did.

// Activity kinds.
const (
	activityNoticed = "noticed" // the watcher saw a chat that looks wrong
	activityActed   = "acted"   // the Conductor told, stopped, started or answered an agent
	activityPinged  = "pinged"  // the Conductor sent the person a phone notification
)

// activityTextMax is the longest line kept.
const activityTextMax = 300

// Activity is one line of a person's feed, as other code records it.
type Activity struct {
	Kind     string
	ChatID   string // the chat it is about, if any
	ChatName string
	Text     string
}

// ActivityView is one line as GET /api/chat/conductor/activity answers it.
type ActivityView struct {
	ID       int64  `json:"id"`
	At       int64  `json:"at"`
	Kind     string `json:"kind"`
	ChatID   string `json:"chatId,omitempty"`
	ChatName string `json:"chatName,omitempty"`
	Text     string `json:"text"`
}

// recordActivity adds a line to owner's feed and tells their open pages.
// A failure is logged, never returned: the feed is a record, and what was
// done is done.
func (c *Chat) recordActivity(ctx context.Context, owner string, a Activity) {
	if c == nil || c.opts.Store == nil || owner == "" {
		return
	}
	row := store.ConductorActivity{
		Owner: owner, At: c.now().UnixMilli(), Kind: a.Kind,
		ChatID: a.ChatID, ChatName: oneLine(a.ChatName, 120), Text: oneLine(a.Text, activityTextMax),
	}
	id, err := c.opts.Store.AddConductorActivity(context.WithoutCancel(ctx), row)
	if err != nil {
		log.Printf("chat: conductor activity of %s not recorded: %v", owner, err)
		return
	}
	if s := c.srv.Load(); s != nil {
		s.events.publish(owner, map[string]any{"type": "conductor.activity", "id": id})
	}
}

// noteSignals records what the watcher noticed, one line per signal.
func (c *Chat) noteSignals(ctx context.Context, owner string, sigs []watchSignal) {
	for _, sg := range sigs {
		c.recordActivity(ctx, owner, Activity{Kind: activityNoticed, ChatID: sg.ChatID, ChatName: sg.Name, Text: sg.Name + " " + signalWords(sg)})
	}
}

// noteConductorCall records a tool call of a Conductor that succeeded. It
// is called from HandleMCP, the one place every tool call of an agent
// passes, with the request and the answer as they went over the wire: so a
// tool added later is recorded here too, and a refused or failed call (an
// error, or a result marked isError) never is.
func (c *Chat) noteConductorCall(ctx context.Context, s *Server, me agent.Thread, payload, out json.RawMessage) {
	if !me.Conductor || s == nil || len(out) == 0 {
		return
	}
	var req struct {
		Method string `json:"method"`
		Params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"params"`
	}
	if json.Unmarshal(payload, &req) != nil || req.Method != "tools/call" {
		return
	}
	var res struct {
		Error  json.RawMessage `json:"error"`
		Result *struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if json.Unmarshal(out, &res) != nil || len(res.Error) > 0 || res.Result == nil || res.Result.IsError {
		return
	}
	text := ""
	if len(res.Result.Content) > 0 {
		text = res.Result.Content[0].Text
	}
	a, ok := conductorActivity(req.Params.Name, req.Params.Arguments, text)
	if !ok {
		return
	}
	if a.ChatName != "" {
		a.ChatID = peerBackend{s: s}.chatIDOf(ctx, me, a.ChatName)
	}
	c.recordActivity(ctx, me.Owner, a)
}

// conductorActivity is the feed line of a Conductor's successful tool call
// (name, its arguments, the text it answered), or false for a tool that
// only reads (overview, read_agent, ledger_get, wait_for_agent...).
func conductorActivity(name string, raw json.RawMessage, result string) (Activity, bool) {
	var a struct {
		To      string            `json:"to"`
		Name    string            `json:"name"`
		Chat    string            `json:"chat"`
		Text    string            `json:"text"`
		Answer  string            `json:"answer"`
		Task    string            `json:"task"`
		Machine string            `json:"machine"`
		Goal    string            `json:"goal"`
		State   string            `json:"state"`
		Answers map[string]string `json:"answers"`
	}
	_ = json.Unmarshal(raw, &a)
	clip := func(s string) string { return oneLine(s, 120) }
	switch {
	case name == "send_message":
		to := bareName(a.To)
		return Activity{Kind: activityActed, ChatName: to, Text: fmt.Sprintf("told %s: %s", to, clip(a.Text))}, true
	case name == "interrupt_agent":
		n := bareName(a.Name)
		return Activity{Kind: activityActed, ChatName: n, Text: "stopped " + n}, true
	case name == "start_chat":
		var d peers.Delivery
		_ = json.Unmarshal([]byte(result), &d)
		n := cmpOr(strings.TrimSpace(d.To), strings.TrimSpace(a.Name))
		words := "started a chat"
		if n != "" {
			words = "started " + n
		}
		if m := strings.TrimSpace(a.Machine); m != "" {
			words += " on " + m
		}
		return Activity{Kind: activityActed, ChatName: n, Text: words + ": " + clip(a.Task)}, true
	case name == "ask_alex":
		var t struct {
			Title string `json:"title"`
		}
		_ = json.Unmarshal(raw, &t)
		return Activity{Kind: activityAsked, ChatName: bareName(a.Chat), Text: "asked you: " + clip(t.Title)}, true
	case name == "set_goal":
		n := bareName(a.Name)
		if strings.TrimSpace(a.Goal) == "" {
			return Activity{Kind: activityActed, ChatName: n, Text: goalClearedPrefix + n}, true
		}
		return Activity{Kind: activityActed, ChatName: n, Text: fmt.Sprintf("set %s's goal: %s", n, clip(a.Goal))}, true
	case name == "notify_person":
		chat := bareName(a.Chat)
		words := "pinged you: "
		var b struct {
			Brief bool `json:"brief"`
		}
		if json.Unmarshal(raw, &b) == nil && b.Brief {
			words = briefConductorPrefix // its brief, shown on Home as its words
		} else if strings.HasPrefix(result, "not delivered") {
			words = "tried to ping you (no device has notifications on): "
		}
		return Activity{Kind: activityPinged, ChatName: chat, Text: words + clip(a.Text)}, true
	case strings.HasPrefix(name, "answer"):
		// An answer tool (a question or request an agent asked, answered
		// for the person), whatever its exact name.
		who := bareName(cmpOr(a.Chat, cmpOr(a.Name, a.To)))
		what := cmpOr(a.Answer, a.Text)
		if what == "" && len(a.Answers) > 0 {
			var parts []string
			for q, v := range a.Answers {
				parts = append(parts, oneLine(q, 60)+" → "+v)
			}
			sort.Strings(parts)
			what = strings.Join(parts, "; ")
		}
		words := "answered"
		if who != "" {
			words += " " + who
		}
		if what != "" {
			words += ": " + clip(what)
		}
		return Activity{Kind: activityActed, ChatName: who, Text: words}, true
	}
	return Activity{}, false
}

// bareName is an agent's name as the person reads it: without the "chat:"
// or "tab:" a tool call may put before it.
func bareName(s string) string {
	s = strings.TrimSpace(s)
	for _, p := range []string{"chat:", "tab:"} {
		if len(s) > len(p) && strings.EqualFold(s[:len(p)], p) {
			return strings.TrimSpace(s[len(p):])
		}
	}
	return s
}

// chatIDOf is the id of the owner's chat called name, or "" (a terminal
// tab, or no such chat any more).
func (b peerBackend) chatIDOf(ctx context.Context, me agent.Thread, name string) string {
	sc, err := b.ownerScope(me)
	if err != nil {
		return ""
	}
	tg, err := b.resolve(ctx, sc, name)
	if err != nil || tg.chat == nil {
		return ""
	}
	return tg.chat.ID
}

// activityPage is the longest page GET /api/chat/conductor/activity
// answers.
const activityPage = 200

// getConductorActivity is GET /api/chat/conductor/activity?before=<id>&limit=50:
// the caller's own feed, newest first.
func (s *Server) getConductorActivity(w http.ResponseWriter, r *http.Request) {
	if s.chat == nil || s.chat.opts.Store == nil {
		writeRefusal(w, http.StatusNotFound, refusalForbidden, "chat is not on")
		return
	}
	f, ok := factsOf(r)
	if !ok || f.login == "" {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	}
	if _, err := s.scopeFor(f); err != nil {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	}
	q := r.URL.Query()
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, activityPage)
	rows, err := s.chat.opts.Store.ListConductorActivity(r.Context(), store.ActivityFilter{Owner: f.login, Before: before, Limit: limit})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the activity")
		return
	}
	out := make([]ActivityView, 0, len(rows))
	for _, a := range rows {
		out = append(out, ActivityView{ID: a.ID, At: a.At, Kind: a.Kind, ChatID: a.ChatID, ChatName: a.ChatName, Text: a.Text})
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": out, "more": len(rows) == limit})
}

// goalClearedPrefix begins the activity line of a goal the Conductor cleared:
// Home reads it as the resolution of an earlier notice on that chat.
const goalClearedPrefix = "cleared the goal of "
