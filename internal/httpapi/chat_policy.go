package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/tsnode"
)

// Policy changes (docs/chat/12-review-resolutions.md T7).
//
// Every change to who may do what (the team, the machines, a device enrolled
// or removed, a person session ended) runs the same way, so the version fence
// at the commit of a decision (threads: Batch.ExpectPolicy) and the dequeue
// check of the socket writer cannot be crossed:
//
//  1. take the write side of the gate;
//  2. raise the store's policy version, durably, FIRST; if that fails the
//     change is refused with a 5xx and nothing of it is applied;
//  3. raise the in-memory generation;
//  4. apply and persist the change;
//  5. release the gate.
//
// Success is reported only after step 4, so never before the new version is
// durable. A change that fails in step 4 has raised the version for nothing,
// which only makes open sockets re-check: the safe direction.

// errPolicyNotRaised: step 2 failed, so the change was not made.
var errPolicyNotRaised = errors.New("the policy version could not be raised")

// errPolicyNotRaisedMsg is the answer to a change refused for that.
const errPolicyNotRaisedMsg = "the change could not be recorded, so nothing was changed; retry"

// policyChange runs apply as a policy change. apply receives the new version.
func (c *Chat) policyChange(ctx context.Context, apply func(version int64) error) error {
	c.writeGate()
	defer c.gate.Unlock()
	return c.policyChangeLocked(ctx, apply)
}

// policyChangeLocked is policyChange for a caller that already holds the
// gate's write side (it authorised the change under it).
func (c *Chat) policyChangeLocked(ctx context.Context, apply func(version int64) error) error {
	// The bump must not be half done because the client went away.
	v, err := c.opts.Store.BumpPolicyVersion(context.WithoutCancel(ctx))
	if err != nil {
		log.Printf("chat: policy version not raised, change refused: %v", err)
		return errPolicyNotRaised
	}
	c.gen.Add(1)
	if h := c.afterBump; h != nil {
		h()
	}
	err = apply(v)
	// Every voice call checks its device session again once the gate is
	// released (it waits for it): a revocation ends the call.
	calls.nudgeAll()
	// Every open sidebar re-checks visibility once the gate is released.
	c.wakeShells()
	return err
}

// policyChanges are the existing routes whose success changes who may do
// what: saving the team, saving the machine list, a machine joining itself
// (it becomes a machine Papaya runs work on, and its account may change).
var policyChanges = map[string]bool{
	"PUT /api/team":           true,
	"PUT /api/setup/machines": true,
	"POST /api/setup/join":    true,
}

// personOnlyChanges are the policy changes that are authority-bearing
// (12 T1: team, roles and machines): once the bootstrap is consumed they need
// a caller who may approve, and with chat on they always need the page's
// Origin. The join is not among them: the machine itself runs it, from a
// shell, with no browser and so no Origin, and it can only add or describe
// the calling machine, which makes that machine a worker, the safe
// direction. Device enrolment and removal check the same rules in their own
// handlers.
var personOnlyChanges = map[string]bool{
	"PUT /api/team":           true,
	"PUT /api/setup/machines": true,
}

// errNeedsPersonDevice is the refusal of an authority-bearing change made
// from a worker or without a live person session.
const errNeedsPersonDevice = "this change needs an enrolled device with an active session; make it from your enrolled device"

// chatPolicyBarrier makes the existing team, machine and join routes policy
// changes for chat (see the top of this file).
//
// Until the bootstrap is consumed (no device was ever enrolled) an admin's
// change to the team or the machines needs the admin role alone, as it
// always did, so an install that never enrols is unchanged. Once it is
// consumed it also needs a caller who may approve (12 T1), even if every
// device has since been removed: a program on a machine shares its person's
// tailnet login and must not be able to give itself machines.
func (s *Server) chatPolicyBarrier(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		if !policyChanges[key] {
			next.ServeHTTP(w, r)
			return
		}
		// A member is refused by the admin check, exactly as before; no
		// policy change is made for a request that cannot change anything.
		if tsnode.RoleFrom(r.Context()) == tsnode.RoleMember {
			next.ServeHTTP(w, r)
			return
		}
		if personOnlyChanges[key] && !s.browserOrigin(r) {
			writeError(w, http.StatusForbidden, "this needs the Papaya page")
			return
		}
		c := s.chat
		// Identified now, outside the gate: nothing dials under it.
		s.identifyFirst(r.Context())
		c.writeGate()
		defer c.gate.Unlock()
		if personOnlyChanges[key] && !s.mayChangePolicy(r) {
			log.Printf("chat: refused %s: no approving session on an enrolled person device", key)
			writeError(w, http.StatusForbidden, errNeedsPersonDevice)
			return
		}
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		var raised int64
		err := c.policyChangeLocked(r.Context(), func(version int64) error {
			raised = version
			next.ServeHTTP(sw, r)
			return nil
		})
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, errPolicyNotRaisedMsg)
			return
		}
		if sw.status >= 200 && sw.status < 300 {
			// Every open socket checks its person again now, not at its next
			// frame: a member removed from the team is cut off at once
			// (docs/chat/09-teams.md 9.2). The sockets wait for the gate.
			c.nudgeAll()
		}
		if key == "PUT /api/setup/machines" && sw.status >= 200 && sw.status < 300 {
			// A machine taken out of use takes its unrecorded quarantine
			// (latch, marker) and its start-up check with it, across the
			// version raised above and audited first.
			var by *connFacts
			if f, ok := factsOf(r); ok {
				by = &f
			}
			s.forgetRemovedLocked(r.Context(), raised, by)
			c.kickVerifier()
		}
	})
}

