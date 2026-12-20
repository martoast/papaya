package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"

	"tailscale.com/client/tailscale/apitype"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/peers"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
	"github.com/martoast/papaya/internal/tsnode"
)

// Linked Papayas: two separate Papaya hubs, each its own person's, whose
// admins both added the other, let their agents message each other. Nothing
// else crosses: no chat is read, started, stopped or driven from the other
// hub, no terminal is reached, and neither hub learns anything of the
// other's beyond the agents it lists.
//
// The protocol (v1, JSON, strict) is served under /api/federation/v1/ to the
// other hub's own tailnet node, outside the people's middleware: that node
// is never a user, member or admin of this hub. It is admitted by its own
// rule (fedAdmit): the tailnet's answer for the connection (WhoIs) must name
// the node pinned for a link (or, before the first contact, a node of the
// link's expected owner at the link's host name), and the link must be
// active. Calls out go over this hub's own tailnet node, HTTPS only, and the
// node that answers is checked the same way before anything is sent.
//
//	POST /hello           whether the other side has this hub linked too
//	GET  /agents          the agents of this hub the other hub's may message
//	POST /messages        one message from one of its agents to one of ours
//	GET  /runs/{id}?from= the state and last answer of a run that agent's own
//	                      message started
//
// A link is mutual once one hub's hello is admitted by the other: a hub
// says hello only over a link its admin added, and the hello of a hub that
// has not added the link is refused like any stranger's, so an admitted
// hello shows both sides added it, to both. Until then, and after either side
// removes it, everything but the hello is refused (fail closed).

// fedVersion is the protocol version this hub speaks.
const fedVersion = 1

const (
	fedPrefix = "/api/federation/v1/"
	// fedTimeout bounds one call to a linked hub; fedHelloTimeout the hello
	// made before a message over a link not yet known to be mutual.
	fedTimeout      = 10 * time.Second
	fedHelloTimeout = 4 * time.Second
	// fedListTimeout bounds list_agents' wait for every linked hub.
	fedListTimeout = 5 * time.Second
	// fedPoll is how often wait_for_agent asks the other hub about a run.
	fedPoll = 2 * time.Second
	// Bodies: a message is at most peers.MaxMessageBytes of text, so a
	// request carrying one is bounded a little above it; an answer (a
	// list, a run's last answer) at fedMaxAnswer.
	fedMaxRequest = peers.MaxMessageBytes + 8<<10
	fedMaxAnswer  = 1 << 20
	// fedMaxText bounds the last answer of a run handed to the other hub.
	fedMaxText = 256 << 10
	// fedMaxAgents bounds the agents taken from one linked hub's list.
	fedMaxAgents = 200
	// Per link and per minute: messages in and out, and every other call in.
	fedMsgPerMin  = 30
	fedReadPerMin = 600
	// fedSentTTL is how long this hub remembers which of its agents sent
	// which run on a linked hub (for wait_for_agent); fedSentMax bounds it.
	fedSentTTL = 24 * time.Hour
	fedSentMax = 10000
)

// FederationDeps is what linked Papayas need from the hub process.
type FederationDeps struct {
	// Dial opens a connection over this hub's own tailnet node (tsnet).
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// WhoIs is the tailnet's answer for an address: which node answered a
	// connection this hub opened.
	WhoIs tsnode.WhoIser
	// TLS is the client TLS configuration; nil uses the system's roots (the
	// tailnet's certificates are public ones). Tests give their own.
	TLS *tls.Config
	// Self is this hub's own address and owner, shown to its admin to give
	// to the other admin.
	Self func() (url, owner string)
}

// federation is the hub's side of its links at run time; the links
// themselves are settings (setup.Link).
type federation struct {
	d      FederationDeps
	inMsg  *rateLimiter
	inRead *rateLimiter
	outMsg *rateLimiter
	// refusedLog bounds the log lines of refused callers: one per node a
	// minute, so a stranger calling in a loop cannot fill the log.
	refusedLog *rateLimiter
	mu         sync.Mutex
	sent       map[string]fedSent    // link + NUL + run -> who sent it
	helloing   map[string]*helloCall // link id -> the hello in flight
}

// helloCall is a hello in flight: every caller that wants one over the same
// link meanwhile waits for its result instead of saying hello again.
type helloCall struct {
	done chan struct{}
	res  helloResult
	err  error
}

// fedSent is a run on a linked hub that one of this hub's agents started.
type fedSent struct {
	by, to string
	at     time.Time
}

// EnableFederation turns linked Papayas on for this chat: the routes answer,
// and agents see and message the linked hubs' agents.
func (c *Chat) EnableFederation(d FederationDeps) {
	c.fed.Store(&federation{
		d:          d,
		inMsg:      newRateLimiter(fedMsgPerMin, time.Minute),
		inRead:     newRateLimiter(fedReadPerMin, time.Minute),
		outMsg:     newRateLimiter(fedMsgPerMin, time.Minute),
		refusedLog: newRateLimiter(1, time.Minute),
		sent:       map[string]fedSent{},
		helloing:   map[string]*helloCall{},
	})
}

// federation is the hub's federation, or nil when it is off (or chat is).
func (s *Server) federation() *federation {
	if s.chat == nil {
		return nil
	}
	return s.chat.fed.Load()
}

// ---- wire types ----

type fedHelloAnswer struct {
	Version int `json:"version"`
	// Confirmed: the answering hub counts the link as mutual too.
	Confirmed bool `json:"confirmed"`
}

