package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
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
	login    string
	member   bool // the middleware matched a team member, not an admin
	operator bool // local hub operator over the private operator.sock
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
// removed from the team while connected); a socket that meets it ends.
var errNoLongerMember = errors.New("no longer on the team")

// scopeFor is the terminal scope of a connection, read fresh from the
// settings: a member removed from the team since has none.
func (s *Server) scopeFor(f connFacts) (scope, error) {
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
//
// Nothing dials under the gate (hotfix 0.4.1). An HTTP route first
// identifies, with no gate held, the machines Papaya runs work on that have
// no record yet (identifyFirst), so a machine is still identified the first
// time it is needed; a socket (authoriseGated) never waits for that: its
// hello and frames ask for it in the background.
func (s *Server) authorise(ctx context.Context, f connFacts, token []byte) (authority, error) {
	s.identifyFirst(ctx)
	return s.buildUnderGate(ctx, f, token)
}

// authoriseGated is authorise for a socket: it waits on nothing but the
// gate, and leaves any first identification to the background.
func (s *Server) authoriseGated(ctx context.Context, f connFacts, token []byte) (authority, error) {
	s.identifyFirstLater()
	return s.buildUnderGate(ctx, f, token)
}

func (s *Server) buildUnderGate(ctx context.Context, f connFacts, token []byte) (authority, error) {
	c := s.chat
	c.readGate(f.login)
	defer c.gate.RUnlock()
	return s.authoriseLocked(ctx, f, token)
}

// firstIdentifications are the machines Papaya runs work on that have no
// recorded identity and may be identified now: not latched, not waiting out
// the backoff of a failed identification, not being identified already.
func (s *Server) firstIdentifications() []string {
	c := s.chat
	hosts, _ := s.sessionMachines()
	var out []string
	for _, h := range uniq(hosts) {
		if isTargetKey(h) {
			continue
		}
		if _, had := s.recordedID(h); had || c.isLatched(h) || c.waitingRetry(h) {
			continue
		}
		c.ids.mu.Lock()
		busy := c.ids.inflight[h]
		c.ids.mu.Unlock()
		if !busy {
			out = append(out, h)
		}
	}
	return out
}

// identifyFirst identifies, inline and with no gate held, each of
// firstIdentifications, all at once: each is bounded by verifyTimeout, so
// the whole pass waits for one identification window however many machines
// do not answer (hub review, SHOULD 1). It does not wait for an
// identification already running. A machine chat may run on is trusted
// once identified; one chat may not run on is identified so that the node
// it is can be recognised as a worker (12 T1). Until it is (in flight,
// failed, backed off), approvals stay paused (machineStanding); the
// verifier never dials it (chat_restart.go).
func (s *Server) identifyFirst(ctx context.Context) {
	c := s.chat
	var wg sync.WaitGroup
	for _, h := range s.firstIdentifications() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.verifyHost(ctx, h, verifyNew)
		}()
	}
	wg.Wait()
	if c.verifyFlipped.Swap(false) {
		c.nudgeAll()
	}
}

// identifyFirstLater runs identifyFirst in the background when it has
// anything to do and is not running already; open sockets are nudged when
// it records something.
func (s *Server) identifyFirstLater() {
	c := s.chat
	if len(s.firstIdentifications()) == 0 || !c.firstBusy.CompareAndSwap(false, true) {
		return
	}
	c.sockMu.Lock()
	if c.closing {
		c.sockMu.Unlock()
		c.firstBusy.Store(false)
		return
	}
	c.bg.Add(1)
	c.sockMu.Unlock()
	go func() {
		defer c.bg.Done()
		defer c.firstBusy.Store(false)
		s.identifyFirst(c.ctx)
	}()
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
	// The gate is held: nothing below may dial (identify refuses).
	ctx = runner.WithGateHeld(ctx)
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
	if !s.chat.opts.EnrolledApprovals {
		// Any device the person signs in from may approve: no enrolment,
		// no "Confirm it is you", and a machine that runs agents is no
		// exception. Nor does a machine that is offline or not verified
		// yet pause approvals: that pause only kept a worker from passing
		// for a person's device, which no longer matters. Agents never get
		// here: their callers are built with AgentOf set (chat_peers.go),
		// which MayApprove refuses.
		_ = paused
		if f.node != "" {
			c.NodeRole = agent.NodePerson
			c.SessionExpiresAt = anyDeviceSession
		}
		a := authority{caller: c, sc: sc, approval: agent.ApprovalOtherDevice}
		if c.MayApprove(s.chat.now().UnixMilli()) {
			a.approval = agent.ApprovalHere
		}
		return a, nil
	}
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
	case !enrolled && !worker:
		// A person (admin or member) on a device that runs no work may
		// enrol it with a code issued for their login.
		a.approval = agent.ApprovalEnrol
	case !enrolled || worker:
		a.approval = agent.ApprovalOtherDevice
	default:
		a.approval = agent.ApprovalConfirm
	}
	return a, nil
}

// anyDeviceSession is the session end of a person on any device when
// approvals are not tied to enrolment: never (far enough that adding to it
// or taking one off cannot overflow).
const anyDeviceSession = int64(1) << 62

