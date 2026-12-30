package httpapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
	"github.com/martoast/papaya/internal/vault"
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
	if isTargetKey(t.Machine) {
		// The thread's machine is a verified identity: a member sees it
		// while one of their machines is recorded as that identity.
		if sc.member {
			return t.Owner == sc.user && s.memberHasTarget(sc, t.Machine)
		}
		return s.seesOwned(sc, t.Owner, "")
	}
	return s.seesOwned(sc, t.Owner, t.Machine)
}

// memberHasTarget reports whether one of a member's machines is recorded with
// the verified identity key target.
func (s *Server) memberHasTarget(sc scope, target string) bool {
	for _, name := range sc.machines {
		if m, ok := s.recordedID(s.preciseHost(name)); ok && claimKey(m) == target {
			return true
		}
	}
	return false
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
	if !s.chatSees(sc, t) || t.DeletingAt != 0 {
		// A thread being deleted is answered as missing already.
		return agent.Thread{}, false, nil
	}
	return t, true, nil
}

// shellThread resolves a thread id for the sidebar: as visibleThread, but a
// thread being deleted is found (it is listed, as being deleted, until it is
// gone; nothing else may reach it).
func (s *Server) shellThread(ctx context.Context, sc scope, id string) (agent.Thread, bool, error) {
	t, err := s.chat.opts.Store.GetThread(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return agent.Thread{}, false, nil
	}
	if err != nil {
		return agent.Thread{}, false, err
	}
	return t, s.chatSees(sc, t), nil
}

// sidebar is what the shell snapshot and GET /api/threads show: the threads
// sc may see, newest activity first, and the watermark the list was read at.
// Threads being deleted are among them (agent.AttentionDeleting).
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
		// A thread being deleted stays listed (its attention says so)
		// until it is gone.
		if t.ArchivedAt == 0 && s.chatSees(sc, t) {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b agent.Thread) int {
		return cmp.Or(cmp.Compare(b.UpdatedAt, a.UpdatedAt), cmp.Compare(a.ID, b.ID))
	})
	return out, seq, nil
}

// machinesForScope is the machine list of the sidebar: the host picker's own
// rules (hostsForScope), with every scope rule applied fresh, as agent.Machine rows.
func (s *Server) machinesForScope(ctx context.Context, sc scope) []agent.Machine {
	return s.machinesFromSnapshot(s.tailnetPeers(ctx), sc)
}

func (s *Server) machinesFromSnapshot(snap peerSnapshot, sc scope) []agent.Machine {
	hosts := s.hostsFromSnapshot(snap, sc)
	out := make([]agent.Machine, 0, len(hosts))
	for _, h := range hosts {
		out = append(out, agent.Machine{Name: h.Name, Online: h.Online, Chat: s.machineChat(h.Name)})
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
	for range 3 {
		var gen int64
		if s.chat != nil {
			s.chat.gate.RLock()
			gen = s.chat.gen.Load()
		}
		sc, err := s.scopeFor(f)
		if s.chat != nil {
			s.chat.gate.RUnlock()
		}
		if err != nil {
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}
		var machines []agent.Machine
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			machines = s.machinesForScope(r.Context(), sc)
		}()
		ts, seq, err := s.sidebar(r.Context(), sc)
		wg.Wait()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not read the threads")
			return
		}
		body, err := json.Marshal(ThreadList{Seq: seq, Threads: sidebarThreads(ts), Machines: machines})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not encode the threads")
			return
		}
		if s.chat == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body)
			return
		}
		// Final policy/scope check held across the bounded response write so no
		// revocation can complete between checking policy and flushing bytes.
		timeout := s.chat.opts.SocketWriteTimeout
		if timeout <= 0 {
			timeout = defaultHandoffTimeout
		}
		rc := http.NewResponseController(w)
		s.chat.gate.RLock()
		moved := s.chat.gen.Load() != gen
		var scopeErr error
		if !moved {
			_, scopeErr = s.scopeFor(f)
		}
		if moved {
			s.chat.gate.RUnlock()
			continue
		}
		if scopeErr != nil {
			s.chat.gate.RUnlock()
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}
		_ = rc.SetWriteDeadline(time.Now().Add(timeout))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
		_ = rc.Flush()
		_ = rc.SetWriteDeadline(time.Time{})
		s.chat.gate.RUnlock()
		return
	}
	writeError(w, http.StatusServiceUnavailable, "policy changed; retry")
}

