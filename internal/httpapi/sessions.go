package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"tailscale.com/ipn/ipnstate"

	"github.com/martoast/papaya/internal/hub"
	"github.com/martoast/papaya/internal/sshx"
	"github.com/martoast/papaya/internal/tsnode"
)

// owner extracts the authenticated identity. Its absence means the middleware
// was bypassed, which is a wiring bug, not a client error.
func owner(w http.ResponseWriter, r *http.Request) (string, bool) {
	u, ok := tsnode.UserFrom(r.Context())
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden")
		return "", false
	}
	return u, true
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return
	}

	sessions := s.sessionsFor(sc)
	views := make([]hub.View, 0, len(sessions))
	for _, sess := range sessions {
		views = append(views, viewFor(sc, sess))
	}
	writeJSON(w, http.StatusOK, views)
}

type createRequest struct {
	Host   string `json:"host"`
	User   string `json:"user"`
	Name   string `json:"name"`
	Cols   int    `json:"cols"`
	Rows   int    `json:"rows"`
	Cwd    string `json:"cwd,omitempty"`
	Thread string `json:"thread,omitempty"`
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return
	}
	user := sc.user

	var req createRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	req.Thread = strings.TrimSpace(req.Thread)
	req.Host = strings.TrimSpace(req.Host)
	req.User = strings.TrimSpace(req.User)

	if req.Thread != "" && (s.chat == nil || !s.chat.linkedTerminal) {
		// Off in this release (pilotLinkedTerminal): refused before any
		// lookup, check or remote command.
		writeRefusal(w, http.StatusForbidden, refusalLinkedTerminalOff,
			"a terminal for a chat is not available in this version of Papaya; open a terminal on the machine instead")
		return
	}

	var linkedTarget, linkedUID string
	if req.Thread != "" {
		// A chat-linked terminal resolves its machine, account and starting
		// folder from the thread itself so a caller can never point it at
		// another machine, account, or folder.
		if req.Host != "" || req.User != "" || req.Cwd != "" {
			writeError(w, http.StatusBadRequest, "host, user and cwd must not be set when thread is given")
			return
		}
		if s.chat == nil || s.chat.opts.Store == nil {
			writeError(w, http.StatusNotFound, notFoundBody)
			return
		}
		t, found, err := s.visibleThread(r.Context(), sc, req.Thread)
		if err != nil {
			log.Printf("session for thread %s: %v", req.Thread, err)
			writeError(w, http.StatusInternalServerError, "could not read the thread")
			return
		}
		if !found {
			writeError(w, http.StatusNotFound, notFoundBody)
			return
		}
		// Visibility (e.g. an admin viewing a member's thread) never grants a
		// shell as the thread owner's OS account. Refuse before any remote exec.
		if t.Owner != sc.user {
			writeError(w, http.StatusForbidden, "only the thread owner can open its linked terminal")
			return
		}
		target := strings.TrimSpace(t.Machine)
		acct := strings.TrimSpace(t.SSHUser)
		if !isTargetKey(target) || acct == "" {
			writeError(w, http.StatusConflict, "thread has no verified machine target")
			return
		}
		host, uid, code, err := s.verifyLinkedTarget(r.Context(), sc.user, target, acct)
		if err != nil {
			writeError(w, code, err.Error())
			return
		}
		linkedTarget = target
		linkedUID = uid
		req.Host = host
		req.User = acct
		if t.Cwd != "" && t.Cwd != "~" {
			req.Cwd = t.Cwd
		}
	}

	if req.Host == "" {
		writeError(w, http.StatusBadRequest, "host is required")
		return
	}
	req.Host = s.dialHost(req.Host)
	// A member may open a tab only on their own machines, as the account that
	// machine is set up with. The host they named is replaced by the machine's
	// own name, which is what is dialled.
	if host, acct, msg, ok := s.memberTarget(sc, req.Host, req.User); !ok {
		writeError(w, http.StatusForbidden, msg)
		return
	} else if sc.member {
		req.Host, req.User = host, acct
	}
	if req.User == "" {
		req.User = s.sshUserFor(req.Host)
	}
	if req.User == "" {
		writeError(w, http.StatusBadRequest, noAccountMessage(req.Host))
		return
	}

	// Both fields come from the client, and the picker is only a suggestion: a
	// scripted request can name any host and any account. These are the checks
	// that make the configured limits real rather than cosmetic.
	if s.opts.HostAllowed != nil && !s.opts.HostAllowed(req.Host) {
		log.Printf("denied: %s requested host %q, which is not in the allow list", user, req.Host)
		writeError(w, http.StatusForbidden, "that host is not permitted")
		return
	}
	if s.opts.SSHUserAllowed != nil && !s.opts.SSHUserAllowed(req.User) {
		log.Printf("denied: %s requested remote user %q on %s", user, req.User, req.Host)
		writeError(w, http.StatusForbidden, "that remote user is not permitted")
		return
	}

	sess, err := s.hub.CreateWithOptions(user, req.Host, req.User, req.Name, req.Cols, req.Rows, hub.CreateOptions{
		Cwd:       req.Cwd,
		Thread:    req.Thread,
		Target:    linkedTarget,
		TargetUID: linkedUID,
	})
	switch {
	case errors.Is(err, hub.ErrTooManySessions):
		writeError(w, http.StatusTooManyRequests, "session limit reached")
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, sess.View())
}