type fedAgent struct {
	// ID is the chat's id on its hub: the one way to name it there when two
	// of its agents share a name (id@hub).
	ID       string `json:"id"`
	Name     string `json:"name"`
	Machine  string `json:"machine,omitempty"`
	State    string `json:"state,omitempty"`
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Owner    string `json:"owner,omitempty"`
}

type fedAgents struct {
	Agents []fedAgent `json:"agents"`
}

type fedFrom struct {
	Agent   string `json:"agent"`
	Machine string `json:"machine,omitempty"`
	Owner   string `json:"owner"`
	// ID is the sending agent's id on its own hub: the run its message
	// starts is waited on with it, by it alone.
	ID string `json:"id"`
}

type fedMessage struct {
	From     fedFrom `json:"from"`
	To       string  `json:"to"`
	Text     string  `json:"text"`
	Mode     string  `json:"mode,omitempty"`
	ClientID string  `json:"clientId"`
}

type fedDelivery struct {
	To       string `json:"to"`
	RunID    string `json:"runId"`
	Delivery string `json:"delivery"`
}

type fedRun struct {
	Name         string `json:"name"`
	Status       string `json:"status"`
	Ended        bool   `json:"ended"`
	Text         string `json:"text,omitempty"`
	StillWorking string `json:"stillWorking,omitempty"`
	Note         string `json:"note,omitempty"`
}

// ---- sanitising ----

// fedDisplay makes a string the other hub sent fit to show: no control or
// format characters (which could forge a line or turn text around), spaces
// collapsed, at most max runes.
func fedDisplay(s string, max int) string {
	var b strings.Builder
	n, space := 0, false
	for _, r := range s {
		if r == unicode.ReplacementChar || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Co, r) {
			continue
		}
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			space = b.Len() > 0
			continue
		}
		if n >= max {
			break
		}
		if space {
			b.WriteByte(' ')
			n++
			space = false
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// fedLogin reports whether s, an owner login another hub sent, is one this
// hub shows: 1 to 200 ASCII letters, digits, '@', '.', '_', '+' or '-'.
// Nothing that could close a quote or a bracket, or forge a line.
func fedLogin(s string) bool {
	if s == "" || len(s) > 200 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("@._+-", r)) {
			return false
		}
	}
	return true
}

// fedMachine is a machine name another hub sent, fit to show: letters,
// digits, spaces and '.', '_', '-', '\” only, at most 100 runes.
func fedMachine(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ' || strings.ContainsRune("._-'", r) {
			return r
		}
		return -1
	}, fedDisplay(s, 100)))
}