// deleteThread is DELETE /api/threads/{id}, for the thread's owner only
// (threads.Manager.DeleteThread): the thread is marked deleting with the
// caller's authority, its agent stopped and the stop confirmed, its runner
// state on the machine removed and the removal confirmed, its account claim
// released when no other thread needs it, and the thread with everything
// recorded for it leaves the store (files the agent wrote are never
// touched). Answers:
//
//	204                   the deletion completed within the request; every
//	                      open sidebar is told the thread is gone
//	202 DeletePending     accepted, not finished: a step waits (the machine
//	                      cannot be reached, the stop or the removal is not
//	                      confirmed yet); the hub retries, and the sidebar
//	                      lists the thread as being deleted until it is gone
//	404                   missing, not the caller's own, or already deleted
//	403 {"error"}         the caller's access changed or ended while it
//	                      was being decided (nothing was changed)
//	403 {"error","code":"delete_off"}
//	                      deleting chats is switched off on this hub
//	                      (pilotDeleteThread); nothing was looked at
func (s *Server) deleteThread(w http.ResponseWriter, r *http.Request) {
	if s.chat == nil || !s.chat.deleteThread {
		// Switched off (pilotDeleteThread, PAPAYA_CHAT_DELETE): refused
		// before any lookup, so nothing is read, written or sent to a
		// machine. A deletion already under way carries on regardless.
		writeRefusal(w, http.StatusForbidden, refusalDeleteOff, "deleting chats is switched off on this hub")
		return
	}
	f, ok := factsOf(r)
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	c := s.chat
	caller, _, err := s.callerOf(r.Context(), f, sessionToken(r))
	if err != nil {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	id := r.PathValue("id")
	if c.opts.Manager == nil {
		writeError(w, http.StatusServiceUnavailable, "threads cannot be deleted by this hub")
		return
	}
	out, err := c.opts.Manager.DeleteThread(r.Context(), caller, id)
	switch {
	case errors.Is(err, threads.ErrNotFound):
		writeError(w, http.StatusNotFound, "no such thread")
		return
	case errors.Is(err, threads.ErrForbidden):
		writeError(w, http.StatusForbidden, strings.TrimPrefix(err.Error(), threads.ErrForbidden.Error()+": "))
		return
	case r.Context().Err() != nil:
		return // the caller went away; the deletion carries on
	case err != nil:
		log.Printf("chat: delete thread %s: %v", id, err)
		writeError(w, http.StatusInternalServerError, "the thread could not be deleted; try again")
		return
	case !out.Done:
		writeJSON(w, http.StatusAccepted, DeletePending{Status: "deleting", Machine: out.Machine, Text: out.Status})
		return
	}
	c.threadRemoved(id)
	w.WriteHeader(http.StatusNoContent)
}

// DeletePending is the body of a 202 answer to DELETE /api/threads/{id}.
type DeletePending struct {
	Status  string `json:"status"`            // "deleting"
	Machine string `json:"machine,omitempty"` // what it waits for; "" when the hub retries on its own
	Text    string `json:"text"`              // what the sidebar shows, e.g. "Deleting: waiting for <machine>"
}

// createThreadRequest is the body of POST /api/threads.
type createThreadRequest struct {
	Machine  string `json:"machine"`
	SSHUser  string `json:"sshUser"`
	Cwd      string `json:"cwd"`
	Agent    string `json:"agent"`
	Name     string `json:"name"`
	Model    string `json:"model"`
	Effort   string `json:"effort"`
	PermMode string `json:"permMode"`
	// Account, when set, is a sign-in the hub holds ("hub:<id>",
	// agent.HubAccountPrefix) granted to the machine; empty is the
	// machine's own sign-in.
	Account string `json:"account"`
	// Conductor makes the chat the caller's Conductor (chat_conductor.go):
	// at most one per person; a second answers 409 with the first's id.
	Conductor bool `json:"conductor"`
	// ProjectID files the new chat in one of the caller's projects.
	ProjectID string `json:"projectId"`
	// ProjectLead makes it the project's lead chat (one per project).
	ProjectLead bool `json:"projectLead"`
}

func (s *Server) createThread(w http.ResponseWriter, r *http.Request) {
	f, ok := factsOf(r)
	if !ok {
		log.Printf("chat: refused a new thread: no tailnet identity on the request")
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
	req.Machine = s.dialHost(req.Machine) // a shared-in machine's short name: its full name
	switch {
	case req.Machine == "":
		writeError(w, http.StatusBadRequest, "machine is required")
		return
	case req.Cwd != "" && !path.IsAbs(req.Cwd) && req.Cwd != runner.ScratchPlaceholder:
		// An empty folder means the account's home there (resolveAccount);
		// a relative one would depend on where the agent happens to start.
		writeError(w, http.StatusBadRequest, "cwd must be an absolute path, or empty for the account's home folder")
		return
	case !s.chat.agentOffered(req.Agent):
		writeError(w, http.StatusBadRequest, "agent must be one of: "+strings.Join(s.chat.agentKinds(), ", "))
		return
	case req.Agent != agent.KindClaude && req.PermMode == agent.ModeFull:
		// Such a kind keeps the mode it starts in and cannot be brought down
		// for a sender who may not run full access (threads/mode.go).
		writeError(w, http.StatusBadRequest, "full access is not available for "+req.Agent+" chats yet")
		return
	case req.PermMode != "" && req.PermMode != agent.ModePlan && agent.ModeRank(req.PermMode) == 0:
		writeError(w, http.StatusBadRequest, "unknown permMode")
		return
	case req.PermMode == agent.ModePlan && !planModeAvailable():
		// A well-formed request for what the pilot does not offer (see
		// chat_caps.go): refused before anything is resolved or written.
		writeError(w, http.StatusUnprocessableEntity, errPlanModeUnavailable)
		return
	case len(req.Name) > 64 || len(req.Model) > 128 || len(req.Effort) > 32 || len(req.Cwd) > 4096 || strings.ContainsAny(req.Cwd+req.Name+req.Model+req.Effort, "\x00\r\n"):
		writeError(w, http.StatusBadRequest, "a field is too long or holds a control character")
		return
	}
	c := s.chat
	ctx := r.Context()
	caller, sc, err := s.callerOf(ctx, f, sessionToken(r))
	if err != nil {
		log.Printf("chat: refused a new thread: caller: %v", err)
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if req.Conductor {
		if id, err := s.conductorOf(ctx, caller.Login); err != nil {
			writeError(w, http.StatusInternalServerError, "could not read the threads")
			return
		} else if id != "" {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "you already have a Conductor", "code": "conductor_exists", "threadId": id})
			return
		}
		if req.Name == "" {
			req.Name = "Conductor"
		}
	}
	host, acct, code, msg := s.threadTarget(sc, req)
	if code != 0 {
		writeError(w, code, msg)
		return
	}
	// Above auto is authority-bearing (12 T1). The manager checks this as
	// well; it is refused here before anything is resolved or claimed.
	full := agent.ModeRank(req.PermMode) > agent.ModeRank(agent.ModeAuto)
	if full && !caller.MayApprove(c.now().UnixMilli()) {
		writeError(w, http.StatusForbidden, errFullNeedsApprover)
		return
	}
	// A name the owner already uses on a live thread would make the creation
	// fail after the claim below; it is refused before anything is written.
	if req.ProjectID != "" {
		if req.Conductor {
			writeError(w, http.StatusBadRequest, "the Conductor is not put in a project")
			return
		}
		if p, err := c.opts.Store.GetProject(ctx, req.ProjectID); err != nil || p.Owner != caller.Login {
			writeError(w, http.StatusBadRequest, "no such project")
			return
		}
		if req.ProjectLead {
			if lead, err := s.projectLead(ctx, caller.Login, req.ProjectID); err != nil {
				writeError(w, http.StatusInternalServerError, "could not read the chats")
				return
			} else if lead != "" {
				writeError(w, http.StatusConflict, "that project already has a lead")
				return
			}
		}
	} else if req.ProjectLead {
		writeError(w, http.StatusBadRequest, "a project lead needs its projectId")
		return
	}
	if req.Name != "" {
		taken, err := s.nameTaken(ctx, caller.Login, req.ProjectID, req.Name)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not read the threads")
			return
		}
		if taken {
			writeError(w, http.StatusBadRequest, "you already have an agent with that name here")
			return
		}
	}
	// Chat runs only on machines selected for it (chat_machines.go). A host
	// that names a configured machine is decided here, before anything is
	// identified, dialled, written or claimed; any other spelling (an
	// address) is decided on the machine its identity resolves to, below,
	// before any connection is made.
	if name, configured, ok := s.chatAllowedName(host); configured && !ok {
		writeRefusal(w, http.StatusForbidden, refusalMachineNotAllowed, errMachineNotAllowed(name))
		return
	}
	// One stable target identity (12 T3): the claim, the account's
	// resolution and the thread's execution target all use the canonical
	// target of the machine's verified identity, never the spelling typed.
	// A machine whose identity is not verified is quarantined.
	canon, id, err := s.canonicalTarget(ctx, host)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if !s.chatAllowed()[canon] {
		writeRefusal(w, http.StatusForbidden, refusalMachineNotAllowed, errMachineNotAllowed(canon))
		return
	}
	// One source of truth (Alex, 2026-12-05): every provider runs on a hub
	// account; with none chosen, the hub's first usable one for that agent.
	// A team member's chats never run on the hub's (the admin's) accounts.
	// A person's own accounts are theirs to use too (P1); another's never.
	pooled := s.chat.PooledAccounts(caller.Login)
	if owner, hub, ok := s.chat.accountOwner(req.Account); hub && (!ok || (owner == "" && !pooled) || (owner != "" && !strings.EqualFold(owner, caller.Login))) {
		if owner == "" {
			writeError(w, http.StatusForbidden, errPooledForMember)
		} else {
			writeError(w, http.StatusForbidden, "that account is someone else's")
		}
		return
	}
	if req.Account == "" && s.chat.opts.ProviderAccounts != nil && s.chat.opts.ProviderAccounts.Vault != nil {
		for _, in := range s.chat.opts.ProviderAccounts.Vault.For(req.Agent, canon) {
			if !s.chat.DefaultAccountFor(caller.Login, in.Owner) {
				continue
			}
			if in.State != vault.StateNeedsSignIn {
				req.Account = agent.HubAccountPrefix + in.ID
				break
			}
		}
	}
	if msg := s.hubAccountUsable(req.Account, req.Agent, canon); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	// The thread's execution target is the verified identity itself, never a
	// name (chat_target.go).
	target := claimKey(id)
	// One owner per machine account, keyed by the EFFECTIVE OS identity
	// there, so two names for one account are one claim. It is resolved over
	// a connection checked against the verified identity on the connection
	// itself; one that reaches another machine quarantines it and nothing is
	// sent. When the identity cannot be resolved nothing is created and
	// nothing is claimed: falling back to the typed name would let a second
	// name escape its owner.
	uid, home, code, err := s.resolveAccount(ctx, target, acct, req.Agent, req.Cwd == "")
	if err != nil {
		log.Printf("chat: refused a thread on %s: %v", canon, err)
		if errors.As(err, new(errNotReady)) {
			writeRefusal(w, code, refusalMachineNotReady, err.Error())
			return
		}
		writeError(w, code, err.Error())
		return
	}
	// An account another person's terminal tabs already use is shared: chat
	// is refused there (12 T3, final).
	if msg := s.sharedAccount(ctx, caller.Login, canon, target, acct, uid); msg != "" {
		writeError(w, http.StatusConflict, msg)
		return
	}

	// The remote lookups above took time, during which the caller's
	// authority may have been revoked. Everything is authorised again with a
	// caller built now, under the gate's read side, which is held across
	// the claim and the creation (12 T7): no policy change can land between
	// this check and the thread existing.
	c.gate.RLock()
	defer c.gate.RUnlock()
	now, sc, err := s.callerOfLocked(ctx, f, sessionToken(r))
	if err != nil {
		log.Printf("chat: refused a new thread on %s: caller at the claim: %v", canon, err)
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if now.Policy != caller.Policy {
		writeError(w, http.StatusForbidden, errAccessChanged)
		return
	}
	if h2, a2, code, _ := s.threadTarget(sc, req); code != 0 || h2 != host || a2 != acct {
		writeError(w, http.StatusForbidden, errAccessChanged)
		return
	}
	if full && !now.MayApprove(c.now().UnixMilli()) {
		writeError(w, http.StatusForbidden, errFullNeedsApprover)
		return
	}
	caller = now

	// The claim is the last step that can refuse. The journal records it
	// until its thread exists, so a claim stranded by a failure (or a crash)
	// is reported (chat_claims.go). The holder is never told: it would name
	// another person.
	// The identity must still be the verified one: a quarantine since the
	// lookup above refuses the claim.
	if cur, ok := s.recordedID(id.Host); !ok || cur.Changed || !cur.SameEndpoint(id) || c.isLatched(id.Host) {
		writeError(w, http.StatusConflict, errQuarantined{canon}.Error())
		return
	}
	// And still selected for chat: a change of the selection (a policy
	// transition) since the check above is before this read side.
	if !s.chatAllowed()[canon] {
		writeRefusal(w, http.StatusForbidden, refusalMachineNotAllowed, errMachineNotAllowed(canon))
		return
	}
	key := target
	p := pendingClaim{Machine: target, Key: key, Account: uid, Owner: caller.Login, At: c.now().UnixMilli()}
	if err := c.claims.begin(p); err != nil {
		log.Printf("chat: claim journal: %v", err)
		writeError(w, http.StatusInternalServerError, "could not claim the account")
		return
	}
	_, claimed, err := c.opts.Store.ClaimMachineAccount(ctx, key, uid, caller.Login)
	if err != nil || !claimed {
		c.claims.end(p)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not claim the account")
		} else {
			writeError(w, http.StatusConflict, "that account on that machine belongs to someone else; use another account")
		}
		return
	}
	// The machine hosts an agent from now on: a worker from now on.
	c.addThreadHost(target)
	// The read side is held here: the manager's commit gate must not take it
	// again (Chat.CommitGate).
	cwd := cmp.Or(req.Cwd, home)
	t, err := c.opts.Threads.CreateThread(withReadSideHeld(ctx), caller, threads.ThreadSpec{
		Name: req.Name, Machine: target, SSHUser: acct, Cwd: cwd, Agent: req.Agent, Model: req.Model, Effort: req.Effort, PermMode: req.PermMode,
		Account: req.Account, Conductor: req.Conductor, ProjectID: req.ProjectID, ProjectLead: req.ProjectLead,
	})
	if err != nil {
		c.claimFailed(ctx, p)
	}
	switch {
	case errors.Is(err, threads.ErrForbidden):
		// The full reason stays in the log (it may name other machines);
		// the caller is told a stable reason about its own request (Sol).
		log.Printf("chat: refused a new thread on %s: %v", canon, err)
		writeError(w, http.StatusForbidden, s.createRefusal(err, canon))
		return
	case errors.Is(err, threads.ErrInvalid):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "could not create the thread")
		return
	}
	c.claims.end(p)
	writeJSON(w, http.StatusCreated, t)
}