type patchRequest struct {
	Name  *string `json:"name"`
	Order *int    `json:"order"`
	Auto  bool    `json:"auto"`
	// Theme gives the tab its own theme; "" follows the owner's theme.
	Theme *string `json:"theme"`
}

func (s *Server) patchSession(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return
	}

	sess, err := s.sessionFor(sc, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}

	var req patchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	if req.Name != nil {
		// Auto-titles from the shell must never clobber a name the user typed;
		// the frontend guards this too, this is the authoritative check.
		sess.SetName(*req.Name, req.Auto)
	}
	if req.Order != nil {
		sess.SetOrder(*req.Order)
	}
	if req.Theme != nil {
		name := strings.TrimSpace(*req.Theme)
		if name != "" && name != "default" {
			if s.themes == nil {
				writeError(w, http.StatusNotFound, "themes are not available")
				return
			}
			if _, err := s.themes.Get(name); err != nil {
				writeError(w, http.StatusNotFound, "no theme called "+name)
				return
			}
		}
		sess.SetTheme(name)
	}

	writeJSON(w, http.StatusOK, viewFor(sc, sess))
}

func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return
	}

	sess, err := s.sessionFor(sc, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	s.hub.Remove(sess)
	w.WriteHeader(http.StatusNoContent)
}

// markSeen clears a session's attention flag, so a reload does not show a badge
// for something the user has already dealt with.
func (s *Server) markSeen(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return
	}

	sess, err := s.sessionFor(sc, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	sess.ClearAttention()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) serveWS(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return
	}

	sess, err := s.sessionFor(sc, r.URL.Query().Get("session"))
	if err != nil {
		// Another owner's session must be indistinguishable from a missing one.
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	hub.ServeWS(s.up, w, r, sess)
}

// sshUserFor is the account to connect as on host, defaulting to the one used
// everywhere when no per-host account is configured.
func (s *Server) sshUserFor(host string) string {
	if s.opts.SSHUserForHost != nil {
		if u := strings.TrimSpace(s.opts.SSHUserForHost(host)); u != "" {
			return u
		}
	}
	// The account a machine was set up with in the setup screen.
	if s.setup != nil && s.setup.d.Store != nil {
		if u := strings.TrimSpace(s.setup.d.Store.UserFor(host)); u != "" {
			return u
		}
	}
	return s.opts.DefaultSSHUser
}

// Host is an entry in the new-session host picker.
type Host struct {
	Name string `json:"name"`
	FQDN string `json:"fqdn"`
	// User is the account this host is reached as, so the picker can offer it
	// rather than making the user remember which machine wants which login.
	User   string `json:"user"`
	Online bool   `json:"online"`
	// Known reports whether Online is authoritative. A host configured via
	// PAPAYA_HOSTS but absent from tailnet status has no known state, and the
	// picker must still offer it: treating "unknown" as "offline" would make
	// every host unselectable whenever peer status is unavailable.
	Known bool `json:"known"`
}

// peerSnapshot holds an immutable view of tailnet peers' raw names, aliases,
// and online state. It never stores authorization, scope, user mapping, or
// chat eligibility.
type peerSnapshot struct {
	peers   []Host
	aliases map[string]string
}

