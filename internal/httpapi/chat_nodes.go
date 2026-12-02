package httpapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/tsnode"
)

// Which nodes are workers (docs/chat/12-review-resolutions.md T1).
//
// A node that Papaya runs work on can never approve, whatever is enrolled.
// The machines Papaya runs work on are configured by name (the setup screen,
// PAPAYA_HOSTS, a terminal tab's host, a chat thread's machine), and a name
// proves nothing: it can collide, be aliased, or be missing from a peer
// listing. So each configured machine carries a verified identity
// (setup.MachineID): what the tailnet itself answers for the address Papaya
// actually connects to when it dials that name (a WhoIs of the dialled
// address), which is either a stable node id or "not a tailnet node" (a plain
// SSH host, which can never be the node a request comes from). "Not a tailnet
// node" is never concluded from a successful dial or a status answer alone:
// it needs the endpoint's own identity, the address reached and its SSH host
// key. The calling node's id comes from the WhoIs of the request's own
// connection.
//
// A machine verified before that later answers differently (another node,
// another address, another host key) is quarantined again (Changed), as a
// policy change, until an admin accepts the new identity
// (POST /api/chat/machines/verify {"accept": [...]}).
//
// The rule, chosen strict and simple: while ANY configured machine has no
// verified identity (it is quarantined), no device may approve; otherwise a
// device is a worker exactly when its node id is the verified node id of a
// configured machine. A quarantined machine also cannot have a thread
// created on it. Identities are verified when a machine is first needed
// (inline, at most once per verifyRetry while it fails), again on every
// verifyEvery tick and whenever the machine list is saved, and on demand
// (POST /api/chat/machines/verify). They persist in the settings file.

const (
	// defaultVerifyEvery is how often every machine identity is checked
	// again: a machine re-registered under the same name shows up as a new
	// node id.
	defaultVerifyEvery = 10 * time.Minute
	// verifyTimeout bounds one identification (a dial and a WhoIs).
	verifyTimeout = 5 * time.Second
	// verifyRetry is how long a machine that could not be identified waits
	// before a check tries again, so an offline machine does not make every
	// request dial it.
	verifyRetry = 30 * time.Second
)

// HostIdentifier finds what the tailnet says answers at the address Papaya
// dials for a host. *tsnode.Node is one (a dial and a WhoIs of the dialled
// address); tests pass a fake.
type HostIdentifier interface {
	IdentifyHost(ctx context.Context, host string) (tsnode.HostIdentity, error)
}

// errNoIdentifier: the chat has no way to identify machines.
var errNoIdentifier = errors.New("no way to identify machines (no tailnet node)")

// identityCache holds what is not kept in the settings: the identities of a
// Server with no settings file, and when each failed host may be tried
// again.
type identityCache struct {
	mu    sync.Mutex
	src   HostIdentifier
	mem   map[string]setup.MachineID
	retry map[string]time.Time
}

func (c *Chat) identifier() HostIdentifier {
	c.ids.mu.Lock()
	defer c.ids.mu.Unlock()
	return c.ids.src
}

// recordedID is the identity recorded for h (normalised), if any.
func (s *Server) recordedID(h string) (setup.MachineID, bool) {
	if st := s.store(); st != nil {
		for _, m := range st.MachineIDs() {
			if m.Host == h {
				return m, true
			}
		}
		return setup.MachineID{}, false
	}
	c := s.chat
	c.ids.mu.Lock()
	defer c.ids.mu.Unlock()
	m, ok := c.ids.mem[h]
	return m, ok
}

func (s *Server) saveID(m setup.MachineID) error {
	if st := s.store(); st != nil {
		return st.SetMachineID(m)
	}
	c := s.chat
	c.ids.mu.Lock()
	defer c.ids.mu.Unlock()
	if old, ok := c.ids.mem[m.Host]; ok && old.NodeID == m.NodeID && old.NotTailnet == m.NotTailnet {
		m.FirstAt = old.FirstAt
	}
	c.ids.mem[m.Host] = m
	return nil
}