// Refusals of a thread creation.
const (
	errFullNeedsApprover = "full access needs an enrolled device with an active session"
	errAccessChanged     = "your access changed while the thread was being set up; retry"
)

// resolveAccount resolves the effective identity of acct on target over a
// checked connection (DialTarget), its home folder too when wantHome (a
// thread created with no folder opens there), and, on the same connection,
// asks ChatOptions.Prepare whether chat work can run there. code is the HTTP
// status of a refusal: 409 for a quarantined target, 503 otherwise.
func (s *Server) resolveAccount(ctx context.Context, target, acct, agentKind string, wantHome bool) (uid, home string, code int, err error) {
	conn, err := s.dialTarget(ctx, target, acct)
	if err != nil {
		var q errQuarantined
		if errors.As(err, &q) {
			return "", "", http.StatusConflict, err
		}
		return "", "", http.StatusServiceUnavailable, err
	}
	defer conn.Close()

	// Run only read-only checks concurrently on the single verified connection
	// (at most 3 concurrent opens: uid, optional home, optional read-only probe,
	// strictly below runner's defaultMaxPendingOpens=4), joining all goroutines
	// before conn closes and preserving exact error precedence (uid -> home ->
	// prepare). Any write/install (PrepareTarget when the probe reports not yet
	// installed, or when the preparer has no read-only probe) runs only after
	// UID and home validation succeed.
	var (
		wg         sync.WaitGroup
		uidErr     error
		homeErr    error
		probeErr   error
		probeReady bool
	)
	prober, canProbe := s.chat.opts.Prepare.(TargetProber)
	wg.Add(1)
	go func() {
		defer wg.Done()
		uid, uidErr = s.chat.opts.Accounts.EffectiveUser(ctx, conn)
		if uidErr == nil && strings.TrimSpace(uid) == "" {
			uidErr = errors.New("the machine reported no identity for that account")
		}
	}()
	if wantHome {
		wg.Add(1)
		go func() {
			defer wg.Done()
			home, homeErr = s.chat.opts.Accounts.HomeDir(ctx, conn)
			if homeErr == nil && !path.IsAbs(home) {
				homeErr = fmt.Errorf("the machine reported %q, not an absolute path", clipText(home, 200))
			}
		}()
	}
	if canProbe {
		wg.Add(1)
		go func() {
			defer wg.Done()
			probeReady, probeErr = prober.ProbeTarget(ctx, conn, agentKind)
		}()
	}
	wg.Wait()

	if uidErr != nil {
		return "", "", http.StatusServiceUnavailable, uidErr
	}
	if homeErr != nil {
		return "", "", http.StatusServiceUnavailable,
			fmt.Errorf("cannot find the home folder of %s on %s: %w; choose a folder for the thread", acct, conn.Host, homeErr)
	}
	if probeErr != nil {
		return "", "", http.StatusServiceUnavailable, errNotReady{fmt.Errorf("chat cannot run on %s: %w", conn.Host, probeErr)}
	}
	if p := s.chat.opts.Prepare; p != nil && !probeReady {
		if err := p.PrepareTarget(ctx, conn, agentKind); err != nil {
			return "", "", http.StatusServiceUnavailable, errNotReady{fmt.Errorf("chat cannot run on %s: %w", conn.Host, err)}
		}
	}
	return uid, home, 0, nil
}