func buildPeerSnapshot(st *ipnstate.Status) peerSnapshot {
	if st == nil || len(st.Peer) == 0 {
		return peerSnapshot{}
	}
	peers := make([]Host, 0, len(st.Peer))
	aliases := make(map[string]string, len(st.Peer)*3)
	for _, peer := range st.Peer {
		if peer == nil {
			continue
		}
		fqdn := strings.TrimSuffix(peer.DNSName, ".")
		name := shortName(fqdn, peer.HostName)
		if name == "" {
			continue
		}
		peers = append(peers, Host{Name: name, FQDN: fqdn, Online: peer.Online, Known: true})
		aliases[strings.ToLower(name)] = name
		if fqdn != "" {
			aliases[strings.ToLower(fqdn)] = name
		}
		if peer.HostName != "" {
			aliases[strings.ToLower(peer.HostName)] = name
		}
		for _, ip := range peer.TailscaleIPs {
			aliases[ip.String()] = name
		}
	}
	return peerSnapshot{peers: peers, aliases: aliases}
}

// peerStatusTimeout bounds a single tailnet peer-status RPC so a stalled
// tailscaled call cannot stall /api/hosts, /api/threads, or shell.subscribe.
const peerStatusTimeout = 2 * time.Second

func (s *Server) tailnetPeers(ctx context.Context) peerSnapshot {
	if s.status == nil || ctx.Err() != nil {
		return peerSnapshot{}
	}
	ttl := s.opts.PeerStatusCacheTTL
	nowFn := s.peerCacheNow
	if nowFn == nil {
		nowFn = time.Now
	}
	if ttl <= 0 {
		rpcCtx, cancel := context.WithTimeout(ctx, peerStatusTimeout)
		defer cancel()
		st, err := s.status.Status(rpcCtx)
		if err != nil || st == nil {
			return peerSnapshot{}
		}
		return buildPeerSnapshot(st)
	}

	s.peerCacheMu.Lock()
	if s.peerCacheValid && nowFn().Sub(s.peerCacheAt) < ttl {
		snap := s.peerCache
		s.peerCacheMu.Unlock()
		return snap
	}
	if waitCh := s.peerRefreshCh; waitCh != nil {
		s.peerCacheMu.Unlock()
		select {
		case <-waitCh:
		case <-ctx.Done():
			return peerSnapshot{}
		}
		s.peerCacheMu.Lock()
		defer s.peerCacheMu.Unlock()
		if s.peerCacheValid && nowFn().Sub(s.peerCacheAt) < ttl {
			return s.peerCache
		}
		return peerSnapshot{}
	}
	done := make(chan struct{})
	s.peerRefreshCh = done
	s.peerCacheMu.Unlock()

	// Run Status outside peerCacheMu and any policy lock; decouple from a
	// single caller's cancellation while bounding with peerStatusTimeout so
	// one cancelled tab cannot abort a coalesced refresh for other waiters.
	rpcCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), peerStatusTimeout)
	st, err := s.status.Status(rpcCtx)
	cancel()

	var snap peerSnapshot
	ok := err == nil && st != nil
	if ok {
		snap = buildPeerSnapshot(st)
	}
	s.peerCacheMu.Lock()
	if ok {
		s.peerCache = snap
		s.peerCacheAt = nowFn()
		s.peerCacheValid = true
	} else {
		s.peerCacheValid = false
	}
	s.peerRefreshCh = nil
	close(done)
	s.peerCacheMu.Unlock()
	return snap
}

// hostsForScope derives the host list for sc from tailnet peers merged with
// static hosts, applying every scope, allowlist, and SSH user rule fresh.
func (s *Server) hostsForScope(ctx context.Context, sc scope) []Host {
	return s.hostsFromSnapshot(s.tailnetPeers(ctx), sc)
}