// fedText is fedDisplay for a longer text (a run's answer): line breaks and
// tabs are kept, other control and format characters dropped.
func fedText(s string, maxBytes int) string {
	var b strings.Builder
	for _, r := range s {
		if r == '\n' || r == '\t' || !(unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar) {
			if b.Len()+len(string(r)) > maxBytes {
				break
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

// fedToken reports whether s is an opaque id another hub may send (a
// thread, run or client id): 1 to 64 letters, digits, '-', '_' or '.'.
func fedToken(s string) bool { return setup.ValidNodeID(s) }

// fedSenderID is the sender a run records for a message from agent from of
// a linked hub (agent.Run.SenderThreadID): the link and that agent, so a
// run is waited on only by the agent whose message started it, over the
// link it came by.
func fedSenderID(link, from string) string { return agent.LinkedSenderPrefix + link + ":" + from }

func randomToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ---- inbound: the other hub's node calls this one ----

// fedForbid is every refusal of a caller that is not an admitted linked
// hub: the same answer, so a stranger learns nothing (not even whether a
// link exists).
func fedForbid(w http.ResponseWriter) {
	writeError(w, http.StatusForbidden, "forbidden")
}

// federationHandler serves the protocol. It is mounted outside the people's
// middleware: every route admits its caller with fedAdmit.
func (s *Server) federationHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+fedPrefix+"hello", s.fedHello)
	mux.HandleFunc("GET "+fedPrefix+"agents", s.fedListAgents)
	mux.HandleFunc("POST "+fedPrefix+"messages", s.fedMessage)
	mux.HandleFunc("GET "+fedPrefix+"runs/{id}", s.fedRunState)
	mux.HandleFunc("GET "+fedPrefix+"shared", s.fedShared)
	mux.HandleFunc("GET "+fedPrefix+"shared/{id}/items", s.fedSharedItems)
	mux.HandleFunc("POST "+fedPrefix+"shared/{id}/messages", s.fedSharedMessage)
	mux.HandleFunc("POST "+fedPrefix+"shared/{id}/interrupt", s.fedSharedInterrupt)
	mux.HandleFunc("GET "+fedPrefix+"shared/{id}/media/{mid}", s.fedSharedMedia)
	mux.HandleFunc("POST "+fedPrefix+"shared/{id}/away", s.fedAwayClaim)
	mux.HandleFunc("POST "+fedPrefix+"shared/{id}/away/{lease}", s.fedAwayResult)
	mux.HandleFunc("POST "+fedPrefix+"shared/{id}/away/{lease}/release", s.fedAwayRelease)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A browser never calls these; a page of any origin that tried
		// would act on its visitor's tailnet identity.
		if r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
			fedForbid(w)
			return
		}
		if _, pattern := mux.Handler(r); pattern == "" {
			fedForbid(w)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// fedAdmit admits the caller of r as the other hub of one of this hub's
// links, or writes the refusal. The tailnet names the calling node (WhoIs,
// never anything the caller sent): a tagged node, or one whose owner is no
// link's expected owner, is refused; so is any node but the one a link is
// pinned to, and before a pin, any node not at the link's host name. The
// first contact that matches pins the node. active also requires the link
// to be mutual (every call but the hello).
func (s *Server) fedAdmit(w http.ResponseWriter, r *http.Request, active bool) (setup.Link, *federation, bool) {
	f := s.federation()
	st := s.store()
	if f == nil || st == nil || s.auth == nil {
		fedForbid(w)
		return setup.Link{}, nil, false
	}
	who, err := s.auth.WhoIs(r.Context(), r.RemoteAddr)
	if err != nil || who == nil || who.Node == nil || who.UserProfile == nil {
		fedForbid(w)
		return setup.Link{}, nil, false
	}
	l, ok := matchLink(st.Links(), who)
	if !ok {
		if node := string(who.Node.StableID); f.refusedLog.allow(node, time.Now()) {
			log.Printf("federation: refused node %q (login %q) at %s: no link (logged once a minute per node)", node, who.UserProfile.LoginName, r.URL.Path)
		}
		fedForbid(w)
		return setup.Link{}, nil, false
	}
	if l.NodeID == "" {
		node := string(who.Node.StableID)
		if err := st.PinLink(l.ID, node, time.Now().UnixMilli()); err != nil {
			fedForbid(w)
			return setup.Link{}, nil, false
		}
		l.NodeID = node
		log.Printf("federation: link %q pinned to node %q (first contact, inbound)", l.Label, node)
	}
	if active && l.ConfirmedAt == 0 {
		log.Printf("federation: refused %q at %s: the link is not mutual yet", l.Label, r.URL.Path)
		fedForbid(w)
		return setup.Link{}, nil, false
	}
	lim := f.inRead
	if r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/messages") || strings.Contains(r.URL.Path, "/away")) {
		// A message, and every away-turn call (claim, answer, release): the
		// message budget, not the reads'.
		lim = f.inMsg
	}
	if !lim.allow(l.ID, time.Now()) {
		writeError(w, http.StatusTooManyRequests, "too many requests over this link; slow down")
		return setup.Link{}, nil, false
	}
	return l, f, true
}

// matchLink is the link the node who answers for, if any (fedAdmit).
func matchLink(links []setup.Link, who *apitype.WhoIsResponse) (setup.Link, bool) {
	if who == nil || who.Node == nil || who.UserProfile == nil || len(who.Node.Tags) > 0 {
		return setup.Link{}, false
	}
	login := who.UserProfile.LoginName
	node := string(who.Node.StableID)
	name := strings.ToLower(strings.TrimSuffix(who.Node.Name, "."))
	if login == "" || node == "" {
		return setup.Link{}, false
	}
	for _, l := range links {
		if !strings.EqualFold(l.Owner, login) {
			continue
		}
		if l.NodeID != "" {
			if l.NodeID == node {
				return l, true
			}
			continue
		}
		if name != "" && name == l.Host() {
			return l, true
		}
	}
	return setup.Link{}, false
}

// decodeStrict reads one JSON value of at most limit bytes into v: unknown
// fields and trailing data are refused.
func decodeStrict(w http.ResponseWriter, r *http.Request, limit int64, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}

// fedHello answers whether this hub has the caller linked: being admitted
// at all says it has. The caller says hello only over a link its admin
// added, so its hello, admitted, also shows this hub that the link is
// mutual: it is recorded so at once, with no hello back (which a node shared
// one way only could never answer, and which would make each hub wait on the
// other).
func (s *Server) fedHello(w http.ResponseWriter, r *http.Request) {
	l, _, ok := s.fedAdmit(w, r, false)
	if !ok {
		return
	}
	var req struct {
		Version int `json:"version"`
	}
	if err := decodeStrict(w, r, 4<<10, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid hello")
		return
	}
	if l.ConfirmedAt == 0 {
		if err := s.store().SetLinkConfirmed(l.ID, time.Now().UnixMilli()); err != nil {
			writeError(w, http.StatusServiceUnavailable, "could not record the link; retry")
			return
		}
		log.Printf("federation: link %q is mutual (the other side said hello)", l.Label)
	}
	writeJSON(w, http.StatusOK, fedHelloAnswer{Version: fedVersion, Confirmed: true})
}

// fedTargets are this hub's chats a linked hub's agents may message over
// link l: its admins' chats (team members' too when the admin let the link
// reach the team), never a Conductor (it acts for its person on what it is
// told), nothing archived or being deleted.
func (s *Server) fedTargets(ctx context.Context, l setup.Link) ([]agent.Thread, error) {
	ts, err := s.chat.opts.Store.ListThreads(ctx, store.ThreadFilter{IncludeSettled: true})
	if err != nil {
		return nil, err
	}
	out := ts[:0]
	for _, t := range ts {
		if s.fedReaches(l, t) {
			out = append(out, t)
		}
	}
	return out, nil
}

// fedReaches reports whether thread t may take a message over link l.
func (s *Server) fedReaches(l setup.Link, t agent.Thread) bool {
	if t.ArchivedAt != 0 || t.DeletingAt != 0 || t.Conductor || t.Owner == "" || s.auth == nil {
		return false
	}
	if s.auth.IsAdmin(t.Owner) {
		return true
	}
	st := s.store()
	return l.ReachTeam && st != nil && st.IsMember(t.Owner)
}

// fedSees is the thread manager's visibility rule for a linked hub's
// message (callerSees): the link still there and mutual, and the chat one
// it reaches.
func (s *Server) fedSees(c agent.Caller, t agent.Thread) bool {
	st := s.store()
	if c.Linked != nil && c.Linked.Person && c.Linked.Link == localShareLink && c.AgentOf != "" {
		// A teammate of this Papaya writing in a chat shared with them.
		return s.shareRole(context.Background(), localLink(), c.Linked.Owner, t) == agent.ShareCollaborator
	}
	if c.Linked == nil || c.AgentOf == "" || st == nil || s.federation() == nil {
		return false
	}
	l, ok := st.Link(c.Linked.Link)
	if !ok || l.ConfirmedAt == 0 {
		return false
	}
	if c.Linked.Person {
		// A person writing in a chat shared with them: only that chat, and
		// only while it is still shared with them as a collaborator.
		return s.shareRole(context.Background(), l, c.Linked.Owner, t) == agent.ShareCollaborator
	}
	return s.fedReaches(l, t)
}

func (s *Server) fedListAgents(w http.ResponseWriter, r *http.Request) {
	l, _, ok := s.fedAdmit(w, r, true)
	if !ok {
		return
	}
	ts, err := s.fedTargets(r.Context(), l)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "could not list the agents; retry")
		return
	}
	out := fedAgents{Agents: []fedAgent{}}
	for _, t := range ts {
		out.Agents = append(out.Agents, fedAgent{
			ID: t.ID, Name: peers.ThreadName(t), Machine: t.MachineName, State: chatState(t), Provider: t.Agent, Model: t.Model, Owner: t.Owner,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// fedResolve finds the chat a linked hub's message names, among the ones
// the link reaches: its exact name, title or id, without case. Anything
// ambiguous is refused, never guessed.
func (s *Server) fedResolve(ctx context.Context, l setup.Link, name string) (agent.Thread, int, error) {
	ts, err := s.fedTargets(ctx, l)
	if err != nil {
		return agent.Thread{}, http.StatusServiceUnavailable, errors.New("could not list the agents; retry")
	}
	want := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "chat:")))
	var hits []agent.Thread
	for _, t := range ts {
		for _, c := range []string{t.Name, t.Title, t.ID} {
			if c != "" && strings.ToLower(strings.TrimSpace(c)) == want {
				hits = append(hits, t)
				break
			}
		}
	}
	switch len(hits) {
	case 0:
		return agent.Thread{}, http.StatusNotFound, fmt.Errorf("no agent you may message is called %q on that Papaya", fedDisplay(name, 100))
	case 1:
		return hits[0], 0, nil
	}
	return agent.Thread{}, http.StatusConflict, fmt.Errorf("%q could mean %d agents on that Papaya; name one by its address from list_agents (its id, then @ and the hub)", fedDisplay(name, 100), len(hits))
}

// fedMessage delivers one message from a linked hub's agent: as an agent's
// message (never a person's), signed with the other hub's name as this
// hub's admin gave it, the owner that hub reports and the link's own owner,
// with no authority (its run never goes above auto: threads.senderMode; and
// nothing of the sender's mode is lent). It always starts a turn of its own
// or queues one, so the sender can wait for exactly that run.
func (s *Server) fedMessage(w http.ResponseWriter, r *http.Request) {
	l, _, ok := s.fedAdmit(w, r, true)
	if !ok {
		return
	}
	var m fedMessage
	if err := decodeStrict(w, r, fedMaxRequest, &m); err != nil {
		writeError(w, http.StatusBadRequest, "invalid message")
		return
	}
	from := fedDisplay(m.From.Agent, 100)
	owner := m.From.Owner
	machine := fedMachine(m.From.Machine)
	switch {
	case from == "" || !fedLogin(owner) || !fedToken(m.From.ID):
		writeError(w, http.StatusBadRequest, "the sender is incomplete")
		return
	case strings.TrimSpace(m.To) == "" || len(m.To) > 200:
		writeError(w, http.StatusBadRequest, "to is required")
		return
	case strings.TrimSpace(m.Text) == "":
		writeError(w, http.StatusBadRequest, "text is required")
		return
	case len(m.Text) > peers.MaxMessageBytes:
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the message is longer than %d bytes", peers.MaxMessageBytes))
		return
	case !fedToken(m.ClientID):
		writeError(w, http.StatusBadRequest, "clientId is required")
		return
	}
	switch m.Mode {
	case "", agent.SendAuto, agent.SendQueue:
	default:
		writeError(w, http.StatusBadRequest, `mode is "auto" or "queue"`)
		return
	}
	t, code, err := s.fedResolve(r.Context(), l, m.To)
	if err != nil {
		writeError(w, code, err.Error())
		return
	}
	policy, err := s.chat.opts.Store.PolicyVersion(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "could not check access; retry")
		return
	}
	caller := agent.Caller{
		// A principal no tailnet login can be: receipts (clientId) are kept
		// per link, and nothing keyed by login ever matches it.
		Login:   fedLoginPrefix + l.ID,
		AgentOf: fedSenderID(l.ID, m.From.ID), AgentName: from, AgentMachine: machine,
		Policy: policy,
		Linked: &agent.LinkedSender{Link: l.ID, Hub: l.Label, Owner: owner, HubOwner: l.Owner},
	}
	d, _, err := peerBackend{s: s}.deliverID(r.Context(), caller, target{chat: &t}, m.Text, agent.SendQueue, "fed-"+m.ClientID)
	if err != nil {
		log.Printf("federation: message from %q of %q on %q to %q refused: %v", from, owner, l.Label, peers.ThreadName(t), err)
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	log.Printf("federation: message from %q of %q on %q to %q (%s), run %s, %d bytes", from, owner, l.Label, d.To, t.ID, d.RunID, len(m.Text))
	writeJSON(w, http.StatusOK, fedDelivery{To: d.To, RunID: d.RunID, Delivery: d.Delivery})
}

// fedRunState answers the state of a run, and its last answer once it
// ended, only to the agent whose message started it, over the link it came
// by: any other run reads as missing.
func (s *Server) fedRunState(w http.ResponseWriter, r *http.Request) {
	l, _, ok := s.fedAdmit(w, r, true)
	if !ok {
		return
	}
	runID, from := r.PathValue("id"), r.URL.Query().Get("from")
	notFound := func() { writeError(w, http.StatusNotFound, "no such run") }
	if !fedToken(runID) || !fedToken(from) {
		notFound()
		return
	}
	st := s.chat.opts.Store
	run, err := st.GetRun(r.Context(), runID)
	if err != nil || run.SenderThreadID != fedSenderID(l.ID, from) {
		notFound()
		return
	}
	t, err := st.GetThread(r.Context(), run.ThreadID)
	if err != nil || !s.fedReaches(l, t) {
		notFound()
		return
	}
	b := peerBackend{s: s}
	res := fedRun{Name: peers.ThreadName(t), Status: string(run.Status), Ended: runEnded(run.Status)}
	if res.Ended {
		res.Text = fedText(b.lastAnswer(r.Context(), t.ID, run.ID), fedMaxText)
		if run.Status == agent.RunCompleted {
			res.StillWorking, res.Note = b.stillWorking(r.Context(), t.ID, run.ID), peers.TurnEndedNote
		}
	}
	writeJSON(w, http.StatusOK, res)
}

// ---- outbound: this hub calls a linked one ----

// Errors of a call to a linked hub.
var (
	errFedUnreachable = errors.New("could not be reached")
	errFedRefused     = errors.New("refused this Papaya: the link is not active on its side (its admin has not added this Papaya, or removed it)")
	errFedUnsupported = errors.New("does not support linked Papayas yet (its admin must update it)")
	errFedIdentity    = errors.New("is answered by a different tailnet node than the one this link is pinned to (or one of another owner); nothing was sent")
	errFedBusy        = errors.New("is busy (too many requests over this link); try again in a minute")
)

// fedError is a refusal the other hub explained (a name it does not know,
// a message too long): its words, made fit to show.
type fedError struct {
	code int
	msg  string
}

func (e fedError) Error() string { return e.msg }

// identityError carries why the answering node was refused through the
// HTTP client.
type identityError struct{ why string }

func (e identityError) Error() string { return "linked hub identity: " + e.why }

// fedCallResult is what a call learned besides its answer.
type fedCallResult struct {
	node string // the node that answered (verified)
}

// call makes one request to linked hub l over this hub's tailnet node and
// decodes its answer into out. The connection is checked before anything is
// written on it: the tailnet must name a node of l's owner, the pinned node
// when there is one, else the node at l's host. Redirects are never
// followed; every call is bounded by fedTimeout (or ctx).
func (f *federation) call(ctx context.Context, l setup.Link, method, path string, body, out any) (fedCallResult, error) {
	var res fedCallResult
	if f.d.Dial == nil || f.d.WhoIs == nil {
		return res, errFedUnreachable
	}
	base, err := setup.NormalizeLinkURL(l.URL)
	if err != nil || !strings.HasPrefix(base, "https://") {
		return res, errFedUnreachable
	}
	var mu sync.Mutex
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := f.d.Dial(ctx, "tcp", addr)
		if err != nil {
			return nil, err
		}
		who, err := f.d.WhoIs.WhoIs(ctx, conn.RemoteAddr().String())
		if err != nil {
			conn.Close()
			return nil, identityError{"the tailnet does not know the address"}
		}
		got, ok := matchLink([]setup.Link{l}, who)
		if !ok || got.ID != l.ID {
			conn.Close()
			return nil, identityError{"not the linked node"}
		}
		mu.Lock()
		res.node = string(who.Node.StableID)
		mu.Unlock()
		return conn, nil
	}
	tr := &http.Transport{
		DialContext:            dial,
		DisableKeepAlives:      true,
		TLSHandshakeTimeout:    fedTimeout,
		ResponseHeaderTimeout:  fedTimeout,
		MaxResponseHeaderBytes: 64 << 10,
	}
	if f.d.TLS != nil {
		tr.TLSClientConfig = f.d.TLS.Clone()
	}
	defer tr.CloseIdleConnections()
	timeout := fedTimeout
	if _, raw := out.(*fedRawAnswer); raw {
		timeout = 3 * time.Minute // a file of up to 50 MB
	}
	client := &http.Client{
		Transport:     tr,
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return res, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		return res, errFedUnreachable
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		var ie identityError
		if errors.As(err, &ie) {
			log.Printf("federation: %q: %v", l.Label, ie)
			return res, errFedIdentity
		}
		return res, errFedUnreachable
	}
	defer resp.Body.Close()
	limit := int64(fedMaxAnswer)
	rawOut, isRaw := out.(*fedRawAnswer)
	if isRaw {
		limit = rawOut.max
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return res, errFedUnreachable
	}
	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusForbidden:
		// This protocol refuses in JSON; a Papaya without it answers from
		// its people's middleware, in plain text.
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			return res, errFedUnsupported
		}
		return res, errFedRefused
	case resp.StatusCode == http.StatusTooManyRequests:
		return res, errFedBusy
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		msg := fedDisplay(e.Error, 300)
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return res, fedError{resp.StatusCode, msg}
	default:
		return res, errFedUnreachable
	}
	if isRaw {
		rawOut.data, rawOut.mime, rawOut.disposition = data, resp.Header.Get("Content-Type"), resp.Header.Get("Content-Disposition")
		return res, nil
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return res, errFedUnreachable
		}
	}
	return res, nil
}

