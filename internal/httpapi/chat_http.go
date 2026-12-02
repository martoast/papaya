package httpapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
)

// Every id in a chat request is resolved to its thread and owner on the
// server, and checked against the caller's scope, before anything is read or
// returned (docs/chat/12-review-resolutions.md T2). A thread, item or cursor
// the caller may not see answers exactly as a missing one does.

// storeAllThreads lists every thread, archived and settled included.
var storeAllThreads = store.ThreadFilter{IncludeArchived: true, IncludeSettled: true}

// notFoundBody is the one answer for "missing" and "not yours".
const notFoundBody = "not found"

// chatSees is the visibility rule of chat, which is the terminal rule
// (seesOwned): a member sees their own threads while the thread's machine is
// still one of theirs; an admin sees their own and the team members' threads,
// never another admin's. The thread manager's own check is looser (owner or
// any admin), so every chat route and socket command applies this one before
// it calls the manager.
func (s *Server) chatSees(sc scope, t agent.Thread) bool {
	if sc.user == "" || t.Owner == "" {
		return false
	}
	return s.seesOwned(sc, t.Owner, t.Machine)
}

// visibleThread resolves a thread id for sc. found=false means "answer as
// missing"; err is a storage failure.
func (s *Server) visibleThread(ctx context.Context, sc scope, id string) (agent.Thread, bool, error) {
	if id == "" {
		return agent.Thread{}, false, nil
	}
	t, err := s.chat.opts.Store.GetThread(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return agent.Thread{}, false, nil
	}
	if err != nil {
		return agent.Thread{}, false, err
	}
	if !s.chatSees(sc, t) {
		return agent.Thread{}, false, nil
	}
	return t, true, nil
}

// sidebar is what the shell snapshot and GET /api/threads show: the threads
// sc may see, newest activity first, and the watermark the list was read at.
func (s *Server) sidebar(ctx context.Context, sc scope) ([]agent.Thread, int64, error) {
	all, err := s.chat.opts.Store.ListThreads(ctx, storeAllThreads)
	if err != nil {
		return nil, 0, err
	}
	// The watermark is the newest sequence of any thread, seen or not: every
	// event committed after this read has a higher one, so a poll from here
	// misses nothing.
	var seq int64
	out := []agent.Thread{}
	for _, t := range all {
		seq = max(seq, t.LastSeq)
		if t.ArchivedAt == 0 && s.chatSees(sc, t) {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b agent.Thread) int {
		return cmp.Or(cmp.Compare(b.UpdatedAt, a.UpdatedAt), cmp.Compare(a.ID, b.ID))
	})
	return out, seq, nil
}

// machinesFor is the machine list of the sidebar: the host picker's own list
// (GET /api/hosts), with every scope rule it applies, as agent.Machine rows.
// It runs that handler on r rather than restating its rules here.
func (s *Server) machinesFor(r *http.Request) []agent.Machine {
	rec := httptest.NewRecorder()
	s.listHosts(rec, r)
	out := []agent.Machine{}
	if rec.Code != http.StatusOK {
		return out
	}
	var hosts []Host
	if err := json.Unmarshal(rec.Body.Bytes(), &hosts); err != nil {
		log.Printf("chat: read the host list: %v", err)
		return out
	}
	for _, h := range hosts {
		out = append(out, agent.Machine{Name: h.Name, Online: h.Online})
	}
	return out
}

// ThreadList is GET /api/threads: the shell snapshot for a client with no
// socket.
type ThreadList struct {
	Seq      int64           `json:"seq"`
	Threads  []agent.Thread  `json:"threads"`
	Machines []agent.Machine `json:"machines"`
}

func (s *Server) listThreads(w http.ResponseWriter, r *http.Request) {
	f, ok := factsOf(r)
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	sc, err := s.scopeFor(f)
	if err != nil {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	ts, seq, err := s.sidebar(r.Context(), sc)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the threads")
		return
	}
	writeJSON(w, http.StatusOK, ThreadList{Seq: seq, Threads: ts, Machines: s.machinesFor(r)})
}