// hostsFromSnapshot applies static hosts, allowlist, member scope, SSH user
// resolution, and sorting to an already-fetched peer snapshot without making
// any RPC. Safe to call under policy locks.
func (s *Server) hostsFromSnapshot(snap peerSnapshot, sc scope) []Host {
	byName := make(map[string]Host, len(snap.peers)+len(s.opts.StaticHosts))
	for _, p := range snap.peers {
		byName[p.Name] = p
	}

	for _, h := range s.opts.StaticHosts {
		h = strings.TrimSuffix(h, ".")
		if h == "" {
			continue
		}
		// Already known as a peer under some other spelling: keep the richer
		// entry rather than adding a duplicate with unknown state.
		if _, ok := snap.aliases[strings.ToLower(h)]; ok {
			continue
		}

		name := shortName(h, h)
		if name == "" {
			continue
		}
		if _, exists := byName[name]; !exists {
			byName[name] = Host{Name: name, FQDN: h, Online: false, Known: false}
		}
	}

	hosts := make([]Host, 0, len(byName))
	for _, h := range byName {
		// Never offer a host the API would refuse; an entry the user cannot
		// connect to is worse than one that is simply absent.
		if s.opts.HostAllowed != nil && !s.opts.HostAllowed(h.Name) && !s.opts.HostAllowed(h.FQDN) {
			continue
		}
		// A member is shown their own machines and nothing else: not even the
		// names of the others.
		if sc.member {
			canon, ok := s.machine(sc, h.Name)
			if !ok {
				continue
			}
			h.Name = canon
		}
		// Resolved here rather than where the entry was built, so a peer and a
		// statically configured host get the account by the same rule whichever
		// spelling it was configured under.
		h.User = s.sshUserFor(h.Name)
		if h.User == "" || (s.opts.SSHUserAllowed != nil && !s.opts.SSHUserAllowed(h.User)) {
			h.User = s.opts.DefaultSSHUser
		}
		hosts = append(hosts, h)
	}
	// Selectable hosts first, then name order. A host of unknown state sorts
	// with the selectable ones because it can still be tried.
	selectable := func(h Host) bool { return h.Online || !h.Known }
	sort.Slice(hosts, func(i, j int) bool {
		if selectable(hosts[i]) != selectable(hosts[j]) {
			return selectable(hosts[i])
		}
		return hosts[i].Name < hosts[j].Name
	})
	return hosts
}

// listHosts derives the picker from live tailnet peers, merged with any
// statically configured hosts.
func (s *Server) listHosts(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.hostsForScope(r.Context(), sc))
}

// shortName reduces an FQDN to its first label, falling back to the hostname.
//
// An IP address is returned whole: splitting 100.64.0.10 at the first dot
// would name the host "100".
func shortName(fqdn, fallback string) string {
	if fqdn == "" {
		return fallback
	}
	if _, err := netip.ParseAddr(fqdn); err == nil {
		return fqdn
	}
	if i := strings.Index(fqdn, "."); i > 0 {
		return fqdn[:i]
	}
	return fqdn
}

// listResumable reports remote workspaces still running that no tab is showing.
//
// Work outlives papaya on purpose, but until this existed nothing pointed at
// it: getting back in meant recreating a tab with exactly the original name,
// which the user had to remember — including the "-2" a second unnamed tab was
// silently given.
func (s *Server) listResumable(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return
	}
	user := sc.user

	hosts := s.knownHosts()
	if sc.member {
		hosts = sc.machines
	}
	targets := make([]hub.Target, 0, len(hosts))
	for _, h := range hosts {
		// The allow list is the authority on where a session may go, so there is
		// no point offering to resume somewhere a session could not be created.
		if s.opts.HostAllowed != nil && !s.opts.HostAllowed(h) {
			continue
		}
		// Each host is scanned as its own account. Skipping a disallowed one
		// rather than abandoning the whole scan keeps one bad entry from hiding
		// every other host's work.
		u := s.sshUserFor(h)
		if u == "" || (s.opts.SSHUserAllowed != nil && !s.opts.SSHUserAllowed(u)) {
			continue
		}
		targets = append(targets, hub.Target{Host: h, User: u})
	}

	writeJSON(w, http.StatusOK, s.hub.Resumable(r.Context(), user, targets))
}

// knownHosts is every machine papaya is set up to reach: the configured hosts
// plus those added in the setup screen, read fresh, so a machine connected
// after papaya started is scanned for running work without a restart.
func (s *Server) knownHosts() []string {
	seen := map[string]bool{}
	var out []string
	add := func(h string) {
		k := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), "."))
		if k == "" || seen[k] {
			return
		}
		seen[k] = true
		out = append(out, h)
	}
	for _, h := range s.opts.StaticHosts {
		add(h)
	}
	if s.setup != nil && s.setup.d.Store != nil {
		for _, h := range s.setup.d.Store.Hosts() {
			add(h)
		}
	}
	return out
}

type resumeRequest struct {
	Host      string `json:"host"`
	User      string `json:"user"`
	Name      string `json:"name"`
	Workspace string `json:"workspace"`
	Cols      int    `json:"cols"`
	Rows      int    `json:"rows"`
}