// fedRawAnswer takes a call's answer as bytes (a shared chat's media file),
// up to max, instead of JSON.
type fedRawAnswer struct {
	max               int64
	data              []byte
	mime, disposition string
}

// do is call for every request but the hello: a refusal means the other
// side no longer admits this hub, which this hub records (fail closed: the
// link is used again only after a hello succeeds).
func (f *federation) do(ctx context.Context, st *setup.Store, l setup.Link, method, path string, body, out any) error {
	_, err := f.call(ctx, l, method, path, body, out)
	if fedRefusal(err) && st != nil {
		log.Printf("federation: link %q is no longer mutual (the other side refused this Papaya)", l.Label)
		_ = st.SetLinkConfirmed(l.ID, 0)
	}
	return err
}

// fedRefusal reports whether err says the other side does not admit this
// hub (or cannot: it does not speak the protocol).
func fedRefusal(err error) bool {
	return errors.Is(err, errFedRefused) || errors.Is(err, errFedUnsupported)
}

// helloResult is what one hello found.
type helloResult struct {
	ok        bool // the other side admitted this hub
	confirmed bool // and counts the link as mutual too
}

// hello says hello to linked hub l and records what it learned: the node
// that answered (pinned on the first contact), and whether the other side
// admits this hub (the link is mutual) or no longer does. One hello per
// link at a time: whoever wants one while it is under way gets its result.
func (f *federation) hello(ctx context.Context, st *setup.Store, l setup.Link) (helloResult, error) {
	f.mu.Lock()
	if c := f.helloing[l.ID]; c != nil {
		f.mu.Unlock()
		select {
		case <-c.done:
			return c.res, c.err
		case <-ctx.Done():
			return helloResult{}, errFedUnreachable
		}
	}
	c := &helloCall{done: make(chan struct{})}
	f.helloing[l.ID] = c
	f.mu.Unlock()
	c.res, c.err = f.helloOnce(ctx, st, l)
	f.mu.Lock()
	delete(f.helloing, l.ID)
	f.mu.Unlock()
	close(c.done)
	return c.res, c.err
}

