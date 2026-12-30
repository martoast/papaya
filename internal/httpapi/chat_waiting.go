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
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/peers"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
)

// The waiting-on-you queue (Alex, 2026-12-10): one list of everything that
// waits on the person across their chats, cleared in one place: approval and
// question cards (answered in their chat), questions an agent left in its
// reply, and decisions the Conductor put to them (ask_alex) with options,
// answered right in the list: the answer goes to the Conductor as a message
// Papaya composed from their pick (not quotable as their words); an option
// picked alone on a decision about a chat may be relayed to that chat once,
// verified (relay_approval with decision).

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
	_, _ = b.s.chat.opts.Store.AddScore(ctx, me.Owner, "asked", strconv.FormatInt(id, 10), b.s.chat.now().UnixMilli())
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
	return s.waitingForChats(ctx, login, cs)
}

// cs is the already scoped, owner-only list shared with Home.
func (s *Server) waitingForChats(ctx context.Context, login string, cs []agent.Thread) ([]WaitingItem, error) {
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
					Title: name + " asked you something in its reply", Context: tailBlocks(text, 900), At: at, Options: []waitingOption{}})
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

// getWaiting is GET /api/chat/waiting: the caller's own queue, handed to
// the connection through the protected bounded handoff (guardedWriter): the
// chats it names are checked again under the gate as it is written, so a
// revocation landing while it is built withholds it (Sol,
// conductor-plus-97e9617 2).
func (s *Server) getWaiting(w http.ResponseWriter, r *http.Request) {
	f, ok := factsOf(r)
	if s.chat == nil || !ok || f.login == "" {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	}
	c := s.chat
	gen, at := c.gen.Load(), c.now()
	items, err := s.waitingFor(r.Context(), f.login)
	if err != nil {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	}
	if items == nil {
		items = []WaitingItem{}
	}
	body, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not build the list")
		return
	}
	named := map[string]bool{}
	for _, it := range items {
		if it.ChatID != "" {
			named[it.ChatID] = true
		}
	}
	check := s.serveCheck(r, f, gen, at, func(ctx context.Context, sc scope) (bool, error) {
		if sc.user != f.login {
			return false, nil
		}
		for id := range named {
			t, err := c.opts.Store.GetThread(ctx, id)
			if err != nil || !s.chatSees(sc, t) {
				return false, err
			}
		}
		return true, nil
	})
	timeout := c.opts.SocketWriteTimeout
	if timeout <= 0 {
		timeout = defaultHandoffTimeout
	}
	gw := &guardedWriter{w: w, rc: http.NewResponseController(w), timeout: timeout, check: check, c: c}
	h := gw.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "private, no-store")
	_, _ = gw.Write(body)
}

// decisionOf is the caller's open decision named by the path, the caller
// and the scope it was authorised with (one policy version for both: the
// linked chat is checked in the same scope the caller carries, so the
// manager fences any change after it; Sol, conductor-plus-97e9617 2), or a
// refusal written.
func (s *Server) decisionOf(w http.ResponseWriter, r *http.Request) (store.Decision, connFacts, agent.Caller, bool) {
	f, ok := factsOf(r)
	if s.chat == nil || !ok || f.login == "" {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return store.Decision{}, f, agent.Caller{}, false
	}
	caller, sc, err := s.callerOf(r.Context(), f, sessionToken(r))
	if err != nil || caller.AgentOf != "" || sc.user != f.login {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return store.Decision{}, f, agent.Caller{}, false
	}
	n, err := strconv.ParseInt(strings.TrimPrefix(r.PathValue("id"), "decision:"), 10, 64)
	if err != nil {
		writeRefusal(w, http.StatusNotFound, codeNotFound, "no such decision")
		return store.Decision{}, f, agent.Caller{}, false
	}
	d, err := s.chat.opts.Store.GetDecision(r.Context(), n)
	if err != nil || d.Owner != f.login || d.ClosedAt != 0 || d.PendingAt != 0 {
		writeRefusal(w, http.StatusNotFound, codeNotFound, "no such decision")
		return store.Decision{}, f, agent.Caller{}, false
	}
	if d.ChatID != "" {
		t, err := s.chat.opts.Store.GetThread(r.Context(), d.ChatID)
		if err != nil || !s.chatSees(sc, t) {
			writeRefusal(w, http.StatusNotFound, codeNotFound, "no such decision")
			return store.Decision{}, f, agent.Caller{}, false
		}
	}
	return d, f, caller, true
}

