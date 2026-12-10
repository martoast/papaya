package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/peers"
	"github.com/martoast/papaya/internal/store"
)

// The waiting-on-you queue (Alex, 2026-12-10): one list of everything that
// waits on the person across their chats, cleared in one place: approval and
// question cards (answered in their chat), questions an agent left in its
// reply, and decisions the Conductor put to them (ask_alex) with options,
// answered right in the list: the answer goes to the Conductor as the
// person's own message (a turn they started, so the Conductor can pass it on
// verified with relay_approval).

// Limits.
const (
	maxDecisions       = 50
	maxDecisionOptions = 6
)

// WaitingItem is one entry of GET /api/chat/waiting.
type WaitingItem struct {
	ID       string          `json:"id"`
	Kind     string          `json:"kind"` // approval | question | asked | decision
	ChatID   string          `json:"chatId"`
	ChatName string          `json:"chatName"`
	Title    string          `json:"title"`
	Context  string          `json:"context"`
	Options  []waitingOption `json:"options"`
	At       int64           `json:"at"`
}

type waitingOption struct {
	Label string `json:"label"`
}

// AskAlex is the Conductor's ask_alex: a decision put to its owner, shown
// in their queue with its options.
func (b peerBackend) AskAlex(ctx context.Context, me agent.Thread, title, context string, options []string, chat string) (string, error) {
	if !me.Conductor {
		return "", errNotConductor
	}
	sc, err := b.ownerScope(me)
	if err != nil {
		return "", err
	}
	title, context = oneLine(title, 160), strings.TrimSpace(context)
	if title == "" {
		return "", errors.New("title is required: the decision in a few words")
	}
	if len([]rune(context)) > 2000 {
		return "", errors.New("context is over 2000 characters")
	}
	var opts []string
	for _, o := range options {
		if o = oneLine(o, 80); o != "" {
			opts = append(opts, o)
		}
	}
	if len(opts) > maxDecisionOptions {
		return "", fmt.Errorf("at most %d options", maxDecisionOptions)
	}
	d := store.Decision{Owner: me.Owner, Title: title, Context: context, Options: opts, CreatedAt: b.s.chat.now().UnixMilli()}
	if chat = strings.TrimSpace(chat); chat != "" {
		tg, err := b.resolve(ctx, sc, "chat:"+strings.TrimPrefix(chat, "chat:"))
		if err != nil {
			return "", err
		}
		if tg.chat != nil {
			d.ChatID = tg.chat.ID
		}
	}
	open, err := b.s.chat.opts.Store.ListOpenDecisions(ctx, me.Owner)
	if err != nil {
		return "", errors.New("could not read the queue; retry")
	}
	if len(open) >= maxDecisions {
		return "", fmt.Errorf("%d decisions already wait on the person; resolve some first", maxDecisions)
	}
	id, err := b.s.chat.opts.Store.AddDecision(ctx, d)
	if err != nil {
		return "", errors.New("could not keep it; retry")
	}
	b.s.events.publish(me.Owner, map[string]any{"type": "waiting"})
	return fmt.Sprintf("decision %d is in the person's waiting list; their answer comes to you as their own message", id), nil
}

// ListDecisions is the Conductor's list_decisions.
func (b peerBackend) ListDecisions(ctx context.Context, me agent.Thread) (string, error) {
	if !me.Conductor {
		return "", errNotConductor
	}
	if _, err := b.ownerScope(me); err != nil {
		return "", err
	}
	ds, err := b.s.chat.opts.Store.ListOpenDecisions(ctx, me.Owner)
	if err != nil {
		return "", errors.New("could not read the queue; retry")
	}
	visible, err := b.visibleChats(ctx, me.Owner)
	if err != nil {
		return "", err
	}
	ds = openDecisionsSeen(ds, visible)
	if len(ds) == 0 {
		return "no decisions wait on the person", nil
	}
	var sb strings.Builder
	sb.WriteString("Waiting on the person:")
	for _, d := range ds {
		fmt.Fprintf(&sb, "\n- %d: %s", d.ID, d.Title)
		if len(d.Options) > 0 {
			fmt.Fprintf(&sb, " (options: %s)", strings.Join(d.Options, " / "))
		}
	}
	return sb.String(), nil
}