// resumeSession opens a tab attached to an existing remote workspace.
func (s *Server) resumeSession(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return
	}
	user := sc.user

	var req resumeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	req.Host = strings.TrimSpace(req.Host)
	req.Workspace = strings.TrimSpace(req.Workspace)
	if req.Host == "" || req.Workspace == "" {
		writeError(w, http.StatusBadRequest, "host and workspace are required")
		return
	}
	if host, acct, msg, ok := s.memberTarget(sc, req.Host, strings.TrimSpace(req.User)); !ok {
		writeError(w, http.StatusForbidden, msg)
		return
	} else if sc.member {
		req.Host, req.User = host, acct
	}
	if req.User = strings.TrimSpace(req.User); req.User == "" {
		req.User = s.sshUserFor(req.Host)
	}
	if req.User == "" {
		writeError(w, http.StatusBadRequest, noAccountMessage(req.Host))
		return
	}

	// The same gates as creating a session. Resuming names a host and an account
	// just as directly, and the workspace name reaches a remote shell, so none
	// of it is trusted for having come from a list this server produced.
	if s.opts.HostAllowed != nil && !s.opts.HostAllowed(req.Host) {
		log.Printf("denied: %s tried to resume on host %q, which is not in the allow list", user, req.Host)
		writeError(w, http.StatusForbidden, "that host is not permitted")
		return
	}
	if s.opts.SSHUserAllowed != nil && !s.opts.SSHUserAllowed(req.User) {
		log.Printf("denied: %s tried to resume as remote user %q on %s", user, req.User, req.Host)
		writeError(w, http.StatusForbidden, "that remote user is not permitted")
		return
	}

	sess, err := s.hub.Resume(user, req.Host, req.User, req.Name, req.Workspace, req.Cols, req.Rows)
	switch {
	case errors.Is(err, hub.ErrTooManySessions):
		writeError(w, http.StatusTooManyRequests, "session limit reached")
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, sess.View())
}

// findTab resolves a tab the way a person names it: its label as shown in the
// tab bar, compared without case, or its tmux workspace. A unique prefix is
// accepted too. Ambiguity is refused rather than guessed — a message delivered
// to the wrong agent is worse than one not delivered.
func findTab(sessions []*hub.Session, name string) (*hub.Session, error) {
	want := strings.ToLower(strings.TrimSpace(name))
	want = strings.TrimPrefix(want, "papaya-")
	if want == "" {
		return nil, errors.New("name a tab")
	}
	var prefix []*hub.Session
	for _, sess := range sessions {
		v := sess.View()
		label := strings.ToLower(v.Name)
		ws := strings.TrimPrefix(strings.ToLower(v.Workspace), "papaya-")
		if label == want || (ws != "" && ws == want) {
			return sess, nil
		}
		if strings.HasPrefix(label, want) || (ws != "" && strings.HasPrefix(ws, want)) {
			prefix = append(prefix, sess)
		}
	}
	switch len(prefix) {
	case 1:
		return prefix[0], nil
	case 0:
		return nil, errors.New("no open tab is called " + name)
	default:
		names := make([]string, 0, len(prefix))
		for _, p := range prefix {
			names = append(names, p.View().Name)
		}
		return nil, errors.New(name + " could mean " + strings.Join(names, ", ") + "; use the full name")
	}
}

// sayMe tells a program which tab it is running in: given its tmux session
// name (?workspace=), the tab's current name, as plain text. So papaya-say
// signs with the name shown in the tab bar even after the tab was renamed
// (or was picked up from another terminal app under that app's tmux name).
func (s *Server) sayMe(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return
	}
	ws := strings.TrimSpace(r.URL.Query().Get("workspace"))
	for _, sess := range s.sessionsFor(sc) {
		v := sess.View()
		if ws != "" && strings.EqualFold(v.Workspace, ws) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			io.WriteString(w, v.Name)
			return
		}
	}
	writeError(w, http.StatusNotFound, "no open tab uses that tmux session")
}

// sayTabs lists the open tabs as plain text, one per line, so a shell script
// on a machine without a JSON parser can read it.
func (s *Server) sayTabs(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return
	}
	var b strings.Builder
	for _, sess := range s.sessionsFor(sc) {
		v := sess.View()
		fmt.Fprintf(&b, "%-20s %-10s %s@%s  %s\n", v.Name, v.State, v.User, v.Host, v.Workspace)
	}
	// Chats are agents too (agent-to-agent messaging): listed after the tabs.
	b.WriteString(s.sayChats(r.Context(), sc))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte(b.String()))
}