// createThreadRequest is the body of POST /api/threads.
type createThreadRequest struct {
	Machine  string `json:"machine"`
	SSHUser  string `json:"sshUser"`
	Cwd      string `json:"cwd"`
	Agent    string `json:"agent"`
	Name     string `json:"name"`
	Model    string `json:"model"`
	PermMode string `json:"permMode"`
}

func (s *Server) createThread(w http.ResponseWriter, r *http.Request) {
	f, ok := factsOf(r)
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	var req createThreadRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	req.Machine, req.SSHUser, req.Cwd = strings.TrimSpace(req.Machine), strings.TrimSpace(req.SSHUser), strings.TrimSpace(req.Cwd)
	switch {
	case req.Machine == "" || req.Cwd == "":
		writeError(w, http.StatusBadRequest, "machine and cwd are required")
		return
	case req.Agent != agent.KindClaude:
		writeError(w, http.StatusBadRequest, "agent must be claude")
		return
	case req.PermMode != "" && req.PermMode != agent.ModePlan && agent.ModeRank(req.PermMode) == 0:
		writeError(w, http.StatusBadRequest, "unknown permMode")
		return
	case req.PermMode == agent.ModePlan && !planModeAvailable():
		// A well-formed request for what the pilot does not offer (see
		// chat_caps.go): refused before anything is resolved or written.
		writeError(w, http.StatusUnprocessableEntity, errPlanModeUnavailable)
		return
	case len(req.Name) > 64 || len(req.Model) > 128 || len(req.Cwd) > 4096 || strings.ContainsAny(req.Cwd+req.Name+req.Model, "\x00\r\n"):
		writeError(w, http.StatusBadRequest, "a field is too long or holds a control character")
		return
	}
	caller, sc, err := s.callerOf(r.Context(), f, sessionToken(r))
	if err != nil {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	// The machine and account rules of terminal tabs, unchanged (scope.go):
	// a member only on their machines, as the account each is set up with.
	host, acct, msg, ok := s.memberTarget(sc, req.Machine, req.SSHUser)
	if !ok {
		writeError(w, http.StatusForbidden, msg)
		return
	}
	if acct == "" {
		acct = s.sshUserFor(host)
	}
	if acct == "" {
		writeError(w, http.StatusBadRequest, noAccountMessage(host))
		return
	}
	if s.opts.HostAllowed != nil && !s.opts.HostAllowed(host) {
		writeError(w, http.StatusForbidden, "that host is not permitted")
		return
	}
	if s.opts.SSHUserAllowed != nil && !s.opts.SSHUserAllowed(acct) {
		writeError(w, http.StatusForbidden, "that remote user is not permitted")
		return
	}
	// Above auto is authority-bearing (12 T1). The manager checks this as
	// well; it is refused here before anything is claimed.
	if agent.ModeRank(req.PermMode) > agent.ModeRank(agent.ModeAuto) && !caller.MayApprove(s.chat.now().UnixMilli()) {
		writeError(w, http.StatusForbidden, "full access needs an enrolled device with an active session")
		return
	}
	// A name the owner already uses on a live thread would make the creation
	// fail after the claim below; it is refused before anything is written.
	if req.Name != "" {
		taken, err := s.nameTaken(r.Context(), caller.Login, req.Name)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not read the threads")
			return
		}
		if taken {
			writeError(w, http.StatusBadRequest, "you already have an agent with that name")
			return
		}
	}
	// One owner per machine account (12 T3), keyed by the canonical machine
	// and the EFFECTIVE OS identity there, so two names for one account are
	// one claim. When the identity cannot be resolved nothing is created and
	// nothing is claimed: falling back to the typed name would let a second
	// name for an account escape its owner.
	canon := s.canonMachine(host)
	uid, err := s.chat.opts.Accounts.EffectiveUser(r.Context(), canon, acct)
	if err == nil && strings.TrimSpace(uid) == "" {
		err = errors.New("the machine reported no identity for that account")
	}
	if err != nil {
		log.Printf("chat: refused a thread on %s: the account's identity is unknown: %v", canon, err)
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	// The claim is the last step that can refuse, so every check that can
	// fail has passed before it is written. The store has no way to release
	// a claim; if CreateThread below still fails (a storage error, or a name
	// taken by a concurrent request since the check above), the claim stays
	// with this owner. That window is stated in the progress note.
	// The holder is never told: it would name another person.
	_, claimed, err := s.chat.opts.Store.ClaimMachineAccount(r.Context(), canon, uid, caller.Login)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not claim the account")
		return
	}
	if !claimed {
		writeError(w, http.StatusConflict, "that account on that machine belongs to someone else; use another account")
		return
	}
	// The machine hosts an agent from now on: a worker from now on.
	s.chat.addThreadHost(host)
	t, err := s.chat.opts.Threads.CreateThread(r.Context(), caller, threads.ThreadSpec{
		Name: req.Name, Machine: host, SSHUser: acct, Cwd: req.Cwd, Agent: req.Agent, Model: req.Model, PermMode: req.PermMode,
	})
	switch {
	case errors.Is(err, threads.ErrForbidden):
		writeError(w, http.StatusForbidden, "forbidden")
		return
	case errors.Is(err, threads.ErrInvalid):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "could not create the thread")
		return
	}
	writeJSON(w, http.StatusCreated, t)
}