// deviceOf is the enrolled device with node id node, if any.
func (s *Server) deviceOf(node string) (setup.Device, bool) {
	st := s.store()
	if node == "" || st == nil {
		return setup.Device{}, false
	}
	return st.Device(node)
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
// Answers: 200 {"expiresAt": ms} and the session cookie (a socket opened
// after it says approval "here"); every refusal is {"error", "code"}
// (chat_codes.go): 403 not_enrolled (the device is not enrolled), 403 worker
// (it runs work), 409 paused (approvals are off install-wide: confirming would
// not help), 429 too_many_sessions (this login holds the most live sessions it may;
// end one on a device no longer used), 403 forbidden (not on the team, or no
// page Origin); 503 when the policy could not be read, or chat is off.
func (s *Server) mintSession(w http.ResponseWriter, r *http.Request) {
	f, ok := factsOf(r)
	if !ok {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	}
	a, err := s.authorise(r.Context(), f, nil)
	switch {
	case errors.Is(err, errNoLongerMember):
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "could not check this device; retry")
		return
	case a.approval == agent.ApprovalPaused:
		writeRefusal(w, http.StatusConflict, refusalPaused, errApprovalsPaused)
		return
	case a.caller.NodeRole != agent.NodePerson:
		log.Printf("chat: refused a person session for %s from a device that is not enrolled or hosts work", f.login)
		if _, enrolled := s.deviceOf(f.node); !enrolled {
			writeRefusal(w, http.StatusForbidden, refusalNotEnrolled, errNotPersonDevice)
		} else {
			writeRefusal(w, http.StatusForbidden, refusalWorker, errWorkerDevice)
		}
		return
	}
	token, expires, err := s.chat.mintSession(f.login, f.node, s.chat.now())
	if errors.Is(err, errTooManySessions) {
		writeRefusal(w, http.StatusTooManyRequests, refusalTooManySessions, errTooManySessionsMsg)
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
	errWorkerDevice       = "this device runs agents, so it can never be enrolled or approve; use another device"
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

// memberDevice reports whether a team member may see and manage d: the
// device they are using, or one they enrolled themselves. An admin manages
// every device; a member never another person's (docs/chat/09-teams.md).
func memberDevice(f connFacts, d setup.Device) bool {
	return (f.node != "" && d.NodeID == f.node) || d.EnrolledBy == f.login
}

func (s *Server) listDevices(w http.ResponseWriter, r *http.Request) {
	st := s.store()
	f, ok := factsOf(r)
	if st == nil || !ok {
		writeRefusal(w, http.StatusNotFound, refusalForbidden, "setup is not available")
		return
	}
	_, enrolled := st.Device(f.node)
	devices := st.Devices()
	if f.member {
		own := []setup.Device{}
		for _, d := range devices {
			if memberDevice(f, d) {
				own = append(own, d)
			}
		}
		devices = own
	}
	v := DevicesView{Devices: devices, Self: DeviceSelf{NodeID: f.node, Enrolled: enrolled, Worker: s.workerNode(r.Context(), f)}}
	if v.Devices == nil {
		v.Devices = []setup.Device{}
	}
	writeJSON(w, http.StatusOK, v)
}

// enrolDevice is PUT /api/chat/devices/{nodeId} with {"label", "proof"}.
// Enrolling is itself authority-bearing: it needs a caller who may approve
// (an approving session on some enrolled device). The one other way in is an
// enrolment code (setup/bootstrap.go): issued only by an operator on the hub
// host, single use, short-lived and bound to one login, it lets an admin
// enrol the very node they are calling from, provided it hosts no work and
// is not enrolled yet. That is how the first device is enrolled, and how a
// lost last device is recovered. A second PUT on an enrolled device changes
// its label and needs the approving session (a code never relabels). The PUT
// mints no session: "Confirm it is you" (POST /api/chat/session) is its own
// step. On success every open socket of that node gets a new hello at once.
//
// Refusals carry a code (chat_codes.go): 400 forbidden (a malformed body or
// node id), 403 not_self (a code for another node), 409 paused, 403 worker
// (the caller's device runs agents), 403 bad_code (wrong, used or expired,
// not told apart; a code not of the exact form is refused before any
// lookup), 403 needs_session (no approving session and no code, or a
// relabel without a session).
func (s *Server) enrolDevice(w http.ResponseWriter, r *http.Request) {
	st := s.store()
	f, ok := factsOf(r)
	if st == nil || !ok {
		writeRefusal(w, http.StatusNotFound, refusalForbidden, "setup is not available")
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
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, "invalid JSON body")
		return
	}
	if !setup.ValidNodeID(nodeID) {
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, "that is not a tailnet node id")
		return
	}

	c := s.chat
	// Identified now, outside the gate: nothing dials under it.
	s.identifyFirst(r.Context())
	c.writeGate()
	defer c.gate.Unlock()
	a, err := s.authoriseLocked(r.Context(), f, sessionToken(r))
	if err != nil {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	}
	caller := a.caller
	now := c.now()
	if f.member && (f.node == "" || nodeID != f.node) {
		// A member enrols only the device they are using, never one for
		// someone else, with a session or a code alike.
		writeRefusal(w, http.StatusForbidden, refusalNotSelf, errEnrolNotSelf)
		return
	}
	d := setup.Device{NodeID: nodeID, Label: req.Label, EnrolledBy: f.login, EnrolledAt: now.UnixMilli()}
	_, already := st.Device(nodeID)
	withProof := false
	switch {
	case caller.MayApprove(now.UnixMilli()):
	case req.Proof == "":
		s.refuseEnrol(w, f, a)
		return
	case f.node == "" || nodeID != f.node:
		writeRefusal(w, http.StatusForbidden, refusalNotSelf, errEnrolNotSelf)
		return
	case a.approval == agent.ApprovalPaused:
		writeRefusal(w, http.StatusConflict, refusalPaused, errApprovalsPaused)
		return
	case s.workerNode(r.Context(), f):
		writeRefusal(w, http.StatusForbidden, refusalWorker, errWorkerDevice)
		return
	case already:
		// A code enrols; it never relabels.
		writeRefusal(w, http.StatusForbidden, refusalNeedsSession, errEnrolNeedsSession)
		return
	case !setup.ValidProofFormat(req.Proof):
		log.Printf("chat: refused enrolling a device: %s gave a malformed enrolment code", f.login)
		writeRefusal(w, http.StatusForbidden, refusalBadCode, errBadEnrolCode)
		return
	default:
		// Checked before the policy change starts, so a wrong code changes
		// nothing at all; consumed inside it.
		if err := setup.CheckProof(st.ProofPath(), req.Proof, f.login, now); err != nil {
			log.Printf("chat: refused enrolling a device: %s gave an enrolment code that is not valid", f.login)
			writeRefusal(w, http.StatusForbidden, refusalBadCode, errBadEnrolCode)
			return
		}
		withProof = true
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
		switch {
		case withProof:
			action = "device.enrol.code"
		case already:
			action = "device.relabel"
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
		writeRefusal(w, http.StatusForbidden, refusalBadCode, errBadEnrolCode)
		return
	case errors.Is(err, setup.ErrInvalidDevice):
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "could not save the device")
		return
	}
	log.Printf("chat: %s enrolled a device", f.login)
	// Its sockets rebuild once the gate is released (they take its read side).
	c.nudgeNode(nodeID)
	saved, _ := st.Device(nodeID)
	writeJSON(w, http.StatusOK, saved)
}