// ResolveDecision is the Conductor's resolve_decision: one no longer needed
// leaves the person's list.
func (b peerBackend) ResolveDecision(ctx context.Context, me agent.Thread, id int64) (string, error) {
	if !me.Conductor {
		return "", errNotConductor
	}
	if _, err := b.ownerScope(me); err != nil {
		return "", err
	}
	ok, err := b.s.chat.opts.Store.CloseDecision(ctx, me.Owner, id, "", b.s.chat.now().UnixMilli())
	switch {
	case err != nil:
		return "", errors.New("could not change the queue; retry")
	case !ok:
		return "", fmt.Errorf("decision %d is not waiting", id)
	}
	b.s.events.publish(me.Owner, map[string]any{"type": "waiting"})
	return fmt.Sprintf("decision %d removed from the person's list", id), nil
}

// openDecisionsSeen is owner's open decisions they may still see: one linked
// to a chat they can no longer see is left out (Sol, conductor-plus-dce3213
// 3); visible is the set of chats they see now.
func openDecisionsSeen(ds []store.Decision, visible map[string]bool) []store.Decision {
	out := ds[:0:0]
	for _, d := range ds {
		if d.ChatID == "" || visible[d.ChatID] {
			out = append(out, d)
		}
	}
	return out
}

// visibleChats is the set of owner's chats they see now.
func (b peerBackend) visibleChats(ctx context.Context, owner string) (map[string]bool, error) {
	sc, err := b.scopeOfOwner(owner)
	if err != nil {
		return nil, err
	}
	sc.ownOnly = true
	cs, err := b.chats(ctx, sc)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, t := range cs {
		out[t.ID] = true
	}
	return out, nil
}

// waitingFor is everything that waits on login, newest first.
func (s *Server) waitingFor(ctx context.Context, login string) ([]WaitingItem, error) {
	b := peerBackend{s: s}
	sc, err := b.scopeOfOwner(login)
	if err != nil {
		return nil, err
	}
	sc.ownOnly = true
	cs, err := b.chats(ctx, sc)
	if err != nil {
		return nil, err
	}
	c := s.chat
	var out []WaitingItem
	for _, t := range cs {
		name := peers.ThreadName(t)
		switch {
		case t.PendingRequestID != "":
			r, err := c.opts.Store.GetRequest(ctx, t.PendingRequestID)
			if err != nil {
				continue
			}
			it := WaitingItem{ID: "request:" + r.ID, Kind: "approval", ChatID: t.ID, ChatName: name, At: r.CreatedAt, Options: []waitingOption{}}
			if r.Kind == agent.ReqQuestion {
				it.Kind = "question"
			}
			it.Title = c.pendingWords(ctx, t)
			it.Context = c.pendingFull(ctx, t.ID)
			out = append(out, it)
		case chatState(t) == "idle" && !t.Conductor:
			text, last, at := c.lastAgentWords(ctx, t.ID)
			if last && endingKind(text, t.Background.Count()) == sigQuestion {
				out = append(out, WaitingItem{ID: "asked:" + t.ID, Kind: "asked", ChatID: t.ID, ChatName: name,
					Title: name + " asked you something in its reply", Context: tail(text, 700), At: at, Options: []waitingOption{}})
			}
		}
	}
	ds, err := c.opts.Store.ListOpenDecisions(ctx, login)
	if err != nil {
		return nil, err
	}
	visible := map[string]bool{}
	for _, t := range cs {
		visible[t.ID] = true
	}
	for _, d := range openDecisionsSeen(ds, visible) {
		it := WaitingItem{ID: "decision:" + strconv.FormatInt(d.ID, 10), Kind: "decision", ChatID: d.ChatID, Title: d.Title, Context: d.Context, At: d.CreatedAt, Options: []waitingOption{}}
		for _, o := range d.Options {
			it.Options = append(it.Options, waitingOption{Label: o})
		}
		if d.ChatID != "" {
			if t, err := c.opts.Store.GetThread(ctx, d.ChatID); err == nil {
				it.ChatName = peers.ThreadName(t)
			}
		}
		out = append(out, it)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At > out[j].At })
	return out, nil
}