// nameTaken reports whether owner already has a live thread called name, as
// the store's uniqueness rule counts it (per owner, not archived, any case).
func (s *Server) nameTaken(ctx context.Context, owner, name string) (bool, error) {
	ts, err := s.chat.opts.Store.ListThreads(ctx, store.ThreadFilter{Owners: []string{owner}, IncludeSettled: true})
	if err != nil {
		return false, err
	}
	for _, t := range ts {
		if t.Owner == owner && t.ArchivedAt == 0 && strings.EqualFold(t.Name, name) {
			return true, nil
		}
	}
	return false, nil
}

// HistoryPage is GET /api/threads/{id}/history.
type HistoryPage struct {
	Items      []agent.Item `json:"items"`
	NextCursor string       `json:"nextCursor,omitempty"`
}

func (s *Server) threadHistory(w http.ResponseWriter, r *http.Request) {
	f, ok := factsOf(r)
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	sc, err := s.scopeFor(f)
	if err != nil {
		writeError(w, http.StatusNotFound, notFoundBody)
		return
	}
	// Visibility first: nothing about a hidden thread, not even whether its
	// parameters parse, is answered differently from a missing one.
	t, found, err := s.visibleThread(r.Context(), sc, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the thread")
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, notFoundBody)
		return
	}
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "limit must be a positive number")
			return
		}
		limit = min(n, maxHistoryPage)
	}
	items, next, err := s.chat.opts.Store.ListItems(r.Context(), t.ID, limit, r.URL.Query().Get("cursor"))
	if err != nil {
		// The store refuses a cursor of another thread (and a malformed one).
		// It is answered as a missing thread, so a cursor tells nothing about
		// the thread it came from.
		writeError(w, http.StatusNotFound, notFoundBody)
		return
	}
	if items == nil {
		items = []agent.Item{}
	}
	writeJSON(w, http.StatusOK, HistoryPage{Items: items, NextCursor: next})
}

func (s *Server) getItem(w http.ResponseWriter, r *http.Request) {
	f, ok := factsOf(r)
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	sc, err := s.scopeFor(f)
	if err != nil {
		writeError(w, http.StatusNotFound, notFoundBody)
		return
	}
	it, err := s.chat.opts.Store.GetItem(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, notFoundBody)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the item")
		return
	}
	if _, found, err := s.visibleThread(r.Context(), sc, it.ThreadID); err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the thread")
		return
	} else if !found {
		writeError(w, http.StatusNotFound, notFoundBody)
		return
	}
	writeJSON(w, http.StatusOK, it)
}