func (f *federation) helloOnce(ctx context.Context, st *setup.Store, l setup.Link) (helloResult, error) {
	var ans fedHelloAnswer
	res, err := f.call(ctx, l, http.MethodPost, fedPrefix+"hello", map[string]int{"version": fedVersion}, &ans)
	now := time.Now().UnixMilli()
	switch {
	case err == nil:
		cur, ok := st.Link(l.ID)
		if !ok {
			return helloResult{}, errors.New("that link was removed")
		}
		if cur.NodeID != "" && cur.NodeID != res.node {
			// Pinned meanwhile (the other side's first contact) to another
			// node than the one that answered: that answer proves nothing.
			return helloResult{}, errFedIdentity
		}
		if cur.NodeID == "" && res.node != "" {
			if perr := st.PinLink(l.ID, res.node, now); perr != nil {
				return helloResult{}, errFedIdentity
			}
			log.Printf("federation: link %q pinned to node %q (first contact, outbound)", l.Label, res.node)
		}
		if cur.ConfirmedAt == 0 {
			log.Printf("federation: link %q is mutual (the other side admitted this Papaya)", l.Label)
		}
		_ = st.SetLinkConfirmed(l.ID, now)
		return helloResult{ok: true, confirmed: ans.Confirmed}, nil
	case fedRefusal(err):
		if cur, ok := st.Link(l.ID); ok && cur.ConfirmedAt != 0 {
			log.Printf("federation: link %q is no longer mutual (the other side refused this Papaya)", l.Label)
		}
		_ = st.SetLinkConfirmed(l.ID, 0)
	}
	return helloResult{}, err
}

