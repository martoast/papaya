package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/tsnode"
)

// Who is calling (docs/chat/12-review-resolutions.md T1).
//
// An agent running on a machine reaches Papaya with the same tailnet login as
// the person who owns that machine, so a login never decides who may approve.
// An agent.Caller is built here, and only here, from facts the server holds:
// the identity and role the tailnet middleware attached, the stable node id
// WhoIs reported for the connection, the devices enrolled in settings, the
// machines Papaya runs work on, the person session minted for that login on
// that node, and the store's policy version. Nothing a client sends (a
// header, a field, a query) enters it.

// sessionCookie names the person-session cookie.
const sessionCookie = "papaya_chat_session"

// connFacts are the facts about a connection that cannot change while it is
// open: who the tailnet says is calling, from which node.
type connFacts struct {
	login  string
	member bool // the middleware matched a team member, not an admin
	// node is the tailnet's stable id for the calling node (WhoIs); "" when
	// unknown. Names are never used to recognise a node: they can collide
	// across tailnets and be aliased.
	node string
}

// factsOf reads the connection facts the middleware attached to r.
func factsOf(r *http.Request) (connFacts, bool) {
	login, ok := tsnode.UserFrom(r.Context())
	if !ok {
		return connFacts{}, false
	}
	return connFacts{login: login, member: tsnode.RoleFrom(r.Context()) == tsnode.RoleMember, node: tsnode.NodeIDFrom(r.Context())}, true
}

// errNoLongerMember: the caller may no longer use chat at all (a teammate
// removed from the team while connected, or chat switched off by the
// single-person pilot); a socket that meets it ends.
var errNoLongerMember = errors.New("no longer on the team")

// errChatOff: the single-person pilot finds more than one person.
var errChatOff = fmt.Errorf("%w: chat is off", errNoLongerMember)

// scopeFor is the terminal scope of a connection, read fresh from the
// settings: a member removed from the team since has none.
func (s *Server) scopeFor(f connFacts) (scope, error) {
	if s.chatOff() != "" {
		return scope{}, errChatOff
	}
	sc := scope{user: f.login, member: f.member}
	if !f.member {
		return sc, nil
	}
	st := s.store()
	if st == nil || !st.IsMember(f.login) {
		return scope{}, errNoLongerMember
	}
	sc.machines = st.MemberMachines(f.login)
	return sc, nil
}

// authority is everything that decides what one caller may do now: the
// agent.Caller (team membership and role, the node and whether it is a
// person's device or a worker, the person session, the store's policy
// version), the terminal scope, and why it may or may not approve here
// (agent.Approval*). It is always captured whole, under the read side of the
// policy gate, so it is either entirely before a policy transition or
// entirely after it (12 T7): a transition holds the write side from its
// durable version bump to the end of its change, so no authority can pair an
// old device, session, role or machine verification with the new version, or
// the reverse.
type authority struct {
	caller   agent.Caller
	sc       scope
	approval string
}

// callerOf builds the agent.Caller for one request or one socket frame, from
// the connection's facts and the person-session token it presented (nil when
// none). It takes the gate's read side: the caller must not hold the gate.
func (s *Server) callerOf(ctx context.Context, f connFacts, token []byte) (agent.Caller, scope, error) {
	a, err := s.authorise(ctx, f, token)
	return a.caller, a.sc, err
}

// authorise is the one way an authority is built by a caller that does not
// hold the gate: every socket frame, every queued command as it starts, the
// hello recomputation, the HTTP routes and a session's mint go through it.
func (s *Server) authorise(ctx context.Context, f connFacts, token []byte) (authority, error) {
	c := s.chat
	c.readGate(f.login)
	defer c.gate.RUnlock()
	return s.authoriseLocked(ctx, f, token)
}

// callerOfLocked is callerOf for a caller that already holds the gate, on
// either side: a policy change authorising itself under the write side, or
// a thread creation re-authorising under the read side it holds across its
// claim and creation. (Taking the read side again there could deadlock
// behind a waiting writer.)
func (s *Server) callerOfLocked(ctx context.Context, f connFacts, token []byte) (agent.Caller, scope, error) {
	a, err := s.authoriseLocked(ctx, f, token)
	return a.caller, a.sc, err
}

// authoriseLocked builds the authority. The caller holds the gate.
// Everything that can change is read again: membership, enrolment, whether
// the node now hosts work, whether approvals are paused, the session and the
// policy version.
func (s *Server) authoriseLocked(ctx context.Context, f connFacts, token []byte) (authority, error) {
	a, err := s.buildAuthority(ctx, f, token)
	if h := s.chat.callerBuilt; h != nil {
		h(f.login, a.caller, err)
	}
	return a, err
}