// identityOf returns the verified identity of host, identifying it now when
// none is recorded. ok is false while it is quarantined: never identified,
// or found answering differently from what was recorded.
func (s *Server) identityOf(ctx context.Context, host string) (setup.MachineID, bool) {
	h := normHost(host)
	if h == "" {
		return setup.MachineID{}, false
	}
	if m, ok := s.recordedID(h); ok {
		return m, !m.Changed
	}
	return s.verifyHost(ctx, h, verifyNew)
}

// How verifyHost treats a host that already has a record.
type verifyMode int

const (
	// verifyNew identifies only a host with no record, at most once per
	// verifyRetry while it fails. It never changes a record, so it can run
	// anywhere (under the gate too).
	verifyNew verifyMode = iota
	// verifyAgain identifies every host again: a record still answered the
	// same way is refreshed; one answered differently is marked Changed
	// (quarantined) as a policy change. Never under the gate.
	verifyAgain
)

// identify asks the identifier about h.
func (s *Server) identify(ctx context.Context, h string) (setup.MachineID, error) {
	src := s.chat.identifier()
	if src == nil {
		return setup.MachineID{}, errNoIdentifier
	}
	ictx, cancel := context.WithTimeout(ctx, verifyTimeout)
	got, err := src.IdentifyHost(ictx, h)
	cancel()
	switch {
	case err != nil:
		return setup.MachineID{}, err
	case got.Tailnet && !setup.ValidNodeID(got.NodeID):
		return setup.MachineID{}, fmt.Errorf("the tailnet named no node for it")
	case !got.Tailnet && (got.NodeID != "" || got.Address == "" || got.HostKey == ""):
		// A successful dial alone never makes a machine "outside the
		// tailnet": that needs its endpoint's own identity.
		return setup.MachineID{}, fmt.Errorf("not a tailnet node, and its SSH endpoint could not be identified")
	}
	now := s.chat.now().UnixMilli()
	return setup.MachineID{Host: h, NodeID: got.NodeID, NotTailnet: !got.Tailnet, Address: got.Address, HostKey: got.HostKey,
		VerifiedAt: now, FirstAt: now}, nil
}

// verifyHost identifies h and records the answer as mode says. A failure
// leaves what was recorded before (an offline machine keeps the identity it
// last proved) and delays the next inline attempt by verifyRetry.
func (s *Server) verifyHost(ctx context.Context, h string, mode verifyMode) (setup.MachineID, bool) {
	c := s.chat
	now := c.now()
	old, had := s.recordedID(h)
	if mode == verifyNew {
		if had {
			return old, !old.Changed
		}
		c.ids.mu.Lock()
		t, waiting := c.ids.retry[h]
		c.ids.mu.Unlock()
		if waiting && now.Before(t) {
			return setup.MachineID{}, false
		}
	}
	m, err := s.identify(ctx, h)
	if err != nil {
		c.ids.mu.Lock()
		c.ids.retry[h] = now.Add(verifyRetry)
		c.ids.mu.Unlock()
		log.Printf("chat: machine %s is not verified: %v", h, err)
		return old, had && !old.Changed
	}
	c.ids.mu.Lock()
	delete(c.ids.retry, h)
	c.ids.mu.Unlock()
	switch {
	case had && mode == verifyAgain && old.Changed:
		// Still quarantined: only an admin can accept a changed machine.
		return old, false
	case had && mode == verifyAgain && !old.SameEndpoint(m):
		log.Printf("chat: machine %s answers differently from when it was verified; it is quarantined until an admin accepts it", h)
		old.Changed = true
		quarantine := func(int64) error { return s.saveID(old) }
		if err := c.policyChange(ctx, quarantine); err != nil {
			// Quarantine is the safe direction: it is recorded even when the
			// version could not be raised, and open sockets re-check.
			c.gen.Add(1)
			if err := quarantine(0); err != nil {
				log.Printf("chat: record the quarantine of %s: %v", h, err)
			}
		}
		return old, false
	case had && mode == verifyAgain:
		m.FirstAt = old.FirstAt
	}
	if err := s.saveID(m); err != nil {
		log.Printf("chat: record the identity of %s: %v", h, err)
		return old, had && !old.Changed
	}
	m, _ = s.recordedID(h)
	return m, true
}