// errNotReady is a refusal of ChatOptions.Prepare: the machine is reached
// and the account known, but chat work cannot run there until the person
// fixes what the message says.
type errNotReady struct{ err error }

func (e errNotReady) Error() string { return e.err.Error() }
func (e errNotReady) Unwrap() error { return e.err }

// clipText bounds what a machine said before it goes into a message.
func clipText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// threadTarget applies the machine and account rules of terminal tabs,
// unchanged (scope.go), to a creation: a member only on their machines, as
// the account each is set up with. code is 0 when it passes.
func (s *Server) threadTarget(sc scope, req createThreadRequest) (host, acct string, code int, msg string) {
	host, acct, msg, ok := s.memberTarget(sc, req.Machine, req.SSHUser)
	if !ok {
		return "", "", http.StatusForbidden, msg
	}
	if acct == "" {
		acct = s.sshUserFor(host)
	}
	if acct == "" {
		return "", "", http.StatusBadRequest, noAccountMessage(host)
	}
	if s.opts.HostAllowed != nil && !s.opts.HostAllowed(host) {
		return "", "", http.StatusForbidden, "that host is not permitted"
	}
	if s.opts.SSHUserAllowed != nil && !s.opts.SSHUserAllowed(acct) {
		return "", "", http.StatusForbidden, "that remote user is not permitted"
	}
	return host, acct, 0, ""
}