func (s *Server) buildAuthority(ctx context.Context, f connFacts, token []byte) (authority, error) {
	sc, err := s.scopeFor(f)
	if err != nil {
		return authority{}, err
	}
	policy, err := s.chat.opts.Store.PolicyVersion(ctx)
	if err != nil {
		return authority{}, err
	}
	c := agent.Caller{Login: f.login, Admin: !f.member, Node: f.node, NodeRole: agent.NodeWorker, Policy: policy}
	paused, worker := s.machineStanding(ctx, f, false)
	_, enrolled := s.deviceOf(f.node)
	if enrolled && !paused && !worker {
		c.NodeRole = agent.NodePerson
		if token != nil {
			c.SessionExpiresAt = s.chat.sessionExpiry(token, f.login, f.node, s.chat.now())
		}
	}
	a := authority{caller: c, sc: sc}
	switch {
	case c.MayApprove(s.chat.now().UnixMilli()):
		a.approval = agent.ApprovalHere
	case paused:
		// Nobody may approve until an admin resolves a machine (or the
		// fail-closed latch is lifted): confirming would not help.
		a.approval = agent.ApprovalPaused
	case !enrolled || worker:
		a.approval = agent.ApprovalOtherDevice
	default:
		a.approval = agent.ApprovalConfirm
	}
	return a, nil
}

// deviceOf is the enrolled device with node id node, if any.
func (s *Server) deviceOf(node string) (setup.Device, bool) {
	st := s.store()
	if node == "" || st == nil {
		return setup.Device{}, false
	}
	return st.Device(node)
}

// personNode reports whether the calling node is a person's device: its node
// id is enrolled, and it is not a machine Papaya runs work on. A node that
// hosts work is a worker even when someone enrolled it.
func (s *Server) personNode(ctx context.Context, f connFacts) bool {
	if _, ok := s.deviceOf(f.node); !ok {
		return false
	}
	return !s.workerNode(ctx, f)
}

// threadHosts lists the machines chat threads run on. It reads the store once
// and then follows the threads this hub creates, the only way one is made.
// ok is false when the store could not be read: the list is then incomplete.
func (c *Chat) threadHosts(ctx context.Context) (hosts []string, ok bool) {
	c.hostsMu.Lock()
	defer c.hostsMu.Unlock()
	if !c.hostsReady {
		ts, err := c.opts.Store.ListThreads(ctx, storeAllThreads)
		if err != nil {
			log.Printf("chat: list thread machines: %v", err)
			return nil, false
		}
		if c.agentHosts == nil {
			c.agentHosts = map[string]bool{}
		}
		for _, t := range ts {
			c.agentHosts[t.Machine] = true
		}
		c.hostsReady = true
	}
	out := make([]string, 0, len(c.agentHosts))
	for h := range c.agentHosts {
		out = append(out, h)
	}
	return out, true
}

func (c *Chat) addThreadHost(h string) {
	c.hostsMu.Lock()
	defer c.hostsMu.Unlock()
	if c.agentHosts == nil {
		c.agentHosts = map[string]bool{}
	}
	c.agentHosts[h] = true
}

// ---- person sessions ----

// personSession is a session minted for one login on one enrolled node. Only
// the SHA-256 of its token is kept.
type personSession struct {
	hash    [sha256.Size]byte
	login   string
	node    string
	expires time.Time
}

// mintSession makes a session for login on node and returns its token.
func (c *Chat) mintSession(login, node string, now time.Time) ([]byte, time.Time, error) {
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		return nil, time.Time{}, err
	}
	ps := personSession{hash: sha256.Sum256(token), login: login, node: node, expires: now.Add(c.opts.SessionTTL)}
	c.sessMu.Lock()
	defer c.sessMu.Unlock()
	keep := c.sessions[:0]
	for _, old := range c.sessions {
		if old.expires.After(now) {
			keep = append(keep, old)
		}
	}
	c.sessions = keep
	// A live session is never evicted to make room: ending one removes
	// authority, which only a policy transition may do. At the cap the mint
	// is refused instead; the person ends a session they no longer use
	// (DELETE /api/chat/session on that device) or waits for one to expire.
	mine := 0
	for _, old := range c.sessions {
		if old.login == login {
			mine++
		}
	}
	if mine >= c.sessionCap || len(c.sessions) >= maxSessions {
		return nil, time.Time{}, errTooManySessions
	}
	c.sessions = append(c.sessions, ps)
	return token, ps.expires, nil
}