// getWaiting is GET /api/chat/waiting: the caller's own queue.
func (s *Server) getWaiting(w http.ResponseWriter, r *http.Request) {
	f, ok := factsOf(r)
	if s.chat == nil || !ok || f.login == "" {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	}
	items, err := s.waitingFor(r.Context(), f.login)
	if err != nil {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	}
	if items == nil {
		items = []WaitingItem{}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// decisionOf is the caller's open decision named by the path, or a refusal
// written.
func (s *Server) decisionOf(w http.ResponseWriter, r *http.Request) (store.Decision, connFacts, bool) {
	f, ok := factsOf(r)
	if s.chat == nil || !ok || f.login == "" {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return store.Decision{}, f, false
	}
	n, err := strconv.ParseInt(strings.TrimPrefix(r.PathValue("id"), "decision:"), 10, 64)
	if err != nil {
		writeRefusal(w, http.StatusNotFound, codeNotFound, "no such decision")
		return store.Decision{}, f, false
	}
	d, err := s.chat.opts.Store.GetDecision(r.Context(), n)
	if err != nil || d.Owner != f.login || d.ClosedAt != 0 {
		writeRefusal(w, http.StatusNotFound, codeNotFound, "no such decision")
		return store.Decision{}, f, false
	}
	if d.ChatID != "" {
		if visible, err := (peerBackend{s: s}).visibleChats(r.Context(), f.login); err != nil || !visible[d.ChatID] {
			writeRefusal(w, http.StatusNotFound, codeNotFound, "no such decision")
			return store.Decision{}, f, false
		}
	}
	return d, f, true
}

// answerWaiting is POST /api/chat/waiting/{id}/answer {option?, text?}: the
// person's answer to a decision goes to their Conductor as their own message.
func (s *Server) answerWaiting(w http.ResponseWriter, r *http.Request) {
	d, f, ok := s.decisionOf(w, r)
	if !ok {
		return
	}
	var body struct {
		Option string `json:"option"`
		Text   string `json:"text"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, `expected {"option": "..."} or {"text": "..."}`)
		return
	}
	body.Option, body.Text = strings.TrimSpace(body.Option), strings.TrimSpace(body.Text)
	if body.Option != "" {
		found := false
		for _, o := range d.Options {
			if o == body.Option {
				found = true
			}
		}
		if !found {
			writeError(w, http.StatusBadRequest, "that is not one of its options")
			return
		}
	}
	answer := strings.TrimSpace(strings.Join([]string{body.Option, body.Text}, ". "))
	answer = strings.Trim(answer, ". ")
	if answer == "" {
		writeError(w, http.StatusBadRequest, "pick an option or write an answer")
		return
	}
	condID, err := s.conductorOf(r.Context(), f.login)
	if err != nil || condID == "" {
		writeError(w, http.StatusConflict, "you have no Conductor to send the answer to")
		return
	}
	caller, _, err := s.callerOf(r.Context(), f, sessionToken(r))
	if err != nil || caller.AgentOf != "" {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	}
	// The answer is reserved first, atomically against a dismissal or the
	// Conductor resolving it (Sol, conductor-plus-dce3213 2): whoever closes
	// it first wins, and a send follows only a reservation that won.
	now := s.chat.now().UnixMilli()
	if ok, err := s.chat.opts.Store.CloseDecision(r.Context(), f.login, d.ID, answer, now); err != nil || !ok {
		writeRefusal(w, http.StatusConflict, codeNotFound, "that is no longer waiting")
		return
	}
	caller.Composed = true // Papaya put the words together: not quotable as theirs
	ack := s.chat.opts.Manager.Do(r.Context(), caller, agent.ClientCommand{
		Type: agent.CmdMessageSend, ClientID: "decision-" + strconv.FormatInt(d.ID, 10), ThreadID: condID,
		Text: fmt.Sprintf("My decision on %q: %s", d.Title, answer),
	})
	if !ack.OK {
		// Not delivered: it waits again, so the person can answer again.
		_ = s.chat.opts.Store.ReopenDecision(context.WithoutCancel(r.Context()), f.login, d.ID, answer)
		writeError(w, http.StatusConflict, cmpOr(ack.Error, "the Conductor did not take it"))
		return
	}
	s.events.publish(f.login, map[string]any{"type": "waiting"})
	w.WriteHeader(http.StatusNoContent)
}

// dismissWaiting is POST /api/chat/waiting/{id}/dismiss: a decision the
// person drops leaves the list; the Conductor sees it in list_decisions no
// more.
func (s *Server) dismissWaiting(w http.ResponseWriter, r *http.Request) {
	d, f, ok := s.decisionOf(w, r)
	if !ok {
		return
	}
	ok, err := s.chat.opts.Store.CloseDecision(r.Context(), f.login, d.ID, "", s.chat.now().UnixMilli())
	switch {
	case err != nil:
		writeError(w, http.StatusInternalServerError, "could not update the list")
		return
	case !ok:
		writeRefusal(w, http.StatusConflict, codeNotFound, "that is no longer waiting")
		return
	}
	s.events.publish(f.login, map[string]any{"type": "waiting"})
	w.WriteHeader(http.StatusNoContent)
}