type sayRequest struct {
	To   string `json:"to"`
	Text string `json:"text"`
	// Enter submits the message. It defaults to true: the point of saying
	// something to an agent is for it to read it.
	Enter *bool `json:"enter"`
	// Force pastes even over text somebody typed into the target's input box.
	Force bool `json:"force"`
}

// say types a message into another tab's workspace. Agents use it to talk to
// each other through papaya, by tab name, from any machine on the tailnet.
func (s *Server) say(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return
	}
	user := sc.user
	var req sayRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, sshx.MaxSayBytes+1024)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json or message too long")
		return
	}
	to := strings.TrimSpace(req.To)
	if strings.HasPrefix(strings.ToLower(to), "tab:") {
		to = strings.TrimSpace(to[4:])
	}
	sess, err := findTab(s.sessionsFor(sc), to)
	if err != nil || strings.HasPrefix(strings.ToLower(req.To), "chat:") {
		// Not a tab: a chat of that name (agent-to-agent messaging).
		if d, cerr := s.sayToChat(r.Context(), sc, req.To, req.Text); cerr == nil {
			s.events.publish(user, map[string]any{"type": "say", "from": sayFrom(req.Text), "to": d.To})
			writeJSON(w, http.StatusOK, d)
			return
		} else if err == nil || !strings.HasPrefix(cerr.Error(), "no chat or tab is called") {
			writeError(w, http.StatusNotFound, cerr.Error())
			return
		}
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	enter := req.Enter == nil || *req.Enter
	if err := sess.Say(r.Context(), req.Text, enter, req.Force); err != nil {
		if errors.Is(err, hub.ErrNoWorkspace) || errors.Is(err, hub.ErrDraftPending) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		log.Printf("say %s: %v", sess.ID, err)
		writeError(w, http.StatusBadGateway, "could not reach that tab's host")
		return
	}
	// Scenes draw messages passing between tabs. Names only, never the text.
	s.events.publish(user, map[string]any{"type": "say", "from": sayFrom(req.Text), "to": sess.Name()})
	w.WriteHeader(http.StatusNoContent)
}

// agentStatus is papaya-status: the program in a tab saying what it is doing,
// so the tab can show it exactly (Claude Code hooks call it on submit, stop and
// notification). The tab is found by name, as for papaya-say.
func (s *Server) agentStatus(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return
	}
	user := sc.user
	var req struct {
		Tab   string `json:"tab"`
		State string `json:"state"`
		Msg   string `json:"msg"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if !hub.AgentStates[req.State] {
		writeError(w, http.StatusBadRequest, "state is working, done, needs-you or idle")
		return
	}
	sess, err := findTab(s.sessionsFor(sc), req.Tab)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	sess.SetAgentStatus(req.State, cleanLabel(req.Msg, 200))
	if req.State == "done" || req.State == "needs-you" {
		s.events.publish(user, map[string]any{"type": "agent", "tab": sess.Name(), "state": req.State})
	}
	w.WriteHeader(http.StatusNoContent)
}

// sayFrom reads the sender from a message signed "<name> here: ...".
func sayFrom(text string) string {
	head, _, found := strings.Cut(text, " here:")
	if !found || len(head) > 40 || strings.ContainsAny(head, "\n\r") {
		return ""
	}
	return cleanLabel(head, 40)
}

// screen returns the last lines of a tab's workspace as plain text.
func (s *Server) screen(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return
	}
	lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	to := r.URL.Query().Get("to")
	sess, err := findTab(s.sessionsFor(sc), strings.TrimPrefix(to, "tab:"))
	if err != nil || strings.HasPrefix(to, "chat:") {
		out, cerr := s.screenChat(r.Context(), sc, to, lines)
		if cerr != nil {
			if err == nil {
				err = cerr
			}
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write([]byte(out))
		return
	}
	out, err := sess.Screen(r.Context(), lines)
	if err != nil {
		if errors.Is(err, hub.ErrNoWorkspace) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		log.Printf("screen %s: %v", sess.ID, err)
		writeError(w, http.StatusBadGateway, "could not reach that tab's host")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte(out))
}

// noAccountMessage explains a request that names no remote account for a host
// that has none configured. There is deliberately no built-in default.
func noAccountMessage(host string) string {
	return "no account chosen for " + host + " yet: open Settings (the gear) and add it, " +
		"or set PAPAYA_SSH_USER"
}

// dialHost is the name a terminal is opened with for host (setup.DialName).
func (s *Server) dialHost(host string) string {
	if st := s.store(); st != nil {
		return st.DialName(host)
	}
	return host
}