// active is link id, made mutual first when this hub has not yet seen the
// other side admit it.
func (f *federation) active(ctx context.Context, st *setup.Store, id string) (setup.Link, error) {
	l, ok := st.Link(id)
	if !ok {
		return setup.Link{}, errors.New("that link was removed")
	}
	if l.ConfirmedAt != 0 {
		return l, nil
	}
	if _, err := f.hello(ctx, st, l); err != nil {
		return setup.Link{}, err
	}
	l, ok = st.Link(id)
	if !ok || l.ConfirmedAt == 0 {
		return setup.Link{}, errFedRefused
	}
	return l, nil
}

// noteSent records that agent by started run on link's hub, messaging to.
func (f *federation) noteSent(link, run, by, to string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	if len(f.sent) >= fedSentMax {
		for k, v := range f.sent {
			if now.Sub(v.at) > fedSentTTL {
				delete(f.sent, k)
			}
		}
		for k := range f.sent {
			if len(f.sent) < fedSentMax {
				break
			}
			delete(f.sent, k)
		}
	}
	f.sent[link+"\x00"+run] = fedSent{by: by, to: to, at: now}
}

// sentBy is the record of run on link, when agent by started it.
func (f *federation) sentBy(link, run, by string) (fedSent, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.sent[link+"\x00"+run]
	if !ok || v.by != by || time.Since(v.at) > fedSentTTL {
		return fedSent{}, false
	}
	return v, true
}