// errTooManySessions refuses a mint at the session cap.
var errTooManySessions = errors.New("too many active confirmations")

// sessionExpiry returns when the session behind token ends, in unix
// milliseconds, if it was minted for this login on this node and has not
// ended; 0 otherwise. Every stored hash is compared in constant time.
func (c *Chat) sessionExpiry(token []byte, login, node string, now time.Time) int64 {
	h := sha256.Sum256(token)
	c.sessMu.Lock()
	defer c.sessMu.Unlock()
	var found *personSession
	for i := range c.sessions {
		if subtle.ConstantTimeCompare(c.sessions[i].hash[:], h[:]) == 1 {
			found = &c.sessions[i]
		}
	}
	if found == nil || found.login != login || found.node != node || !found.expires.After(now) {
		return 0
	}
	return found.expires.UnixMilli()
}

// endSession forgets the session behind token, only if it was minted for
// this login on this node: a cookie carried to another node cannot end (or
// learn anything about) the session it belongs to.
// It reports whether it ended one.
func (c *Chat) endSession(token []byte, login, node string) bool {
	h := sha256.Sum256(token)
	c.sessMu.Lock()
	defer c.sessMu.Unlock()
	keep := c.sessions[:0]
	ended := false
	for _, ps := range c.sessions {
		mine := subtle.ConstantTimeCompare(ps.hash[:], h[:]) == 1 && ps.login == login && ps.node == node
		if mine {
			ended = true
		} else {
			keep = append(keep, ps)
		}
	}
	c.sessions = keep
	return ended
}

// endNodeSessions forgets every session of a node, when it is removed.
func (c *Chat) endNodeSessions(node string) {
	c.sessMu.Lock()
	defer c.sessMu.Unlock()
	keep := c.sessions[:0]
	for _, ps := range c.sessions {
		if ps.node != node {
			keep = append(keep, ps)
		}
	}
	c.sessions = keep
}

// sessionToken reads the person-session token from r's cookie; nil when there
// is none or it is malformed.
func sessionToken(r *http.Request) []byte {
	ck, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil
	}
	token, err := base64.RawURLEncoding.DecodeString(ck.Value)
	if err != nil || len(token) != 32 {
		return nil
	}
	return token
}

// browserOnly admits a request only from a browser page of this origin
// (12 T1: authority-bearing calls and the chat socket need an allowed
// Origin). The cross-origin guard already refuses a foreign Origin; this also
// refuses a request with none, which a program sends.
func (s *Server) browserOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.browserOrigin(r) {
			writeError(w, http.StatusForbidden, "this needs the Papaya page")
			return
		}
		h(w, r)
	}
}

func (s *Server) browserOrigin(r *http.Request) bool {
	if r.Header.Get("Origin") == "" {
		return false
	}
	allowed := map[string]bool{}
	if h := strings.TrimSpace(strings.ToLower(s.opts.Hostname)); h != "" {
		allowed[h] = true
	}
	return sameOrigin(r, allowed)
}

// mintSession is POST /api/chat/session ("Confirm it is you"): a person
// session for this login on this node, only from an enrolled person device
// while approvals are not paused. Same origin; the body is ignored.
//
// Answers, each with a JSON body:
//   - 200 {"expiresAt": ms}, and the session cookie; a socket opened after it
//     says approval "here";
//   - 403 {"error", "approval": "other_device"}: the device is not enrolled,
//     or it runs work (a worker);
//   - 409 {"error", "approval": "paused"}: approvals are off install-wide (an
//     unverified or quarantined machine); confirming would not help;
//   - 429 {"error", "approval": "confirm"}: this login already holds the
//     maximum of live sessions; end one on a device no longer used;
//   - 403 {"error"} with no approval: not on the team; 503 when the policy
//     could not be read, or chat is off.
func (s *Server) mintSession(w http.ResponseWriter, r *http.Request) {
	f, ok := factsOf(r)
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	a, err := s.authorise(r.Context(), f, nil)
	switch {
	case errors.Is(err, errNoLongerMember):
		writeError(w, http.StatusForbidden, "forbidden")
		return
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "could not check this device; retry")
		return
	case a.approval == agent.ApprovalPaused:
		writeJSON(w, http.StatusConflict, map[string]string{"error": errApprovalsPaused, "approval": a.approval})
		return
	case a.caller.NodeRole != agent.NodePerson:
		log.Printf("chat: refused a person session for %s from a device that is not enrolled or hosts work", f.login)
		writeJSON(w, http.StatusForbidden, map[string]string{"error": errNotPersonDevice, "approval": agent.ApprovalOtherDevice})
		return
	}
	token, expires, err := s.chat.mintSession(f.login, f.node, s.chat.now())
	if errors.Is(err, errTooManySessions) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": errTooManySessionsMsg, "approval": agent.ApprovalConfirm})
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not make a session")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    base64.RawURLEncoding.EncodeToString(token),
		Path:     "/",
		Expires:  expires,
		MaxAge:   int(s.chat.opts.SessionTTL / time.Second),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
	writeJSON(w, http.StatusOK, map[string]int64{"expiresAt": expires.UnixMilli()})
}