// answerWaiting is POST /api/chat/waiting/{id}/answer {option?, text?}: the
// person's answer to a decision goes to their Conductor as their own message.
func (s *Server) answerWaiting(w http.ResponseWriter, r *http.Request) {
	d, f, caller, ok := s.decisionOf(w, r)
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
	answer := strings.Trim(strings.TrimSpace(strings.Join([]string{body.Option, body.Text}, ". ")), ". ")
	if answer == "" {
		writeError(w, http.StatusBadRequest, "pick an option or write an answer")
		return
	}
	condID, err := s.conductorOf(r.Context(), f.login)
	if err != nil || condID == "" {
		writeError(w, http.StatusConflict, "you have no Conductor to send the answer to")
		return
	}
	// Reserved durably first, with everything a retry needs fixed (the
	// answer, the Conductor, the caller and its policy): a dismissal or
	// resolve_decision that comes first wins, one that comes later finds it
	// pending; a crash or an unknown outcome is retried by the watcher with
	// the same receipt key (Sol, conductor-plus-97e9617 1).
	caller.Composed = true // Papaya put the words together: not quotable as theirs
	// An option picked alone, on a decision about a chat, by a caller who
	// may approve (a person's device, as for an approval card), is kept for
	// one verified relay to that chat (relay_approval decision). It is kept
	// with the reservation and settled by the same fenced commit as the
	// answer (a policy change refuses that commit, and releasing the
	// reservation drops the pick). An answer with words of their own added
	// keeps none: relaying the option alone would drop them.
	chosen := ""
	if body.Option != "" && body.Text == "" && d.ChatID != "" && caller.MayApprove(s.chat.now().UnixMilli()) {
		chosen = body.Option
	}
	// The pick is kept only if its answer settles while the session that
	// picked it is still valid (SettleDecision drops it otherwise).
	cj, err := json.Marshal(caller)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not keep the answer")
		return
	}
	// A fresh attempt id per reservation: its receipt key, so a refusal
	// recorded for an earlier attempt never answers this one, and an earlier
	// attempt's late outcome never settles or releases it (Sol,
	// conductor-plus-745aa3b 1).
	attempt := randHex(8)
	if ok, err := s.chat.opts.Store.ReserveDecision(r.Context(), f.login, d.ID, answer, chosen, caller.SessionExpiresAt, condID, string(cj), attempt, s.chat.now().UnixMilli()); err != nil || !ok {
		writeRefusal(w, http.StatusConflict, codeNotFound, "that is no longer waiting")
		return
	}
	d.Answer, d.PendingDest, d.PendingCaller, d.PendingAttempt = answer, condID, string(cj), attempt
	switch s.chat.sendDecision(r.Context(), d) {
	case decisionSent:
		s.events.publish(f.login, map[string]any{"type": "waiting"})
		w.WriteHeader(http.StatusNoContent)
	case decisionPending:
		s.events.publish(f.login, map[string]any{"type": "waiting"})
		writeJSON(w, http.StatusAccepted, map[string]bool{"pending": true}) // on its way: the watcher settles it
	default:
		s.events.publish(f.login, map[string]any{"type": "waiting"})
		writeError(w, http.StatusConflict, "the Conductor did not take it; it is waiting again")
	}
}

// Outcomes of sending a pending decision's answer.
const (
	decisionSent    = iota // accepted: closed
	decisionPending        // outcome unknown (busy): still pending, retried
	decisionRefused        // refused: open again
)

// sendDecision sends pending decision d's answer as it was reserved (the
// caller, Conductor and words fixed then) and settles it from the outcome:
// accepted closes it, refused releases it, unknown leaves it pending for
// retryDecisions. The client id is the decision's, so a retry of a send that
// was committed is answered from its receipt.
func (c *Chat) sendDecision(ctx context.Context, d store.Decision) int {
	var caller agent.Caller
	if json.Unmarshal([]byte(d.PendingCaller), &caller) != nil || caller.Login != d.Owner || caller.AgentOf != "" || d.PendingAttempt == "" {
		_ = c.opts.Store.ReleaseDecision(context.WithoutCancel(ctx), d.Owner, d.ID, d.PendingAttempt)
		return decisionRefused
	}
	ack := c.opts.Manager.Do(ctx, caller, agent.ClientCommand{
		Type: agent.CmdMessageSend, ClientID: "decision-" + strconv.FormatInt(d.ID, 10) + "-" + d.PendingAttempt, ThreadID: d.PendingDest,
		Text: fmt.Sprintf("My decision on %q: %s", d.Title, d.Answer),
	})
	settle := context.WithoutCancel(ctx)
	switch {
	case ack.OK:
		_ = c.opts.Store.SettleDecision(settle, d.Owner, d.ID, d.PendingAttempt, c.now().UnixMilli())
		return decisionSent
	case ack.Code == threads.CodeBusy:
		return decisionPending
	default:
		_ = c.opts.Store.ReleaseDecision(settle, d.Owner, d.ID, d.PendingAttempt)
		return decisionRefused
	}
}

// decisionRetryAfter is how long a pending answer waits before the watcher
// tries it again.
const decisionRetryAfter = 30 * time.Second

// retryDecisions sends again every answer pending for a while (a crash
// between the reservation and the send, or an unknown outcome), as reserved.
func (c *Chat) retryDecisions(ctx context.Context, s *Server, now time.Time) {
	ds, err := c.opts.Store.ListPendingDecisions(ctx, now.Add(-decisionRetryAfter).UnixMilli())
	if err != nil {
		return
	}
	for _, d := range ds {
		if c.sendDecision(ctx, d) != decisionPending {
			s.events.publish(d.Owner, map[string]any{"type": "waiting"})
		}
	}
}

// dismissWaiting is POST /api/chat/waiting/{id}/dismiss: a decision the
// person drops leaves the list; the Conductor sees it in list_decisions no
// more.
func (s *Server) dismissWaiting(w http.ResponseWriter, r *http.Request) {
	d, f, _, ok := s.decisionOf(w, r)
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
