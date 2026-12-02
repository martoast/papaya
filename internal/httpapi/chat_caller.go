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
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/setup"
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
	// node is the tailnet's stable id for the calling node; "" when unknown.
	node string
	// names the node answers to, to find it among the machines Papaya runs
	// work on: its MagicDNS name, its hostname and its tailnet address.
	names []string
}

// factsOf reads the connection facts the middleware attached to r.
func factsOf(r *http.Request) (connFacts, bool) {
	login, ok := tsnode.UserFrom(r.Context())
	if !ok {
		return connFacts{}, false
	}
	f := connFacts{login: login, member: tsnode.RoleFrom(r.Context()) == tsnode.RoleMember, node: tsnode.NodeIDFrom(r.Context())}
	if c, ok := tsnode.CallerFrom(r.Context()); ok {
		f.names = append(f.names, c.Name, c.Hostname)
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		f.names = append(f.names, host)
	}
	return f, true
}

// errNoLongerMember: a teammate removed from the team while connected.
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

// callerOf builds the agent.Caller for one request or one socket frame, from
// the connection's facts and the person-session token it presented (nil when
// none). Everything that can change is read again: membership, enrolment,
// whether the node now hosts work, the session and the policy version.
func (s *Server) callerOf(ctx context.Context, f connFacts, token []byte) (agent.Caller, scope, error) {
	sc, err := s.scopeFor(f)
	if err != nil {
		return agent.Caller{}, scope{}, err
	}
	policy, err := s.chat.opts.Store.PolicyVersion(ctx)
	if err != nil {
		return agent.Caller{}, scope{}, err
	}
	c := agent.Caller{Login: f.login, Admin: !f.member, Node: f.node, NodeRole: agent.NodeWorker, Policy: policy}
	if s.personNode(f) {
		c.NodeRole = agent.NodePerson
		if token != nil {
			c.SessionExpiresAt = s.chat.sessionExpiry(token, f.login, f.node, s.chat.now())
		}
	}
	return c, sc, nil
}

// personNode reports whether the calling node is a person's device: its node
// id is enrolled, and it is not a machine Papaya runs work on. A node that
// hosts work is a worker even when someone enrolled it.
func (s *Server) personNode(f connFacts) bool {
	if f.node == "" {
		return false
	}
	st := s.store()
	if st == nil {
		return false
	}
	if _, ok := st.Device(f.node); !ok {
		return false
	}
	return !s.workerNode(f)
}

// workerNode reports whether the calling node is one Papaya runs work on: a
// machine chosen in setup or configured in PAPAYA_HOSTS, the host of an open
// terminal tab, or the machine of a chat thread. Names are matched leniently
// (a shared first label is enough), which errs towards worker.
func (s *Server) workerNode(f connFacts) bool {
	var hosts []string
	if st := s.store(); st != nil {
		for _, m := range st.Get().Machines {
			hosts = append(hosts, m.Name, m.FQDN)
		}
	}
	hosts = append(hosts, s.opts.StaticHosts...)
	if s.hub != nil {
		for _, sess := range s.hub.ListOwners(func(string) bool { return true }) {
			hosts = append(hosts, sess.Host)
		}
	}
	hosts = append(hosts, s.chat.threadHosts(s.chat.ctx)...)
	for _, n := range f.names {
		for _, h := range hosts {
			if sameHost(n, h) {
				return true
			}
		}
	}
	return false
}

// sameHost compares two names of a machine: the same name, or (neither being
// an address) the same first label.
func sameHost(a, b string) bool {
	a, b = normHost(a), normHost(b)
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	if net.ParseIP(a) != nil || net.ParseIP(b) != nil {
		return false
	}
	return firstLabel(a) == firstLabel(b)
}

func normHost(h string) string { return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), ".")) }

func firstLabel(h string) string {
	if i := strings.Index(h, "."); i > 0 {
		return h[:i]
	}
	return h
}

