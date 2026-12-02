package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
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
	return apply(v)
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
		if key == "PUT /api/team" && c.onePerson && s.addsAPerson(w, r) {
			writeError(w, http.StatusConflict, errPilotSecondPerson)
			return
		}
		c.writeGate()
		defer c.gate.Unlock()
		if personOnlyChanges[key] && !s.mayChangePolicy(r) {
			log.Printf("chat: refused %s: no approving session on an enrolled person device", key)
			writeError(w, http.StatusForbidden, errNeedsPersonDevice)
			return
		}
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		err := c.policyChangeLocked(r.Context(), func(int64) error {
			next.ServeHTTP(sw, r)
			return nil
		})
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, errPolicyNotRaisedMsg)
			return
		}
		if key == "PUT /api/setup/machines" && sw.status >= 200 && sw.status < 300 {
			c.kickVerifier()
		}
	})
}

// addsAPerson reports whether a team save r would leave the install with any
// team member, which in the single-person pilot is a second person (the one
// person is the admin). The body is read and put back for the handler; one
// that cannot be read is left for the handler to refuse.
func (s *Server) addsAPerson(w http.ResponseWriter, r *http.Request) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	r.Body = io.NopCloser(bytes.NewReader(raw))
	if err != nil {
		return false
	}
	var req struct {
		Members []json.RawMessage `json:"members"`
	}
	if json.Unmarshal(raw, &req) != nil {
		return false
	}
	return len(req.Members) > 0
}

// mayAcceptIdentities reports whether r may accept the new identities fresh
// of quarantined machines. While a machine is quarantined nobody may approve,
// so this is the one decision made through the quarantine: an admin, on an
// enrolled device with a live session, whose node is not a machine Papaya
// runs work on (counting the identity each quarantined machine was verified
// as) and is none of the new identities either.
func (s *Server) mayAcceptIdentities(r *http.Request, fresh []setup.MachineID) bool {
	st := s.store()
	f, ok := factsOf(r)
	if st == nil || !ok || f.member || f.node == "" {
		return false
	}
	if st.BootstrapConsumed() {
		if _, enrolled := st.Device(f.node); !enrolled {
			return false
		}
		token := sessionToken(r)
		if token == nil || s.chat.sessionExpiry(token, f.login, f.node, s.chat.now()) == 0 {
			return false
		}
	}
	if s.workerNodeExcept(r.Context(), f, true) {
		return false
	}
	for _, n := range fresh {
		if n.NodeID == f.node {
			return false
		}
	}
	return true
}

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
// named machine that was quarantined for answering differently: that decides
// which node is a worker, so it is an authority-bearing policy change, like
// saving the machines.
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
	if len(req.Accept) > 0 {
		c := s.chat
		c.writeGate()
		// The new identities, read before anything is decided: the caller
		// must not be any of them.
		var fresh []setup.MachineID
		for _, h := range req.Accept {
			if m, ok := s.recordedID(normHost(h)); ok && m.Changed {
				if n, err := s.identify(r.Context(), m.Host); err == nil {
					fresh = append(fresh, n)
				}
			}
		}
		if !s.mayAcceptIdentities(r, fresh) {
			c.gate.Unlock()
			writeError(w, http.StatusForbidden, errNeedsPersonDevice)
			return
		}
		err := c.policyChangeLocked(r.Context(), func(version int64) error {
			for _, n := range fresh {
				if err := s.saveID(n); err != nil {
					return err
				}
			}
			if f, ok := factsOf(r); ok {
				c.audit(r.Context(), f, "machine.identity.accept", strings.Join(req.Accept, ","), version)
			}
			return nil
		})
		c.gate.Unlock()
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, errPolicyNotRaisedMsg)
			return
		}
	}
	writeJSON(w, http.StatusOK, s.VerifyMachines(r.Context()))
}