// acceptRefusal is why a caller may not accept new identities fresh of
// quarantined machines ("" when it may), with its refusal code
// (chat_codes.go). While a machine is quarantined nobody may approve, so
// this is the one decision made through the quarantine: an admin, on an
// enrolled device with a live session, whose node is not a machine Papaya
// runs work on (counting the identity each quarantined machine was verified
// as) and is none of the new identities either. Before the bootstrap is
// consumed the admin role alone decides, as for every authority-bearing
// change (mayChangePolicy). The caller holds the gate's write side.
func (s *Server) acceptRefusal(r *http.Request, fresh []setup.MachineID) (code, msg string) {
	st := s.store()
	f, ok := factsOf(r)
	if st == nil || !ok || f.member || f.node == "" {
		return refusalForbidden, "forbidden"
	}
	if !s.chat.opts.EnrolledApprovals {
		// Any device of an admin may accept, except one of the machines
		// being accepted.
		for _, n := range fresh {
			if n.NodeID == f.node {
				return refusalWorker, errAcceptSelf
			}
		}
		return "", ""
	}
	if st.BootstrapConsumed() {
		if _, enrolled := st.Device(f.node); !enrolled {
			return refusalNeedsSession, errNeedsPersonDevice
		}
		token := sessionToken(r)
		if token == nil || s.chat.sessionExpiry(token, f.login, f.node, s.chat.now()) == 0 {
			return refusalNeedsSession, errNeedsPersonDevice
		}
	}
	if s.workerNodeExcept(r.Context(), f, true) {
		return refusalWorker, errWorkerDevice
	}
	for _, n := range fresh {
		if n.NodeID == f.node {
			return refusalWorker, errAcceptSelf
		}
	}
	return "", ""
}

// Refusals of an acceptance.
const (
	errAcceptSelf  = "this device is one of the machines being accepted, so it cannot accept them; accept from another device"
	errAcceptMoved = "a machine changed while it was being checked; check again and retry"
)

// mayChangePolicy reports whether an admin's request r may go on to an
// authority-bearing change: before the bootstrap is consumed the admin role
// alone decides; after it, only a caller who may approve.
func (s *Server) mayChangePolicy(r *http.Request) bool {
	st := s.store()
	if st == nil || !st.BootstrapConsumed() {
		return true
	}
	f, ok := factsOf(r)
	if !ok {
		return false
	}
	// The barrier holds the gate's write side.
	caller, _, err := s.callerOfLocked(r.Context(), f, sessionToken(r))
	return err == nil && caller.MayApprove(s.chat.now().UnixMilli())
}

// callerSees is the visibility rule of chat for an agent.Caller, given to the
// thread manager: the caller's scope is read from the settings now (a member
// removed since sees nothing), then seesOwned decides.
func (s *Server) callerSees(c agent.Caller, t agent.Thread) bool {
	if c.Linked != nil {
		// A linked Papaya's agent (federation.go): only by the link's own
		// rule, never as anyone on this hub, whatever login it reports.
		return s.fedSees(c, t)
	}
	if c.TeamMessage && c.AgentOf != "" {
		// An agent's message to a teammate's chat (peerBackend.Send): both
		// on the team, now.
		b := peerBackend{s}
		return b.onTeam(c.Login) && b.onTeam(t.Owner)
	}
	sc := scope{user: c.Login, member: !c.Admin}
	if sc.member {
		st := s.store()
		if st == nil || !st.IsMember(c.Login) {
			return false
		}
		sc.machines = st.MemberMachines(c.Login)
	}
	return s.chatSees(sc, t)
}

