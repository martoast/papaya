package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	mimepkg "mime"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/attach"
	"github.com/martoast/papaya/internal/peers"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/store"
)

// Shared chats across linked Papayas (Alex, 2026-12-19: "multiplayer like
// Google Drive", first with Vel). The owner shares one chat, or a project
// (all its chats, new ones too), with a person on a linked Papaya, as a
// viewer or a collaborator (agent.Share). The session stays on the owner's
// hub and machines. The person's own hub lists it, and proxies:
//
//	owner's hub, to the linked hub's node (fedAdmit), for one of its people
//	("for" = their login, as that hub reports it):
//	  GET  /api/federation/v1/shared?for=          what is shared with them
//	  GET  /api/federation/v1/shared/{id}/items?for=&since=   the chat, live
//	  POST /api/federation/v1/shared/{id}/messages {for, text, clientId}
//	  POST /api/federation/v1/shared/{id}/interrupt {for}
//	  GET  /api/federation/v1/shared/{id}/media/{mid}?for=
//
//	the person's own hub, to them (browser):
//	  GET  /api/shared, and /api/shared/{link}/{id}/items|messages|interrupt|media/{mid}
//
//	the owner (browser): GET/POST /api/shares, DELETE /api/shares/{id}
//
// A collaborator's message reaches the agent as theirs, never the owner's
// (Linked.Person: no authority, a turn of at most auto mode, never steered
// into a running turn); it may stop the running turn too. Approvals and
// every setting stay the owner's. A viewer only reads.

// A refusal of the share itself (view only) is 422, never 403: 403 on this
// protocol means the hub refuses the link, and the caller marks it down.

// localShareLink stands for this hub's own team (Alex, 2026-12-19: Vel is a
// member of his Papaya): a chat shared with a team member over it is read
// and written by that member on this hub, through the same rules.
const localShareLink = "local"

func localLink() setup.Link { return setup.Link{ID: localShareLink, Label: "this Papaya"} }

// shareLink is the link a share names: the local one, or a linked Papaya.
func (s *Server) shareLink(id string) (setup.Link, bool) {
	if id == localShareLink {
		return localLink(), true
	}
	st := s.store()
	if st == nil {
		return setup.Link{}, false
	}
	l, ok := st.Link(id)
	return l, ok && l.ConfirmedAt != 0
}

// shareItemsMax is how many of a chat's newest items one read returns;
// shareItemMax the largest item handed over whole.
const (
	shareItemsMax = 60
	shareItemMax  = 48 << 10
)

// sharedChat is a chat as the person it is shared with sees it listed.
type sharedChat struct {
	Link      string `json:"link,omitempty"`
	LinkLabel string `json:"linkLabel,omitempty"`
	ID        string `json:"id"`
	Name      string `json:"name,omitempty"`
	Title     string `json:"title,omitempty"`
	Owner     string `json:"owner"`
	Agent     string `json:"agent"`
	Model     string `json:"model,omitempty"`
	Machine   string `json:"machine,omitempty"`
	Status    string `json:"status"`
	LastLine  string `json:"lastLine,omitempty"`
	UpdatedAt int64  `json:"updatedAt"`
	Role      string `json:"role"`
	Project   string `json:"project,omitempty"`
	// Seat: on this same Papaya, whether the owner lets this teammate answer
	// on their own account here, and whether they consented (P1).
	SeatAllowed   bool `json:"seatAllowed,omitempty"`
	SeatConsented bool `json:"seatConsented,omitempty"`
}

type sharedItems struct {
	Thread sharedChat   `json:"thread"`
	Items  []agent.Item `json:"items"`
}

// ---- the owner's side: shares ----