// MachineStatus is one configured machine and its identity, as
// POST /api/chat/machines/verify answers.
type MachineStatus struct {
	Host       string `json:"host"`
	Verified   bool   `json:"verified"`
	Changed    bool   `json:"changed,omitempty"`
	NodeID     string `json:"nodeId,omitempty"`
	NotTailnet bool   `json:"notTailnet,omitempty"`
}

// VerifyMachines identifies every configured machine again, now, and
// reports each one's identity. A machine that cannot be identified keeps the
// identity it last proved, or stays quarantined; one that answers
// differently is quarantined (a policy change).
func (s *Server) VerifyMachines(ctx context.Context) []MachineStatus {
	hosts, _ := s.sessionMachines()
	out := make([]MachineStatus, 0, len(hosts))
	for _, h := range uniq(hosts) {
		m, ok := s.verifyHost(ctx, h, verifyAgain)
		out = append(out, MachineStatus{Host: h, Verified: ok, Changed: m.Changed, NodeID: m.NodeID, NotTailnet: m.NotTailnet})
	}
	return out
}

// workerNode reports whether the calling node must be treated as a worker:
// its node id is unknown, it is the verified node of a machine Papaya runs
// work on, or some configured machine is not verified (fail closed: the
// quarantined machine might be this node).
func (s *Server) workerNode(ctx context.Context, f connFacts) bool {
	return s.workerNodeExcept(ctx, f, false)
}

// workerNodeExcept is workerNode; with throughQuarantine, a machine that is
// quarantined for answering differently (Changed) does not make every node a
// worker, but the node it was verified as still is one. Only the acceptance
// of a changed identity uses it: otherwise nobody could ever accept one.
func (s *Server) workerNodeExcept(ctx context.Context, f connFacts, throughQuarantine bool) bool {
	if f.node == "" {
		return true
	}
	hosts, complete := s.sessionMachines()
	if !complete {
		return true
	}
	worker := false
	for _, h := range uniq(hosts) {
		m, ok := s.identityOf(ctx, h)
		if !ok && !(throughQuarantine && m.Changed) {
			return true
		}
		if m.NodeID == f.node {
			worker = true
		}
	}
	return worker
}

// sessionMachines lists, by their most precise name, the machines Papaya runs
// work on: those chosen in setup, PAPAYA_HOSTS, the hosts of open terminal
// tabs and the machines of chat threads. It is read fresh on every check.
// complete is false when the list could not be read in full.
func (s *Server) sessionMachines() (hosts []string, complete bool) {
	var out []string
	if st := s.store(); st != nil {
		for _, m := range st.Get().Machines {
			out = append(out, preciseName(m.Name, m.FQDN))
		}
	}
	for _, h := range s.opts.StaticHosts {
		out = append(out, s.preciseHost(h))
	}
	for _, t := range s.terminals() {
		out = append(out, s.preciseHost(t.Host))
	}
	threadHosts, ok := s.chat.threadHosts(s.chat.ctx)
	for _, h := range threadHosts {
		out = append(out, s.preciseHost(h))
	}
	return out, ok
}