// verifyMachinesRoute is POST /api/chat/machines/verify: every configured
// machine is identified again now, and the identities are listed. That only
// records what the endpoints and the tailnet answer, so the admin role is
// enough. With {"accept": [hosts]} it first takes the new identity of each
// named machine that is quarantined (Changed after a mismatch, or held by
// the fail-closed latch): that decides which node is a worker, so it is an
// authority-bearing policy change, like saving the machines, and the only
// way out of a quarantine.
//
// The acceptance looks each machine up OUTSIDE the gate, then, under the
// write side: authorises the caller (refusals carry a code, chat_codes.go:
// 403 needs_session, 403 worker, 403 forbidden), checks that no record moved
// since its lookup (409 forbidden: check again), raises the policy version
// first (503 when it cannot: nothing changed), saves the identities found and
// lifts their latches.
func (s *Server) verifyMachinesRoute(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Accept []string `json:"accept"`
	}
	if r.ContentLength != 0 {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	if len(req.Accept) > 0 && !s.acceptIdentities(w, r, req.Accept) {
		return
	}
	writeJSON(w, http.StatusOK, s.VerifyMachines(r.Context()))
}

// acceptIdentities is the acceptance of verifyMachinesRoute. It answers a
// refusal itself and returns false then.
func (s *Server) acceptIdentities(w http.ResponseWriter, r *http.Request, hosts []string) bool {
	c := s.chat
	type found struct {
		host  string
		snap  recordSnap
		fresh setup.MachineID
	}
	// The new identities, looked up before anything is decided and outside
	// the gate: the caller must not be any of them.
	var todo []found
	var fresh []setup.MachineID
	for _, h := range uniq(hosts) {
		h = normHost(h)
		snap := s.snapRecord(h)
		if !snap.had || !(snap.rec.Changed || c.isLatched(h)) {
			continue // not quarantined: nothing to accept
		}
		n, err := s.identify(r.Context(), h)
		if err != nil {
			log.Printf("chat: %s could not be identified for its acceptance: %v", h, err)
			continue // it stays quarantined; the answer lists it
		}
		todo = append(todo, found{host: h, snap: snap, fresh: n})
		fresh = append(fresh, n)
	}
	c.writeGate()
	defer c.gate.Unlock()
	if code, msg := s.acceptRefusal(r, fresh); code != "" {
		log.Printf("chat: refused an identity acceptance: %s", code)
		writeRefusal(w, http.StatusForbidden, code, msg)
		return false
	}
	if len(todo) == 0 {
		return true
	}
	// Under the write side only the first identification of a host with no
	// record can write, so a record that still matches its snapshot stays
	// so until the save below.
	for _, t := range todo {
		cur := s.snapRecord(t.host)
		if cur != t.snap {
			writeRefusal(w, http.StatusConflict, refusalForbidden, errAcceptMoved)
			return false
		}
	}
	err := c.policyChangeLocked(r.Context(), func(version int64) error {
		for _, t := range todo {
			saved, err := s.saveRecordIf(t.host, &t.snap, t.fresh, true)
			if err != nil {
				return err
			}
			if !saved {
				return errors.New("the record moved during the acceptance")
			}
			c.setLatch(t.host, false)
			c.clearPending(t.host)
			c.dropMarker(t.host)
		}
		if f, ok := factsOf(r); ok {
			c.audit(r.Context(), f, "machine.identity.accept", strings.Join(hosts, ","), version)
		}
		return nil
	})
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, errPolicyNotRaisedMsg)
		return false
	}
	return true
}

// StartPolicyEpoch raises the policy version once as this process starts,
// before chat serves anything or resumes a thread (chatwire.Start). Person
// sessions are kept in memory only, so every one the previous process held
// ended with it: that is a change to who may do what like any other ending
// of a session (DELETE /api/chat/session), and is recorded the same way.
// Without it, an outbox row a session decided before the restart would read
// as decided under the current version, and the dispatch gate
// (rowAuthority) would admit it although no session of its decider exists
// any more. A failure is returned: chat must not start then.
func (c *Chat) StartPolicyEpoch(ctx context.Context) error {
	return c.policyChange(ctx, func(version int64) error {
		c.auditOperator(ctx, "session.end.restart", "", "ok", version)
		return nil
	})
}