func (s *Server) listShares(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.projectCaller(w, r)
	if !ok {
		return
	}
	all, err := s.chat.opts.Store.ListShares(r.Context(), caller.Login)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the shares")
		return
	}
	q := r.URL.Query()
	out := []agent.Share{}
	for _, sh := range all {
		if (q.Get("threadId") != "" && (sh.Kind != "thread" || sh.TargetID != q.Get("threadId"))) ||
			(q.Get("projectId") != "" && (sh.Kind != "project" || sh.TargetID != q.Get("projectId"))) {
			continue
		}
		if sh.LinkID == localShareLink {
			sh.LinkLabel = "this Papaya"
		} else if st := s.store(); st != nil {
			if l, ok := st.Link(sh.LinkID); ok {
				sh.LinkLabel = l.Label
			}
		}
		out = append(out, sh)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) createShare(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.projectCaller(w, r)
	if !ok {
		return
	}
	var b struct {
		Kind     string `json:"kind"`
		TargetID string `json:"targetId"`
		LinkID   string `json:"linkId"`
		Login    string `json:"login"`
		Role     string `json:"role"`
		// AllowSeat: a teammate collaborator may run turns on their own
		// account on the owner's machine; default on for a teammate.
		AllowSeat *bool `json:"allowSeat"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: want {kind, targetId, linkId, login, role}")
		return
	}
	b.Login = strings.TrimSpace(b.Login)
	switch {
	case b.Kind != "thread" && b.Kind != "project":
		writeError(w, http.StatusBadRequest, `kind is "thread" or "project"`)
		return
	case b.Role != agent.ShareViewer && b.Role != agent.ShareCollaborator:
		writeError(w, http.StatusBadRequest, `role is "viewer" or "collaborator"`)
		return
	case !fedLogin(b.Login):
		writeError(w, http.StatusBadRequest, "login must be the person's tailnet login (an email address)")
		return
	}
	ctx := r.Context()
	st := s.store()
	if st == nil {
		writeError(w, http.StatusServiceUnavailable, "sharing is not available on this hub")
		return
	}
	var l setup.Link
	if b.LinkID == localShareLink {
		// A person on this Papaya's own team.
		if !st.IsMember(b.Login) && (s.auth == nil || !s.auth.IsAdmin(b.Login)) || strings.EqualFold(b.Login, caller.Login) {
			writeError(w, http.StatusBadRequest, "that login is not on this Papaya's team")
			return
		}
		l = localLink()
	} else {
		var ok bool
		if l, ok = st.Link(b.LinkID); !ok {
			writeError(w, http.StatusBadRequest, "no such linked Papaya")
			return
		}
	}
	if b.Kind == "thread" {
		t, err := s.chat.opts.Store.GetThread(ctx, b.TargetID)
		if err != nil || t.Owner != caller.Login || t.ArchivedAt != 0 {
			writeError(w, http.StatusNotFound, "no such chat")
			return
		}
		if t.Conductor {
			writeError(w, http.StatusBadRequest, "the Conductor runs all your chats; it is not shared")
			return
		}
	} else if p, err := s.chat.opts.Store.GetProject(ctx, b.TargetID); err != nil || p.Owner != caller.Login {
		writeError(w, http.StatusNotFound, "no such project")
		return
	}
	sh := agent.Share{ID: "sh_" + randHex(8), Owner: caller.Login, Kind: b.Kind, TargetID: b.TargetID, LinkID: l.ID, Login: b.Login, Role: b.Role, CreatedAt: s.chat.now().UnixMilli()}
	if l.ID == localShareLink && b.Role == agent.ShareCollaborator {
		sh.AllowSeat = b.AllowSeat == nil || *b.AllowSeat
	}
	if err := s.chat.opts.Store.AddShare(ctx, sh); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeError(w, http.StatusConflict, "already shared with that person; remove it first to change the role")
			return
		}
		writeError(w, http.StatusInternalServerError, "could not save the share")
		return
	}
	log.Printf("chat: %s shared %s %s with %s on %q as %s", caller.Login, b.Kind, b.TargetID, b.Login, l.Label, b.Role)
	sh.LinkLabel = l.Label
	writeJSON(w, http.StatusCreated, sh)
}

func (s *Server) deleteShare(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.projectCaller(w, r)
	if !ok {
		return
	}
	all, err := s.chat.opts.Store.ListShares(r.Context(), caller.Login)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the shares")
		return
	}
	for _, sh := range all {
		if sh.ID == r.PathValue("id") {
			if err := s.chat.opts.Store.DeleteShare(r.Context(), sh.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusInternalServerError, "could not remove the share")
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	writeError(w, http.StatusNotFound, "no such share")
}

// shareRole is the role person login on link l holds on chat t ("" for
// none): a share of the chat, or of its project, by its owner; the higher
// of the two.
func (s *Server) shareRole(ctx context.Context, l setup.Link, login string, t agent.Thread) string {
	if t.ArchivedAt != 0 || t.DeletingAt != 0 || t.Conductor || login == "" {
		return ""
	}
	all, err := s.chat.opts.Store.ListShares(ctx, t.Owner)
	if err != nil {
		return ""
	}
	role := ""
	for _, sh := range all {
		if sh.LinkID != l.ID || !strings.EqualFold(sh.Login, login) {
			continue
		}
		if (sh.Kind == "thread" && sh.TargetID == t.ID) || (sh.Kind == "project" && t.ProjectID != "" && sh.TargetID == t.ProjectID) {
			if role == "" || sh.Role == agent.ShareCollaborator {
				role = sh.Role
			}
		}
	}
	return role
}

// sharedOver reports whether chat t is shared with anyone over link l as a
// collaborator (a queued message of theirs still goes out).
func (s *Server) sharedOver(ctx context.Context, l setup.Link, t agent.Thread) bool {
	all, err := s.chat.opts.Store.ListShares(ctx, t.Owner)
	if err != nil {
		return false
	}
	for _, sh := range all {
		if sh.LinkID == l.ID && sh.Role == agent.ShareCollaborator && s.shareRole(ctx, l, sh.Login, t) == agent.ShareCollaborator {
			return true
		}
	}
	return false
}

func (s *Server) sharedChatOf(ctx context.Context, t agent.Thread, role string) sharedChat {
	c := sharedChat{ID: t.ID, Name: t.Name, Title: t.Title, Owner: t.Owner, Agent: t.Agent, Model: t.Model,
		Machine: cmpOr(t.MachineName, t.Machine), Status: string(t.Status), LastLine: t.LastLine, UpdatedAt: t.UpdatedAt, Role: role}
	if t.ProjectID != "" {
		if p, err := s.chat.opts.Store.GetProject(ctx, t.ProjectID); err == nil {
			c.Project = p.Name
		}
	}
	return c
}

// ---- the owner's side: what the linked hub asks ----

// fedShareFor admits the linked hub and reads the person ("for") it asks for.
func (s *Server) fedShareFor(w http.ResponseWriter, r *http.Request, login string) (setup.Link, string, bool) {
	l, _, ok := s.fedAdmit(w, r, true)
	if !ok {
		return l, "", false
	}
	if login == "" {
		login = r.URL.Query().Get("for")
	}
	if !fedLogin(login) || s.chat == nil || s.chat.opts.Store == nil {
		writeError(w, http.StatusBadRequest, "for must be a login")
		return l, "", false
	}
	return l, login, true
}

// fedSharedChat is chat id when it is shared with login over l, and the role.
func (s *Server) fedSharedChat(w http.ResponseWriter, r *http.Request, l setup.Link, login string) (agent.Thread, string, bool) {
	t, err := s.chat.opts.Store.GetThread(r.Context(), r.PathValue("id"))
	role := ""
	if err == nil {
		role = s.shareRole(r.Context(), l, login, t)
	}
	if role == "" {
		writeError(w, http.StatusNotFound, "no such shared chat")
		return agent.Thread{}, "", false
	}
	return t, role, true
}

func (s *Server) fedShared(w http.ResponseWriter, r *http.Request) {
	l, login, ok := s.fedShareFor(w, r, "")
	if !ok {
		return
	}
	ts, err := s.chat.opts.Store.ListThreads(r.Context(), store.ThreadFilter{IncludeSettled: true})
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "could not read the chats")
		return
	}
	out := []sharedChat{}
	for _, t := range ts {
		if role := s.shareRole(r.Context(), l, login, t); role != "" {
			out = append(out, s.sharedChatOf(r.Context(), t, role))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) fedSharedItems(w http.ResponseWriter, r *http.Request) {
	l, login, ok := s.fedShareFor(w, r, "")
	if !ok {
		return
	}
	s.sharedItemsCore(w, r, l, login)
}

func (s *Server) sharedItemsCore(w http.ResponseWriter, r *http.Request, l setup.Link, login string) {
	t, role, ok := s.fedSharedChat(w, r, l, login)
	if !ok {
		return
	}
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	items, _, err := s.chat.opts.Store.ListItems(r.Context(), t.ID, shareItemsMax, "")
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "could not read the chat")
		return
	}
	out := sharedItems{Thread: s.sharedChatOf(r.Context(), t, role), Items: []agent.Item{}}
	if l.ID == localShareLink {
		out.Thread.SeatAllowed, out.Thread.SeatConsented = s.chat.seatState(r.Context(), t, login)
	}
	size := 0
	for _, it := range items {
		if it.UpdatedAt <= since {
			continue
		}
		if len(it.Payload) > shareItemMax {
			// Too large to hand over whole (a long tool output): its place.
			it.Payload = json.RawMessage(`{"text":"(too large to show here)","truncated":true}`)
		}
		size += len(it.Payload)
		if size > fedMaxAnswer-(64<<10) {
			break
		}
		out.Items = append(out.Items, it)
	}
	sort.Slice(out.Items, func(i, j int) bool { return out.Items[i].Pos < out.Items[j].Pos })
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) fedSharedMessage(w http.ResponseWriter, r *http.Request) {
	var m struct {
		For      string `json:"for"`
		Text     string `json:"text"`
		ClientID string `json:"clientId"`
	}
	if err := decodeStrict(w, r, fedMaxRequest, &m); err != nil {
		writeError(w, http.StatusBadRequest, "invalid message")
		return
	}
	l, login, ok := s.fedShareFor(w, r, m.For)
	if !ok {
		return
	}
	s.sharedMessageCore(w, r, l, login, m.Text, m.ClientID)
}

func (s *Server) sharedMessageCore(w http.ResponseWriter, r *http.Request, l setup.Link, login, text, clientID string, drv ...*agent.Driver) {
	m := struct{ Text, ClientID string }{text, clientID}
	t, role, ok := s.fedSharedChat(w, r, l, login)
	if !ok {
		return
	}
	switch {
	case role != agent.ShareCollaborator:
		writeError(w, http.StatusUnprocessableEntity, "this chat is shared with you to view only")
		return
	case strings.TrimSpace(m.Text) == "" || len(m.Text) > peers.MaxMessageBytes:
		writeError(w, http.StatusBadRequest, "text is required (and not too long)")
		return
	case !fedToken(m.ClientID):
		writeError(w, http.StatusBadRequest, "clientId is required")
		return
	}
	policy, err := s.chat.opts.Store.PolicyVersion(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "could not check access; retry")
		return
	}
	var d peers.Delivery
	if len(drv) > 0 && drv[0] != nil {
		// A teammate's message with its own model (P1): the thread judges
		// it (DriverCheck), and its run is paid by whoever owns the account.
		if l.ID != localShareLink {
			writeError(w, http.StatusUnprocessableEntity, "a person on a linked Papaya answers with the owner's model for now")
			return
		}
		ack := s.chat.opts.Manager.Do(r.Context(), s.sharedCaller(l, login, policy), agent.ClientCommand{
			Type: agent.CmdMessageSend, ClientID: "share-" + m.ClientID, ThreadID: t.ID, Text: m.Text, Mode: agent.SendQueue, Driver: drv[0],
		})
		if !ack.OK {
			code := http.StatusConflict
			if ack.Code == "forbidden" {
				code = http.StatusUnprocessableEntity
			}
			writeError(w, code, cmpOr(ack.Error, "the message was not taken"))
			return
		}
		d = peers.Delivery{To: peers.ThreadName(t), Kind: "chat", Delivery: "queued", RunID: ack.RunID}
		writeJSON(w, http.StatusOK, fedDelivery{To: d.To, RunID: d.RunID, Delivery: d.Delivery})
		return
	}
	d, _, err = peerBackend{s: s}.deliverID(r.Context(), s.sharedCaller(l, login, policy), target{chat: &t}, m.Text, agent.SendQueue, "share-"+m.ClientID)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	log.Printf("chat: shared chat %s: message from %s on %q, run %s", t.ID, login, l.Label, d.RunID)
	writeJSON(w, http.StatusOK, fedDelivery{To: d.To, RunID: d.RunID, Delivery: d.Delivery})
}

// sharedCaller is a collaborator on linked hub l writing in a shared chat.
func (s *Server) sharedCaller(l setup.Link, login string, policy int64) agent.Caller {
	hub := l.Label
	principal := fedLoginPrefix + l.ID
	if l.ID == localShareLink {
		hub = "" // a teammate on this same Papaya
		// The sender in the principal: a row of theirs is let through only
		// while the chat is still shared with them (fedRowAllowed).
		principal = fedLoginPrefix + localShareLink + ":" + login
	}
	return agent.Caller{
		Login:   principal,
		AgentOf: fedSenderID(l.ID, "share:"+login), AgentName: login,
		Policy: policy,
		Linked: &agent.LinkedSender{Link: l.ID, Hub: hub, Owner: login, HubOwner: l.Owner, Person: true},
	}
}

func (s *Server) fedSharedInterrupt(w http.ResponseWriter, r *http.Request) {
	var m struct {
		For string `json:"for"`
	}
	if err := decodeStrict(w, r, 4<<10, &m); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	l, login, ok := s.fedShareFor(w, r, m.For)
	if !ok {
		return
	}
	s.sharedInterruptCore(w, r, l, login)
}

func (s *Server) sharedInterruptCore(w http.ResponseWriter, r *http.Request, l setup.Link, login string) {
	t, role, ok := s.fedSharedChat(w, r, l, login)
	if !ok {
		return
	}
	if role != agent.ShareCollaborator {
		writeError(w, http.StatusUnprocessableEntity, "this chat is shared with you to view only")
		return
	}
	policy, _ := s.chat.opts.Store.PolicyVersion(r.Context())
	ack := s.chat.opts.Manager.Do(r.Context(), s.sharedCaller(l, login, policy), agent.ClientCommand{
		Type: agent.CmdRunInterrupt, ClientID: clientID(), ThreadID: t.ID,
	})
	if !ack.OK {
		writeError(w, http.StatusConflict, cmpOr(ack.Error, "could not stop it"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) fedSharedMedia(w http.ResponseWriter, r *http.Request) {
	l, login, ok := s.fedShareFor(w, r, "")
	if !ok {
		return
	}
	s.sharedMediaCore(w, r, l, login)
}

func (s *Server) sharedMediaCore(w http.ResponseWriter, r *http.Request, l setup.Link, login string) {
	t, _, ok := s.fedSharedChat(w, r, l, login)
	if !ok {
		return
	}
	mid := r.PathValue("mid")
	if attach.ValidID(mid) && s.chat.opts.Attachments != nil {
		// A file a person attached to a message in it.
		a, err := s.chat.opts.Store.GetAttachment(r.Context(), mid)
		if err != nil || a.ThreadID != t.ID {
			writeError(w, http.StatusNotFound, "no such file")
			return
		}
		f, err := s.chat.opts.Attachments.Open(a.Path)
		if err != nil {
			writeError(w, http.StatusNotFound, "no such file")
			return
		}
		defer f.Close()
		typ := "application/octet-stream"
		if a.Kind == agent.AttachImage && slices.Contains(agent.ImageTypes, a.Mime) {
			typ = a.Mime
		}
		w.Header().Set("Content-Type", typ)
		w.Header().Set("Content-Disposition", disposition("attachment", a.Name))
		w.WriteHeader(http.StatusOK)
		_, _ = io.Copy(w, io.LimitReader(f, MaxShareBytes))
		return
	}
	if !agent.ValidMediaID(mid) || s.chat.opts.Media == nil {
		writeError(w, http.StatusNotFound, "no such file")
		return
	}
	m, err := s.chat.opts.Store.GetMedia(r.Context(), mid)
	if err != nil || m.ThreadID != t.ID {
		writeError(w, http.StatusNotFound, "no such file")
		return
	}
	f, err := s.chat.opts.Media.Open(m.Path)
	if err != nil {
		writeError(w, http.StatusNotFound, "no such file")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", m.Mime)
	w.Header().Set("Content-Disposition", disposition("attachment", m.Name))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, io.LimitReader(f, MaxShareBytes))
}

// ---- the person's own hub: what is shared with them ----

// sharedLinks are this hub's mutual links, for the caller.
func (s *Server) sharedLinks(w http.ResponseWriter, r *http.Request) (*federation, *setup.Store, []setup.Link, string, bool) {
	f, ok := factsOf(r)
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden")
		return nil, nil, nil, "", false
	}
	sc, err := s.scopeFor(f)
	if err != nil {
		writeError(w, http.StatusForbidden, "forbidden")
		return nil, nil, nil, "", false
	}
	fed, st := s.federation(), s.store()
	if fed == nil || st == nil {
		return nil, st, nil, sc.user, true
	}
	var out []setup.Link
	for _, l := range st.Links() {
		if l.ConfirmedAt != 0 {
			out = append(out, l)
		}
	}
	return fed, st, out, sc.user, true
}

func (s *Server) listShared(w http.ResponseWriter, r *http.Request) {
	fed, st, links, me, ok := s.sharedLinks(w, r)
	if !ok {
		return
	}
	out := []sharedChat{}
	// Shared with them by people on this same Papaya.
	if s.chat != nil && s.chat.opts.Store != nil {
		if ts, err := s.chat.opts.Store.ListThreads(r.Context(), store.ThreadFilter{IncludeSettled: true}); err == nil {
			for _, t := range ts {
				if t.Owner == me {
					continue
				}
				if role := s.shareRole(r.Context(), localLink(), me, t); role != "" {
					c := s.sharedChatOf(r.Context(), t, role)
					c.Link, c.LinkLabel = localShareLink, "this Papaya"
					c.SeatAllowed, c.SeatConsented = s.chat.seatState(r.Context(), t, me)
					out = append(out, c)
				}
			}
		}
	}
	for _, l := range links {
		var got []sharedChat
		ctx, cancel := context.WithTimeout(r.Context(), fedListTimeout)
		err := fed.do(ctx, st, l, http.MethodGet, fedPrefix+"shared?for="+url.QueryEscape(me), nil, &got)
		cancel()
		if err != nil {
			continue // an older or unreachable hub shares nothing now
		}
		for _, c := range got {
			if !fedToken(c.ID) {
				continue
			}
			c.Link, c.LinkLabel = l.ID, l.Label
			c.Name, c.Title, c.Owner = fedDisplay(c.Name, 100), fedDisplay(c.Title, 200), fedDisplay(c.Owner, 200)
			c.LastLine, c.Project = fedDisplay(c.LastLine, 300), fedDisplay(c.Project, 100)
			out = append(out, c)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// sharedTarget is the link and remote chat id of a /api/shared/{link}/{id} call.
func (s *Server) sharedTarget(w http.ResponseWriter, r *http.Request) (*federation, *setup.Store, setup.Link, string, string, bool) {
	fed, st, links, me, ok := s.sharedLinks(w, r)
	if !ok {
		return nil, nil, setup.Link{}, "", "", false
	}
	id := r.PathValue("id")
	if r.PathValue("link") == localShareLink && fedToken(id) {
		return fed, st, localLink(), id, me, true
	}
	for _, l := range links {
		if l.ID == r.PathValue("link") && fedToken(id) {
			return fed, st, l, id, me, true
		}
	}
	writeError(w, http.StatusNotFound, "no such shared chat")
	return nil, nil, setup.Link{}, "", "", false
}

func fedProxyError(w http.ResponseWriter, err error) {
	var fe fedError
	if errors.As(err, &fe) {
		writeError(w, fe.code, fe.msg)
		return
	}
	writeError(w, http.StatusBadGateway, "the other Papaya did not answer: "+err.Error())
}

func (s *Server) sharedItemsProxy(w http.ResponseWriter, r *http.Request) {
	fed, st, l, id, me, ok := s.sharedTarget(w, r)
	if !ok {
		return
	}
	if l.ID == localShareLink {
		s.sharedItemsCore(w, r, l, me)
		return
	}
	var got sharedItems
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	if err := fed.do(r.Context(), st, l, http.MethodGet, fmt.Sprintf("%sshared/%s/items?for=%s&since=%d", fedPrefix, fedURLPath(id), url.QueryEscape(me), since), nil, &got); err != nil {
		fedProxyError(w, err)
		return
	}
	got.Thread.Link, got.Thread.LinkLabel = l.ID, l.Label
	writeJSON(w, http.StatusOK, got)
}

func (s *Server) sharedMessageProxy(w http.ResponseWriter, r *http.Request) {
	fed, st, l, id, me, ok := s.sharedTarget(w, r)
	if !ok {
		return
	}
	var b struct {
		Text     string        `json:"text"`
		ClientID string        `json:"clientId"`
		Driver   *agent.Driver `json:"driver"`
	}
	if err := decodeStrict(w, r, fedMaxRequest, &b); err != nil {
		writeError(w, http.StatusBadRequest, "invalid message")
		return
	}
	if !fedToken(b.ClientID) {
		b.ClientID = randHex(12)
	}
	if l.ID == localShareLink {
		s.sharedMessageCore(w, r, l, me, b.Text, b.ClientID, b.Driver)
		return
	}
	if b.Driver != nil {
		writeError(w, http.StatusUnprocessableEntity, "a chat on a linked Papaya answers with its owner's model for now")
		return
	}
	var got fedDelivery
	if err := fed.do(r.Context(), st, l, http.MethodPost, fedPrefix+"shared/"+fedURLPath(id)+"/messages", map[string]string{"for": me, "text": b.Text, "clientId": b.ClientID}, &got); err != nil {
		fedProxyError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, got)
}

func (s *Server) sharedInterruptProxy(w http.ResponseWriter, r *http.Request) {
	fed, st, l, id, me, ok := s.sharedTarget(w, r)
	if !ok {
		return
	}
	if l.ID == localShareLink {
		s.sharedInterruptCore(w, r, l, me)
		return
	}
	if err := fed.do(r.Context(), st, l, http.MethodPost, fedPrefix+"shared/"+fedURLPath(id)+"/interrupt", map[string]string{"for": me}, nil); err != nil {
		fedProxyError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) sharedMediaProxy(w http.ResponseWriter, r *http.Request) {
	fed, st, l, id, me, ok := s.sharedTarget(w, r)
	if !ok {
		return
	}
	if l.ID == localShareLink {
		s.sharedMediaCore(w, r, l, me)
		return
	}
	mid := r.PathValue("mid")
	if !agent.ValidMediaID(mid) && !attach.ValidID(mid) {
		writeError(w, http.StatusNotFound, "no such file")
		return
	}
	raw := &fedRawAnswer{max: MaxShareBytes}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	if err := fed.do(ctx, st, l, http.MethodGet, fmt.Sprintf("%sshared/%s/media/%s?for=%s", fedPrefix, fedURLPath(id), fedURLPath(mid), url.QueryEscape(me)), nil, raw); err != nil {
		fedProxyError(w, err)
		return
	}
	mime := raw.mime
	if !slices.Contains(MediaTypes, mime) && !slices.Contains(agent.ImageTypes, mime) {
		mime = "application/octet-stream"
	}
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Type", mime)
	how := "inline"
	if agent.MediaKind(mime) == "file" {
		how = "attachment"
	}
	name := "file"
	mimeParse := mimepkg.ParseMediaType
	if _, params, err := mimeParse(raw.disposition); err == nil && params["filename"] != "" {
		name = params["filename"]
	}
	h.Set("Content-Disposition", disposition(how, name))
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	_, _ = w.Write(raw.data)
}

// sharedSeatConsent is POST /api/shared/local/{id}/seat {consent}: the
// teammate agrees (or no longer agrees) that their own sign-in may run on
// the owner's machine while their turns in this chat run, where the owner
// and the owner's agents there could read it (P1). Recorded on every share
// that lets them answer on their own account in this chat.
func (s *Server) sharedSeatConsent(w http.ResponseWriter, r *http.Request) {
	_, _, l, _, me, ok := s.sharedTarget(w, r)
	if !ok {
		return
	}
	if l.ID != localShareLink {
		writeError(w, http.StatusNotFound, "no such shared chat")
		return
	}
	var b struct {
		Consent bool `json:"consent"`
	}
	if err := decodeStrict(w, r, 1<<10, &b); err != nil {
		writeError(w, http.StatusBadRequest, `expected {"consent": true}`)
		return
	}
	t, role, ok := s.fedSharedChat(w, r, l, me)
	if !ok {
		return
	}
	shares := s.chat.seatShares(r.Context(), t, me)
	if role != agent.ShareCollaborator || len(shares) == 0 {
		writeError(w, http.StatusUnprocessableEntity, "the owner has not allowed your own account in this chat")
		return
	}
	for _, sh := range shares {
		if err := s.chat.opts.Store.SetShareSeatConsent(r.Context(), sh.ID, b.Consent); err != nil {
			writeError(w, http.StatusInternalServerError, "could not record it")
			return
		}
	}
	log.Printf("chat: %s %s their own sign-in on %s's machine for chat %s", me, map[bool]string{true: "allowed", false: "withdrew"}[b.Consent], t.Owner, t.ID)
	writeJSON(w, http.StatusOK, map[string]bool{"seatConsented": b.Consent})
}