// refuseEnrol answers an enrolment with neither an approving session nor a
// code, with the most useful code for the caller's own device.
func (s *Server) refuseEnrol(w http.ResponseWriter, f connFacts, a authority) {
	switch {
	case a.approval == agent.ApprovalPaused:
		writeRefusal(w, http.StatusConflict, refusalPaused, errApprovalsPaused)
	case a.approval == agent.ApprovalOtherDevice && f.node != "":
		writeRefusal(w, http.StatusForbidden, refusalWorker, errWorkerDevice)
	default:
		log.Printf("chat: refused enrolling a device: %s has no approving session on an enrolled person device", f.login)
		writeRefusal(w, http.StatusForbidden, refusalNeedsSession, errEnrolNeedsSession)
	}
}

// Refusals of an enrolment.
const (
	errEnrolNeedsSession = "enrolling a device needs an enrolled device with an active session, or an enrolment code from the Papaya host"
	errBadEnrolCode      = "that enrolment code is not valid (wrong, already used, expired, or for another account); run `papaya chat-enrol-code` on the Papaya host for a new one"
	errEnrolNotSelf      = "an enrolment code enrols only the device you are using"
)

// audit records a policy change in the store's audit trail. A failure is
// logged: the change itself is already made.
func (c *Chat) audit(ctx context.Context, f connFacts, action, target string, version int64) {
	role := "admin"
	switch {
	case f.operator:
		role = "operator"
	case f.member:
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
		writeRefusal(w, http.StatusNotFound, refusalForbidden, "setup is not available")
		return
	}
	nodeID := r.PathValue("nodeId")
	c := s.chat
	// Identified now, outside the gate: nothing dials under it.
	s.identifyFirst(r.Context())
	c.writeGate()
	defer c.gate.Unlock()
	a, err := s.authoriseLocked(r.Context(), f, sessionToken(r))
	switch {
	case err != nil:
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	case a.approval == agent.ApprovalPaused:
		writeRefusal(w, http.StatusConflict, refusalPaused, errApprovalsPaused)
		return
	case !a.caller.MayApprove(c.now().UnixMilli()):
		log.Printf("chat: refused removing a device: %s has no approving session on an enrolled person device", f.login)
		writeRefusal(w, http.StatusForbidden, refusalNeedsSession, "removing a device needs an enrolled device with an active session")
		return
	}
	if d, ok := st.Device(nodeID); !ok || (f.member && !memberDevice(f, d)) {
		// Another person's device is "no such device" to a member.
		writeRefusal(w, http.StatusNotFound, refusalForbidden, "no such device")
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
	c.nudgeNode(nodeID)
	w.WriteHeader(http.StatusNoContent)
}