// Refusals of a session's mint.
const (
	errNotPersonDevice    = "this device is not enrolled as a person's device"
	errApprovalsPaused    = "approvals are paused until an admin verifies the machines Papaya runs work on; confirming would not help now"
	errTooManySessionsMsg = "this account already has the most confirmations it may hold at once; sign out on a device you no longer use, or wait for one to expire"
)

// endSession is DELETE /api/chat/session. Ending a live session is a policy
// change: a decision its caller made and that is still on its way to the
// store must not commit after the person signed out.
func (s *Server) endSession(w http.ResponseWriter, r *http.Request) {
	if token := sessionToken(r); token != nil {
		// Only a live session of this login on this node is a change; a stale
		// or foreign cookie just has its cookie cleared.
		if f, ok := factsOf(r); ok && f.node != "" && s.chat.sessionExpiry(token, f.login, f.node, s.chat.now()) != 0 {
			c := s.chat
			err := c.policyChange(r.Context(), func(version int64) error {
				if c.endSession(token, f.login, f.node) {
					c.audit(r.Context(), f, "session.end", f.node, version)
				}
				return nil
			})
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, errPolicyNotRaisedMsg)
				return
			}
		}
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
	w.WriteHeader(http.StatusNoContent)
}

// ---- devices ----

// DevicesView is the enrolled devices, and what the calling node is.
type DevicesView struct {
	Devices []setup.Device `json:"devices"`
	Self    DeviceSelf     `json:"self"`
}

// DeviceSelf describes the node the request came from.
type DeviceSelf struct {
	NodeID   string `json:"nodeId"`
	Enrolled bool   `json:"enrolled"`
	Worker   bool   `json:"worker"`
}

func (s *Server) listDevices(w http.ResponseWriter, r *http.Request) {
	st := s.store()
	f, ok := factsOf(r)
	if st == nil || !ok {
		writeError(w, http.StatusNotFound, "setup is not available")
		return
	}
	_, enrolled := st.Device(f.node)
	v := DevicesView{Devices: st.Devices(), Self: DeviceSelf{NodeID: f.node, Enrolled: enrolled, Worker: s.workerNode(r.Context(), f)}}
	if v.Devices == nil {
		v.Devices = []setup.Device{}
	}
	writeJSON(w, http.StatusOK, v)
}