// forget drops every record of runs on link (the link was removed).
func (f *federation) forget(link string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k := range f.sent {
		if strings.HasPrefix(k, link+"\x00") {
			delete(f.sent, k)
		}
	}
}

// ---- the admin's routes (Settings > Linked Papayas) ----

// linkView is one link as the admin's page shows it.
type linkView struct {
	ID        string `json:"id"`
	URL       string `json:"url"`
	Label     string `json:"label"`
	Owner     string `json:"owner"`
	Pinned    bool   `json:"pinned"`
	ReachTeam bool   `json:"reachTeam"`
	AddedBy   string `json:"addedBy"`
	AddedAt   int64  `json:"addedAt"`
	// Status: active, waiting (the other side has not added this hub, or is
	// still confirming), unreachable, or identity (another node answers).
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

type linksView struct {
	Available bool       `json:"available"`
	Self      selfView   `json:"self"`
	Links     []linkView `json:"links"`
}

type selfView struct {
	URL   string `json:"url"`
	Owner string `json:"owner"`
}

func (s *Server) federationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/federation/links", s.adminOnly(s.listLinks))
	mux.HandleFunc("POST /api/federation/links", s.adminOnly(s.browserOnly(s.addLink)))
	mux.HandleFunc("PATCH /api/federation/links/{id}", s.adminOnly(s.browserOnly(s.patchLink)))
	mux.HandleFunc("DELETE /api/federation/links/{id}", s.adminOnly(s.browserOnly(s.removeLink)))
}

// linkStatus says hello to l now and tells the admin what came of it.
func (s *Server) linkStatus(ctx context.Context, f *federation, l setup.Link) linkView {
	res, err := f.hello(ctx, s.store(), l)
	if cur, ok := s.store().Link(l.ID); ok {
		l = cur // pinned by that hello, or by the other side's
	}
	v := linkView{ID: l.ID, URL: l.URL, Label: l.Label, Owner: l.Owner, Pinned: l.NodeID != "", ReachTeam: l.ReachTeam, AddedBy: l.AddedBy, AddedAt: l.AddedAt}
	switch {
	case err == nil && res.confirmed:
		v.Status = "active"
	case err == nil:
		v.Status, v.Detail = "waiting", "The other Papaya is confirming this link; check again in a moment."
	case errors.Is(err, errFedUnsupported):
		v.Status, v.Detail = "waiting", "The other Papaya does not support linking yet: ask its admin to update it, then to add this Papaya."
	case errors.Is(err, errFedRefused):
		v.Status, v.Detail = "waiting", "Waiting for the other side: its admin must add this Papaya with exactly this Papaya's address and owner (shown above), from a Papaya recent enough to have Linked Papayas. This Papaya's tailnet node must belong to a person, not a tag."
	case errors.Is(err, errFedIdentity):
		v.Status, v.Detail = "identity", "A different tailnet node, or another owner's, answers at that address than the one this link was made with. Nothing is sent to it. If the other Papaya really moved, remove the link and add it again."
	default:
		v.Status, v.Detail = "unreachable", "The other Papaya could not be reached over the tailnet. Is it running, and shared with this tailnet?"
		if l.ConfirmedAt != 0 {
			v.Detail += " (The link itself is mutual.)"
		}
	}
	return v
}

func (s *Server) linksOn(w http.ResponseWriter) (*federation, *setup.Store, bool) {
	f, st := s.federation(), s.store()
	if f == nil || st == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "linked Papayas are not available on this hub", "code": "federation_off"})
		return nil, nil, false
	}
	return f, st, true
}

func (s *Server) selfView(f *federation) selfView {
	if f.d.Self == nil {
		return selfView{}
	}
	u, o := f.d.Self()
	return selfView{URL: u, Owner: o}
}

func (s *Server) listLinks(w http.ResponseWriter, r *http.Request) {
	f, st, ok := s.linksOn(w)
	if !ok {
		return
	}
	links := st.Links()
	out := linksView{Available: true, Self: s.selfView(f), Links: make([]linkView, len(links))}
	if r.URL.Query().Get("check") == "0" {
		// The page only asks whether there is anything to show: no hellos.
		for i, l := range links {
			out.Links[i] = linkView{ID: l.ID, URL: l.URL, Label: l.Label, Owner: l.Owner, Pinned: l.NodeID != "", ReachTeam: l.ReachTeam, AddedBy: l.AddedBy, AddedAt: l.AddedAt}
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), fedListTimeout)
	defer cancel()
	var wg sync.WaitGroup
	for i, l := range links {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out.Links[i] = s.linkStatus(ctx, f, l)
		}()
	}
	wg.Wait()
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) addLink(w http.ResponseWriter, r *http.Request) {
	f, st, ok := s.linksOn(w)
	if !ok {
		return
	}
	var req struct {
		URL       string `json:"url"`
		Label     string `json:"label"`
		Owner     string `json:"owner"`
		ReachTeam bool   `json:"reachTeam"`
	}
	if err := decodeStrict(w, r, 4<<10, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	user, _ := tsnode.UserFrom(r.Context())
	if self := s.selfView(f); self.URL != "" {
		if u, err := setup.NormalizeLinkURL(req.URL); err == nil && strings.EqualFold(u, self.URL) {
			writeError(w, http.StatusBadRequest, "that is this Papaya's own address")
			return
		}
	}
	// Linking lets another person's agents message chats here: an
	// authority-bearing change, like the team's (personOnlyChanges).
	var l setup.Link
	var err error
	if !s.linkChange(r, true, func() {
		l, err = st.AddLink(setup.Link{
			ID: "l" + randomToken(8), URL: req.URL, Label: req.Label, Owner: req.Owner, ReachTeam: req.ReachTeam,
			AddedBy: user, AddedAt: time.Now().UnixMilli(),
		})
	}) {
		writeError(w, http.StatusForbidden, errNeedsPersonDevice)
		return
	}
	if err != nil {
		if errors.Is(err, setup.ErrInvalidLink) {
			writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), setup.ErrInvalidLink.Error()+": "))
			return
		}
		writeError(w, http.StatusInternalServerError, "could not save the link")
		return
	}
	log.Printf("federation: %s added link %q to %s (owner %q, team %v)", user, l.Label, l.URL, l.Owner, l.ReachTeam)
	ctx, cancel := context.WithTimeout(r.Context(), fedListTimeout)
	defer cancel()
	writeJSON(w, http.StatusCreated, s.linkStatus(ctx, f, l))
}