// threadHosts lists the machines chat threads run on. It reads the store once
// and then follows the threads this hub creates, the only way one is made.
func (c *Chat) threadHosts(ctx context.Context) []string {
	c.hostsMu.Lock()
	defer c.hostsMu.Unlock()
	if !c.hostsReady {
		ts, err := c.opts.Store.ListThreads(ctx, storeAllThreads)
		if err != nil {
			log.Printf("chat: list thread machines: %v", err)
		} else {
			c.agentHosts = map[string]bool{}
			for _, t := range ts {
				c.agentHosts[t.Machine] = true
			}
			c.hostsReady = true
		}
	}
	out := make([]string, 0, len(c.agentHosts))
	for h := range c.agentHosts {
		out = append(out, h)
	}
	return out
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
	if len(c.sessions) >= maxSessions {
		// The oldest goes; its browser mints again.
		c.sessions = append(c.sessions[:0], c.sessions[1:]...)
	}
	c.sessions = append(c.sessions, ps)
	return token, ps.expires, nil
}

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
func (c *Chat) endSession(token []byte, login, node string) {
	h := sha256.Sum256(token)
	c.sessMu.Lock()
	defer c.sessMu.Unlock()
	keep := c.sessions[:0]
	for _, ps := range c.sessions {
		mine := subtle.ConstantTimeCompare(ps.hash[:], h[:]) == 1 && ps.login == login && ps.node == node
		if !mine {
			keep = append(keep, ps)
		}
	}
	c.sessions = keep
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

// mintSession is POST /api/chat/session: a person session for this login on
// this node, only from an enrolled person device.
func (s *Server) mintSession(w http.ResponseWriter, r *http.Request) {
	f, ok := factsOf(r)
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if _, err := s.scopeFor(f); err != nil || !s.personNode(f) {
		log.Printf("chat: refused a person session for %s from a device that is not enrolled or hosts work", f.login)
		writeError(w, http.StatusForbidden, "this device is not enrolled as a person's device")
		return
	}
	token, expires, err := s.chat.mintSession(f.login, f.node, s.chat.now())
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

// endSession is DELETE /api/chat/session.
func (s *Server) endSession(w http.ResponseWriter, r *http.Request) {
	if token := sessionToken(r); token != nil {
		if f, ok := factsOf(r); ok && f.node != "" {
			s.chat.endSession(token, f.login, f.node)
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
	v := DevicesView{Devices: st.Devices(), Self: DeviceSelf{NodeID: f.node, Enrolled: enrolled, Worker: f.node == "" || s.workerNode(f)}}
	if v.Devices == nil {
		v.Devices = []setup.Device{}
	}
	writeJSON(w, http.StatusOK, v)
}

// enrolDevice is PUT /api/chat/devices/{nodeId}. Enrolling is itself
// authority-bearing: it needs a caller who may approve, except for the very
// first device, which an admin enrols from that device itself, provided it
// hosts no work.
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
	c.gate.Lock()
	defer c.gate.Unlock()
	caller, _, err := s.callerOf(r.Context(), f, sessionToken(r))
	if err != nil {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	d := setup.Device{NodeID: nodeID, Label: req.Label, EnrolledBy: f.login, EnrolledAt: c.now().UnixMilli()}
	switch {
	case caller.MayApprove(c.now().UnixMilli()):
		err = st.EnrollDevice(d, false)
	case f.node != "" && nodeID == f.node && !s.workerNode(f) && len(st.Devices()) == 0:
		// The bootstrap. firstOnly re-checks "no device yet" under the
		// settings lock, so two first enrolments cannot both win.
		err = st.EnrollDevice(d, true)
	default:
		log.Printf("chat: refused enrolling a device: %s has no approving session on an enrolled person device", f.login)
		writeError(w, http.StatusForbidden, "enrolling a device needs an enrolled device with an active session")
		return
	}
	switch {
	case errors.Is(err, setup.ErrNotFirstDevice):
		writeError(w, http.StatusForbidden, "enrolling a device needs an enrolled device with an active session")
		return
	case errors.Is(err, setup.ErrInvalidDevice):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "could not save the device")
		return
	}
	c.bumpLocked(r.Context())
	log.Printf("chat: %s enrolled a device", f.login)
	saved, _ := st.Device(nodeID)
	writeJSON(w, http.StatusOK, saved)
}

// removeDevice is DELETE /api/chat/devices/{nodeId}. Removing needs a caller
// who may approve; there is no bootstrap for it.
func (s *Server) removeDevice(w http.ResponseWriter, r *http.Request) {
	st := s.store()
	f, ok := factsOf(r)
	if st == nil || !ok {
		writeError(w, http.StatusNotFound, "setup is not available")
		return
	}
	nodeID := r.PathValue("nodeId")
	c := s.chat
	c.gate.Lock()
	defer c.gate.Unlock()
	caller, _, err := s.callerOf(r.Context(), f, sessionToken(r))
	if err != nil || !caller.MayApprove(c.now().UnixMilli()) {
		log.Printf("chat: refused removing a device: %s has no approving session on an enrolled person device", f.login)
		writeError(w, http.StatusForbidden, "removing a device needs an enrolled device with an active session")
		return
	}
	removed, err := st.RemoveDevice(nodeID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not save")
		return
	}
	if !removed {
		writeError(w, http.StatusNotFound, "no such device")
		return
	}
	c.endNodeSessions(nodeID)
	c.bumpLocked(r.Context())
	log.Printf("chat: %s removed a device", f.login)
	w.WriteHeader(http.StatusNoContent)
}