// enrolDevice is PUT /api/chat/devices/{nodeId}. Enrolling is itself
// authority-bearing: it needs a caller who may approve. The one other way in
// is an enrolment code (setup/bootstrap.go): issued only by an operator on
// the hub host, single use, short-lived and bound to one login, it lets an
// admin enrol the very node they are calling from, provided it hosts no
// work. That is how the first device is enrolled, and how a lost last device
// is recovered.
func (s *Server) enrolDevice(w http.ResponseWriter, r *http.Request) {
	st := s.store()
	f, ok := factsOf(r)
	if st == nil || !ok {
		writeError(w, http.StatusNotFound, "setup is not available")
		return
	}
	nodeID := r.PathValue("nodeId")
	var req struct {
		Label string `json:"label"`
		Proof string `json:"proof"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if !setup.ValidNodeID(nodeID) {
		writeError(w, http.StatusBadRequest, "that is not a tailnet node id")
		return
	}

	c := s.chat
	c.writeGate()
	defer c.gate.Unlock()
	caller, _, err := s.callerOfLocked(r.Context(), f, sessionToken(r))
	if err != nil {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	now := c.now()
	d := setup.Device{NodeID: nodeID, Label: req.Label, EnrolledBy: f.login, EnrolledAt: now.UnixMilli()}
	withProof := false
	switch {
	case caller.MayApprove(now.UnixMilli()):
	case req.Proof != "" && f.node != "" && nodeID == f.node && !s.workerNode(r.Context(), f):
		// Checked before the policy change starts, so a wrong code changes
		// nothing at all; consumed inside it.
		if err := setup.CheckProof(st.ProofPath(), req.Proof, f.login, now); err != nil {
			log.Printf("chat: refused enrolling a device: %s gave an enrolment code that is not valid", f.login)
			writeError(w, http.StatusForbidden, errBadEnrolCode)
			return
		}
		withProof = true
	default:
		log.Printf("chat: refused enrolling a device: %s has no approving session on an enrolled person device", f.login)
		writeError(w, http.StatusForbidden, errEnrolNeedsSession)
		return
	}
	err = c.policyChangeLocked(r.Context(), func(version int64) error {
		if withProof {
			// Consumed before the device is saved: if saving fails the code
			// is gone and the operator issues another, never the reverse.
			if err := setup.ConsumeProof(st.ProofPath(), req.Proof, f.login, now); err != nil {
				return err
			}
		}
		if err := st.EnrollDevice(d, false); err != nil {
			return err
		}
		action := "device.enrol"
		if withProof {
			action = "device.enrol.code"
		}
		c.audit(r.Context(), f, action, nodeID, version)
		return nil
	})
	switch {
	case errors.Is(err, errPolicyNotRaised):
		writeError(w, http.StatusServiceUnavailable, errPolicyNotRaisedMsg)
		return
	case errors.Is(err, setup.ErrBadProof), errors.Is(err, setup.ErrNoProof):
		log.Printf("chat: refused enrolling a device: %s gave an enrolment code that is not valid", f.login)
		writeError(w, http.StatusForbidden, errBadEnrolCode)
		return
	case errors.Is(err, setup.ErrInvalidDevice):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "could not save the device")
		return
	}
	log.Printf("chat: %s enrolled a device", f.login)
	saved, _ := st.Device(nodeID)
	writeJSON(w, http.StatusOK, saved)
}

// Refusals of an enrolment.
const (
	errEnrolNeedsSession = "enrolling a device needs an enrolled device with an active session, or an enrolment code from the Papaya host"
	errBadEnrolCode      = "that enrolment code is not valid (wrong, already used, expired, or for another account); run `papaya chat-enrol-code` on the Papaya host for a new one"
)

// audit records a policy change in the store's audit trail. A failure is
// logged: the change itself is already made.
func (c *Chat) audit(ctx context.Context, f connFacts, action, target string, version int64) {
	role := "admin"
	if f.member {
		role = "member"
	}
	e := store.AuditEntry{At: c.now().UnixMilli(), Actor: f.login, Role: role, Action: action, Target: target, Outcome: "ok", Policy: version, Node: f.node}
	if err := c.opts.Store.AppendAudit(context.WithoutCancel(ctx), e); err != nil {
		log.Printf("chat: audit %s: %v", action, err)
	}
}

// removeDevice is DELETE /api/chat/devices/{nodeId}. Removing needs a caller
// who may approve; there is no other way to it.
func (s *Server) removeDevice(w http.ResponseWriter, r *http.Request) {
	st := s.store()
	f, ok := factsOf(r)
	if st == nil || !ok {
		writeError(w, http.StatusNotFound, "setup is not available")
		return
	}
	nodeID := r.PathValue("nodeId")
	c := s.chat
	c.writeGate()
	defer c.gate.Unlock()
	caller, _, err := s.callerOfLocked(r.Context(), f, sessionToken(r))
	if err != nil || !caller.MayApprove(c.now().UnixMilli()) {
		log.Printf("chat: refused removing a device: %s has no approving session on an enrolled person device", f.login)
		writeError(w, http.StatusForbidden, "removing a device needs an enrolled device with an active session")
		return
	}
	if _, ok := st.Device(nodeID); !ok {
		writeError(w, http.StatusNotFound, "no such device")
		return
	}
	err = c.policyChangeLocked(r.Context(), func(version int64) error {
		if _, err := st.RemoveDevice(nodeID); err != nil {
			return err
		}
		c.endNodeSessions(nodeID)
		c.audit(r.Context(), f, "device.remove", nodeID, version)
		return nil
	})
	switch {
	case errors.Is(err, errPolicyNotRaised):
		writeError(w, http.StatusServiceUnavailable, errPolicyNotRaisedMsg)
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "could not save")
		return
	}
	log.Printf("chat: %s removed a device", f.login)
	w.WriteHeader(http.StatusNoContent)
}
