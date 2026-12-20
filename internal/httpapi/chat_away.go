package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/peers"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/store"
)

// Away seats (P2; Alex, 2026-12-19: a person on a linked Papaya answers in
// a chat shared with them with their own model). Nothing crosses hubs but
// text: no credential, no file, no path. The turn runs on the collaborator's
// own Papaya, machine and account, in a chat of theirs (the "mirror"), with
// the shared chat's conversation as text; its answer comes back into the
// owner's chat as an away answer (agent.AwayAnswer): text only, no
// authority, never steered into a turn, told to the owner's agent at its
// next turn. The owner's queue is never held for it: one away turn at a
// time per chat, under a lease that expires (AwayLeaseTTL), so a dead
// remote blocks nothing. Refusals of the share itself are 422, never 403.
//
//	owner's hub, to the linked hub (fedAdmit), for one of its people:
//	  POST /api/federation/v1/shared/{id}/away {for, question}
//	       -> {lease, expiresAt, title, transcript}
//	  POST /api/federation/v1/shared/{id}/away/{lease} {for, answer, model}
//	  POST /api/federation/v1/shared/{id}/away/{lease}/release {for}
//
//	the collaborator's own hub, to them (browser):
//	  POST /api/shared/{link}/{id}/away {text, machine?, folder?, agent?, model?, account?}

// AwayLeaseTTL is how long an away turn may take before its lease lapses
// and its late answer is dropped. Tests shorten it.
var AwayLeaseTTL = 15 * time.Minute

// awayTranscriptMax bounds the conversation handed to an away turn.
const awayTranscriptMax = 24 << 10

type awayLease struct {
	id, chat, link, login, question string
	expires                         time.Time
}

type awayLeases struct {
	mu     sync.Mutex
	byChat map[string]awayLease
	cursor map[string]int64 // chat \x00 link \x00 login -> the newest item pos it was given
}

func (s *Server) away() *awayLeases {
	s.awayOnce.Do(func() { s.awayState = &awayLeases{byChat: map[string]awayLease{}, cursor: map[string]int64{}} })
	return s.awayState
}

// awayTranscript is the conversation of chat items as text: what people
// and the agent said (and earlier away answers), never a tool's input or
// output, a file, a path or a command (they are the owner's machine's).
func awayTranscript(items []agent.Item, after int64) (string, int64) {
	sort.Slice(items, func(i, j int) bool { return items[i].Pos < items[j].Pos })
	var lines []string
	newest := after
	for _, it := range items {
		if it.Pos <= after {
			continue
		}
		newest = max(newest, it.Pos)
		switch it.Type {
		case agent.ItemUserMessage:
			var um agent.UserMessage
			if json.Unmarshal(it.Payload, &um) == nil && strings.TrimSpace(um.Text) != "" && !um.Removed {
				who := "The person"
				if um.Sender.Kind == agent.OriginAgent {
					who = "An agent (" + um.Sender.Name + ")"
				}
				lines = append(lines, who+": "+um.Text)
			}
		case agent.ItemAssistantMessage:
			var am agent.AssistantMessage
			if json.Unmarshal(it.Payload, &am) == nil && strings.TrimSpace(am.Text) != "" {
				lines = append(lines, "The agent: "+am.Text)
			}
		case agent.ItemAway:
			var aw agent.AwayAnswer
			if json.Unmarshal(it.Payload, &aw) == nil {
				lines = append(lines, fmt.Sprintf("%s (away, on their own Papaya) asked: %s\n%s's model answered: %s", aw.From, aw.Question, aw.From, aw.Answer))
			}
		}
	}
	out := strings.Join(lines, "\n\n")
	if len(out) > awayTranscriptMax {
		out = "…" + out[len(out)-awayTranscriptMax:]
	}
	return out, newest
}

func (s *Server) fedAwayClaim(w http.ResponseWriter, r *http.Request) {
	var b struct {
		For      string `json:"for"`
		Question string `json:"question"`
	}
	if err := decodeStrict(w, r, fedMaxRequest, &b); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	l, login, ok := s.fedShareFor(w, r, b.For)
	if !ok {
		return
	}
	s.awayClaimCore(w, r, l, login, b.Question)
}