func (s *Server) patchLink(w http.ResponseWriter, r *http.Request) {
	f, st, ok := s.linksOn(w)
	if !ok {
		return
	}
	var req struct {
		ReachTeam *bool `json:"reachTeam"`
	}
	if err := decodeStrict(w, r, 4<<10, &req); err != nil || req.ReachTeam == nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	var l setup.Link
	var err error
	if !s.linkChange(r, *req.ReachTeam, func() { l, err = st.SetLinkReachTeam(r.PathValue("id"), *req.ReachTeam) }) {
		writeError(w, http.StatusForbidden, errNeedsPersonDevice)
		return
	}
	if err != nil {
		writeError(w, http.StatusNotFound, "no such link")
		return
	}
	user, _ := tsnode.UserFrom(r.Context())
	log.Printf("federation: %s set link %q to reach the team: %v", user, l.Label, l.ReachTeam)
	ctx, cancel := context.WithTimeout(r.Context(), fedListTimeout)
	defer cancel()
	writeJSON(w, http.StatusOK, s.linkStatus(ctx, f, l))
}

// linkChange runs apply, the store write of a link change, under the
// gate's write side, after mayChangePolicy when the change widens who may
// message this hub's chats (removing a link, or narrowing one, needs only
// the admin role): the authorisation and the write are one step, as the
// barrier makes them for the team. It reports false, applying nothing, when
// the caller may not. A message from a linked hub already being decided is
// fenced at dispatch instead (fedRowAllowed): its run starts only if the
// link still reaches the chat then.
func (s *Server) linkChange(r *http.Request, widens bool, apply func()) bool {
	c := s.chat
	c.writeGate()
	defer c.gate.Unlock()
	if widens && !s.mayChangePolicy(r) {
		return false
	}
	apply()
	return true
}

// fedRowAllowed is the dispatch gate's rule for a row a linked hub's
// message decided (its decider is "linked:<link>"): the link must still be
// there and mutual, and still reach the chat, when the row is written. So
// a link removed, or one no longer reaching the team, withdraws what its
// messages queued. The caller holds the gate's read side.
func (s *Server) fedRowAllowed(ctx context.Context, d threads.DispatchInfo) bool {
	id, ok := strings.CutPrefix(d.Login, fedLoginPrefix)
	if !ok {
		return true
	}
	if login, ok := strings.CutPrefix(id, localShareLink+":"); ok {
		// A teammate's row: only while the chat is shared with that very
		// teammate as a collaborator.
		t, err := s.chat.opts.Store.GetThread(ctx, d.ThreadID)
		return err == nil && s.shareRole(ctx, localLink(), login, t) == agent.ShareCollaborator
	}
	if id == localShareLink {
		return false // no sender named: never
	}
	st := s.store()
	if st == nil || s.federation() == nil {
		return false
	}
	l, ok := st.Link(id)
	if !ok || l.ConfirmedAt == 0 {
		return false
	}
	t, err := s.chat.opts.Store.GetThread(ctx, d.ThreadID)
	return err == nil && (s.fedReaches(l, t) || s.sharedOver(ctx, l, t))
}

// fedLoginPrefix starts the principal of a linked hub's messages
// (agent.Caller.Login "linked:<link>"), a login no tailnet login can be.
const fedLoginPrefix = "linked:"

func (s *Server) removeLink(w http.ResponseWriter, r *http.Request) {
	f, st, ok := s.linksOn(w)
	if !ok {
		return
	}
	var l setup.Link
	var found bool
	var err error
	s.linkChange(r, false, func() { l, found, err = st.RemoveLink(r.PathValue("id")) })
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not save")
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "no such link")
		return
	}
	f.forget(l.ID)
	user, _ := tsnode.UserFrom(r.Context())
	log.Printf("federation: %s removed link %q to %s", user, l.Label, l.URL)
	w.WriteHeader(http.StatusNoContent)
}

// validRemoteRun reports whether a run id another hub returned can be kept
// and sent back to it.
func validRemoteRun(id string) bool { return fedToken(id) }

// fedURLPath escapes one path segment.
func fedURLPath(s string) string { return url.PathEscape(s) }