// nameTaken reports whether owner already has a live thread called name, as
// the store's uniqueness rule counts it (per owner, not archived, any case).
func (s *Server) nameTaken(ctx context.Context, owner, project, name string) (bool, error) {
	ts, err := s.chat.opts.Store.ListThreads(ctx, store.ThreadFilter{Owners: []string{owner}, IncludeSettled: true})
	if err != nil {
		return false, err
	}
	for _, t := range ts {
		if t.Owner == owner && t.ArchivedAt == 0 && t.ProjectID == project && strings.EqualFold(t.Name, name) {
			return true, nil
		}
	}
	return false, nil
}

// HistoryPage is GET /api/threads/{id}/history.
type HistoryPage struct {
	Runs       []agent.Run  `json:"runs,omitempty"`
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
	var runs []agent.Run
	if paged, ok := s.chat.opts.Store.(interface {
		PageRuns(context.Context, string, []agent.Item) ([]agent.Run, error)
	}); ok {
		runs, err = paged.PageRuns(r.Context(), t.ID, items)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not read the earlier turns")
			return
		}
	}
	writeJSON(w, http.StatusOK, HistoryPage{Items: items, Runs: runs, NextCursor: next})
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

// createRefusal is what the caller of a refused thread creation is told: its
// own standing as the manager said it, or whether the machine it chose is the
// one Papaya is still waiting for; never the install's list of machines.
func (s *Server) createRefusal(err error, canon string) string {
	msg := err.Error()
	for _, own := range []string{threads.MsgExpired, threads.MsgPolicyMoved} {
		if strings.HasSuffix(msg, own) {
			return own
		}
	}
	latched, pending := s.chat.heldHosts()
	if len(latched) == 0 && slices.Contains(pending, canon) {
		return "this machine has not answered since Papaya started; try again once it is online"
	}
	return "Papaya is not taking new chats right now; try again shortly"
}