func (s *Server) awayClaimCore(w http.ResponseWriter, r *http.Request, l setup.Link, login, question string) {
	t, role, ok := s.fedSharedChat(w, r, l, login)
	if !ok {
		return
	}
	question = strings.TrimSpace(question)
	switch {
	case role != agent.ShareCollaborator:
		writeError(w, http.StatusUnprocessableEntity, "this chat is shared with you to view only")
		return
	case question == "" || len(question) > peers.MaxMessageBytes:
		writeError(w, http.StatusBadRequest, "a question is required (and not too long)")
		return
	}
	st := s.away()
	now := s.chat.now()
	st.mu.Lock()
	if cur, held := st.byChat[t.ID]; held && now.Before(cur.expires) {
		st.mu.Unlock()
		writeError(w, http.StatusConflict, "another away turn is answering in this chat; try again when it is done")
		return
	}
	lease := awayLease{id: "aw" + randHex(12), chat: t.ID, link: l.ID, login: login, question: question, expires: now.Add(AwayLeaseTTL)}
	st.byChat[t.ID] = lease
	key := t.ID + "\x00" + l.ID + "\x00" + strings.ToLower(login)
	after := st.cursor[key]
	st.mu.Unlock()
	items, _, err := s.chat.opts.Store.ListItems(r.Context(), t.ID, 200, "")
	if err != nil {
		s.dropLease(t.ID, lease.id)
		writeError(w, http.StatusServiceUnavailable, "could not read the chat")
		return
	}
	transcript, _ := awayTranscript(items, after)
	log.Printf("chat: away turn %s on chat %s for %s on %q", lease.id, t.ID, login, l.Label)
	writeJSON(w, http.StatusOK, map[string]any{
		"lease": lease.id, "expiresAt": lease.expires.UnixMilli(), "title": cmpOr(t.Name, t.Title), "transcript": transcript,
	})
}

func (s *Server) dropLease(chat, id string) {
	st := s.away()
	st.mu.Lock()
	defer st.mu.Unlock()
	if cur, ok := st.byChat[chat]; ok && cur.id == id {
		delete(st.byChat, chat)
	}
}

// heldLease is chat's lease id for login over l, while it holds.
func (s *Server) heldLease(chat, id string, l setup.Link, login string) (awayLease, bool) {
	st := s.away()
	st.mu.Lock()
	defer st.mu.Unlock()
	cur, ok := st.byChat[chat]
	if !ok || cur.id != id || cur.link != l.ID || !strings.EqualFold(cur.login, login) || !s.chat.now().Before(cur.expires) {
		return awayLease{}, false
	}
	return cur, true
}