func uniq(xs []string) []string {
	seen := map[string]bool{}
	out := xs[:0:0]
	for _, x := range xs {
		if x != "" && !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// preciseName is a setup machine's full tailnet name when it has one: its
// short name alone could match a machine of the same name on another tailnet.
func preciseName(name, fqdn string) string {
	if f := normHost(fqdn); f != "" {
		return f
	}
	return normHost(name)
}

// preciseHost replaces a host that names a setup machine (by its name or its
// full name) with that machine's most precise name.
func (s *Server) preciseHost(h string) string {
	h = normHost(h)
	if st := s.store(); st != nil && h != "" {
		for _, m := range st.Get().Machines {
			if h == normHost(m.Name) || h == normHost(m.FQDN) {
				return preciseName(m.Name, m.FQDN)
			}
		}
	}
	return h
}

// canonMachine is a setup machine's own name, however it was typed;
// otherwise the host, normalised. It is the canonical target of a machine
// that is not a tailnet node.
func (s *Server) canonMachine(h string) string {
	n := normHost(h)
	if st := s.store(); st != nil && n != "" {
		for _, m := range st.Get().Machines {
			if n == normHost(m.Name) || n == normHost(m.FQDN) {
				return m.Name
			}
		}
	}
	return n
}

// errQuarantined is the refusal of work on a machine whose identity is not
// verified.
type errQuarantined struct{ host string }

func (e errQuarantined) Error() string {
	return fmt.Sprintf("%s is not verified yet: Papaya could not confirm which tailnet machine it is; make sure it is online and try again", e.host)
}

// canonicalTarget is the one value that names host's machine everywhere
// (12 T3): in its account claim, in the account's resolution and as the
// thread's execution target. It comes from the verified identity, never from
// the spelling typed, so every alias of one tailnet node (its short name,
// full name, address) is one target: the setup machine with that node id
// when there is one (by name order), else the host first recorded for that
// node. A host that is not a tailnet node is its setup name or itself. A
// quarantined host is refused; so is a tailnet host while some setup machine
// is quarantined, since it might be that machine under another name.
func (s *Server) canonicalTarget(ctx context.Context, host string) (string, setup.MachineID, error) {
	m, ok := s.identityOf(ctx, s.preciseHost(host))
	if !ok {
		return "", m, errQuarantined{normHost(host)}
	}
	if m.NotTailnet {
		return s.canonMachine(host), m, nil
	}
	if st := s.store(); st != nil {
		machines := st.Get().Machines
		slices.SortFunc(machines, func(a, b setup.Machine) int { return cmp.Compare(a.Name, b.Name) })
		for _, sm := range machines {
			id, ok := s.identityOf(ctx, preciseName(sm.Name, sm.FQDN))
			if !ok {
				return "", m, errQuarantined{sm.Name}
			}
			if id.NodeID == m.NodeID {
				return sm.Name, m, nil
			}
		}
	}
	return s.firstHostOf(m), m, nil
}

// claimKey is the machine part of an account claim: the verified identity
// itself, so no spelling of the machine can take a second claim.
func claimKey(m setup.MachineID) string {
	if m.NotTailnet {
		return "ssh:" + m.HostKey + "@" + m.Address
	}
	return "node:" + m.NodeID
}

// firstHostOf is the host first recorded for m's node: a stable choice, since
// records are kept and their FirstAt never moves while the node is the same.
func (s *Server) firstHostOf(m setup.MachineID) string {
	var all []setup.MachineID
	if st := s.store(); st != nil {
		all = st.MachineIDs()
	} else {
		c := s.chat
		c.ids.mu.Lock()
		for _, r := range c.ids.mem {
			all = append(all, r)
		}
		c.ids.mu.Unlock()
	}
	best := m
	for _, r := range all {
		if r.NodeID != m.NodeID {
			continue
		}
		if r.FirstAt < best.FirstAt || (r.FirstAt == best.FirstAt && r.Host < best.Host) {
			best = r
		}
	}
	return best.Host
}

// recordedTarget is canonicalTarget from recorded identities only, with no
// identification: for hosts that are already in use (terminal tabs). ok is
// false when host has no recorded identity.
func (s *Server) recordedTarget(host string) (string, bool) {
	m, ok := s.recordedID(s.preciseHost(host))
	if !ok {
		return "", false
	}
	if m.NotTailnet {
		return s.canonMachine(host), true
	}
	if st := s.store(); st != nil {
		machines := st.Get().Machines
		slices.SortFunc(machines, func(a, b setup.Machine) int { return cmp.Compare(a.Name, b.Name) })
		for _, sm := range machines {
			if id, ok := s.recordedID(preciseName(sm.Name, sm.FQDN)); ok && id.NodeID == m.NodeID {
				return sm.Name, true
			}
		}
	}
	return s.firstHostOf(m), true
}

func normHost(h string) string { return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), ".")) }