func (s *Server) fedAwayResult(w http.ResponseWriter, r *http.Request) {
	var b struct {
		For    string `json:"for"`
		Answer string `json:"answer"`
		Model  string `json:"model"`
	}
	if err := decodeStrict(w, r, fedMaxRequest+awayTranscriptMax, &b); err != nil {
		writeError(w, http.StatusBadRequest, "invalid result")
		return
	}
	l, login, ok := s.fedShareFor(w, r, b.For)
	if !ok {
		return
	}
	id := r.PathValue("lease")
	t, err := s.chat.opts.Store.GetThread(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "no such shared chat")
		return
	}
	lease, held := s.heldLease(t.ID, id, l, login)
	if !held {
		writeError(w, http.StatusUnprocessableEntity, "the away turn's time ran out; its answer was not kept")
		return
	}
	defer s.dropLease(t.ID, id)
	if s.shareRole(r.Context(), l, login, t) != agent.ShareCollaborator {
		// The share was taken back while the turn ran: its answer is dropped.
		writeError(w, http.StatusUnprocessableEntity, "the chat is no longer shared with you; the answer was not kept")
		return
	}
	answer := strings.TrimSpace(b.Answer)
	if answer == "" {
		writeError(w, http.StatusBadRequest, "an answer is required")
		return
	}
	if len(answer) > awayTranscriptMax {
		answer = answer[:awayTranscriptMax] + "…"
	}
	aw := agent.AwayAnswer{From: login, Hub: l.Label, Model: fedDisplay(b.Model, 100), Question: lease.question, Answer: answer}
	if err := s.chat.opts.Manager.PostAway(r.Context(), t.ID, "away:"+t.ID+":"+id, aw); err != nil {
		writeError(w, http.StatusServiceUnavailable, "could not add the answer; try again")
		return
	}
	// The conversation it was given now includes this: the next away turn
	// is handed only what came after.
	if items, _, err := s.chat.opts.Store.ListItems(r.Context(), t.ID, 200, ""); err == nil {
		_, newest := awayTranscript(items, 0)
		st := s.away()
		st.mu.Lock()
		st.cursor[t.ID+"\x00"+l.ID+"\x00"+strings.ToLower(login)] = newest
		st.mu.Unlock()
	}
	log.Printf("chat: away answer %s kept on chat %s from %s on %q", id, t.ID, login, l.Label)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) fedAwayRelease(w http.ResponseWriter, r *http.Request) {
	var b struct {
		For string `json:"for"`
	}
	if err := decodeStrict(w, r, 4<<10, &b); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	l, login, ok := s.fedShareFor(w, r, b.For)
	if !ok {
		return
	}
	if _, held := s.heldLease(r.PathValue("id"), r.PathValue("lease"), l, login); held {
		s.dropLease(r.PathValue("id"), r.PathValue("lease"))
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---- the collaborator's own hub ----

// AwayPollEvery is how often the collaborator's hub looks whether the away
// turn on its own chat has finished.
var AwayPollEvery = time.Second

// sharedAwayProxy is POST /api/shared/{link}/{id}/away: an away turn, run
// here on the caller's own chat for that shared chat (made on demand), its
// answer sent back to the owner's hub.
func (s *Server) sharedAwayProxy(w http.ResponseWriter, r *http.Request) {
	fed, st, l, id, me, ok := s.sharedTarget(w, r)
	if !ok {
		return
	}
	if l.ID == localShareLink {
		writeError(w, http.StatusUnprocessableEntity, "on this same Papaya, answer with your own account in the chat itself")
		return
	}
	var b struct {
		Text    string `json:"text"`
		Machine string `json:"machine"`
		Folder  string `json:"folder"`
		Agent   string `json:"agent"`
		Model   string `json:"model"`
		Account string `json:"account"`
	}
	if err := decodeStrict(w, r, fedMaxRequest, &b); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	text := strings.TrimSpace(b.Text)
	if text == "" {
		writeError(w, http.StatusBadRequest, "text is required")
		return
	}
	f, _ := factsOf(r)
	caller, sc, err := s.callerOf(r.Context(), f, sessionToken(r))
	if err != nil {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	var claim struct {
		Lease      string `json:"lease"`
		ExpiresAt  int64  `json:"expiresAt"`
		Title      string `json:"title"`
		Transcript string `json:"transcript"`
	}
	if err := fed.do(r.Context(), st, l, http.MethodPost, fedPrefix+"shared/"+fedURLPath(id)+"/away", map[string]string{"for": me, "question": text}, &claim); err != nil {
		fedProxyError(w, err)
		return
	}
	if !fedToken(claim.Lease) {
		writeError(w, http.StatusBadGateway, "the other Papaya answered without a lease")
		return
	}
	release := func() {
		_ = fed.do(context.Background(), st, l, http.MethodPost, fedPrefix+"shared/"+fedURLPath(id)+"/away/"+fedURLPath(claim.Lease)+"/release", map[string]string{"for": me}, nil)
	}
	mirror, err := s.awayMirror(r, caller, sc, l, id, fedDisplay(claim.Title, 100), b.Machine, b.Folder, b.Agent, b.Model, b.Account)
	if err != nil {
		release()
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	owner := "its owner"
	prompt := fmt.Sprintf("[Papaya: an away turn. %s shared the chat %q on their Papaya %q with your person. "+
		"You answer here, on your person's machine and account, with NO access to that chat's machine or files: work only from the conversation below and your person's question. "+
		"Your answer is sent back into that chat as your person's away answer.]\n\nThe conversation so far (text only):\n%s\n\nYour person asks: %s",
		owner, fedDisplay(claim.Title, 100), l.Label, cmpOr(claim.Transcript, "(nothing yet)"), text)
	ack := s.chat.opts.Manager.Do(r.Context(), caller, agent.ClientCommand{
		Type: agent.CmdMessageSend, ClientID: "away-" + claim.Lease, ThreadID: mirror.ID, Text: prompt, Mode: agent.SendQueue,
	})
	if !ack.OK {
		release()
		writeError(w, http.StatusConflict, cmpOr(ack.Error, "your chat did not take the turn"))
		return
	}
	deadline := time.UnixMilli(claim.ExpiresAt)
	go s.awaitAway(context.WithoutCancel(r.Context()), fed, st, l, id, me, claim.Lease, mirror.ID, ack.RunID, deadline, release)
	writeJSON(w, http.StatusOK, map[string]string{"lease": claim.Lease, "mirror": mirror.ID, "runId": ack.RunID})
}

// awayMirror is the caller's own chat for away turns on shared chat id over
// l: found by its name, or made (on machine, in folder, with that agent and
// model; their defaults otherwise).
func (s *Server) awayMirror(r *http.Request, caller agent.Caller, sc scope, l setup.Link, id, title, machine, folder, kind, model, account string) (agent.Thread, error) {
	name := "away-" + l.Label + "-" + id
	if len(name) > 64 {
		name = name[:64]
	}
	ts, err := s.chat.opts.Store.ListThreads(r.Context(), store.ThreadFilter{Owners: []string{caller.Login}, IncludeSettled: true})
	if err != nil {
		return agent.Thread{}, errors.New("could not read your chats")
	}
	for _, t := range ts {
		if t.ArchivedAt == 0 && strings.EqualFold(t.Name, name) {
			return t, nil
		}
	}
	if machine == "" {
		cs := s.chatMachineList(sc)
		if len(cs) == 0 {
			return agent.Thread{}, errors.New("you have no machine to answer on; add one first")
		}
		machine = cs[0]
	}
	if kind == "" {
		kind = agent.KindClaude
	}
	body, _ := json.Marshal(createThreadRequest{Machine: machine, Cwd: folder, Agent: kind, Name: name, Model: model, Account: account})
	req := httptest.NewRequest(http.MethodPost, "/api/threads", bytes.NewReader(body)).WithContext(r.Context())
	for k, v := range r.Header {
		req.Header[k] = v
	}
	req = req.WithContext(r.Context())
	rec := httptest.NewRecorder()
	s.createThread(rec, req)
	if rec.Code/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
		return agent.Thread{}, fmt.Errorf("could not start your chat for it: %s", cmpOr(e.Error, http.StatusText(rec.Code)))
	}
	var t agent.Thread
	if err := json.Unmarshal(rec.Body.Bytes(), &t); err != nil || t.ID == "" {
		return agent.Thread{}, errors.New("your chat for it was made, but its answer was unreadable")
	}
	return t, nil
}

// awaitAway waits for the away run on the mirror chat, then sends its
// answer back (or releases the lease when it failed or ran out of time).
func (s *Server) awaitAway(ctx context.Context, fed *federation, st *setup.Store, l setup.Link, id, me, lease, mirror, runID string, deadline time.Time, release func()) {
	for time.Now().Before(deadline) {
		run, err := s.chat.opts.Store.GetRun(ctx, runID)
		if err == nil && !run.Status.Active() && run.Status != agent.RunQueued {
			if run.Status != agent.RunCompleted {
				release()
				return
			}
			answer := s.runAnswer(ctx, mirror, runID)
			if answer == "" {
				release()
				return
			}
			model := agentName(run.Agent, run.Model)
			if err := fed.do(ctx, st, l, http.MethodPost, fedPrefix+"shared/"+fedURLPath(id)+"/away/"+fedURLPath(lease),
				map[string]string{"for": me, "answer": answer, "model": model}, nil); err != nil {
				log.Printf("chat: away answer %s to %q not kept: %v", lease, l.Label, err)
			}
			return
		}
		select {
		case <-ctx.Done():
			release()
			return
		case <-time.After(AwayPollEvery):
		}
	}
	release()
}

// runAnswer is the last thing the agent said in run.
func (s *Server) runAnswer(ctx context.Context, threadID, runID string) string {
	items, _, err := s.chat.opts.Store.ListItems(ctx, threadID, 60, "")
	if err != nil {
		return ""
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Pos < items[j].Pos })
	text := ""
	for _, it := range items {
		if it.RunID != runID || it.Type != agent.ItemAssistantMessage {
			continue
		}
		var am agent.AssistantMessage
		if json.Unmarshal(it.Payload, &am) == nil && strings.TrimSpace(am.Text) != "" {
			text = am.Text
		}
	}
	return text
}

func agentName(kind, model string) string {
	name := map[string]string{agent.KindClaude: "Claude", agent.KindCodex: "Codex", agent.KindGemini: "Gemini"}[kind]
	if name == "" {
		name = kind
	}
	if model != "" && model != "default" {
		return name + " " + model
	}
	return name
}

// chatMachineList is the machines sc may start a chat on, by name.
func (s *Server) chatMachineList(sc scope) []string {
	var out []string
	for name := range s.chatAllowed() {
		if sc.member && !slices.Contains(sc.machines, name) {
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
