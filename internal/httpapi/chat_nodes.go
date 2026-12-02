package httpapi

import (
	"context"
	"errors"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"tailscale.com/ipn/ipnstate"
)

// Which nodes are workers (docs/chat/12-review-resolutions.md T1).
//
// A node that Papaya runs work on can never approve, whatever is enrolled.
// The machines Papaya runs work on are configured by name (the setup screen,
// PAPAYA_HOSTS, a terminal tab's host, a chat thread's machine), and names
// can collide (the same short name on two tailnets) or be aliased. So each
// configured machine is resolved to the stable node id the tailnet reports
// for it, and the calling node's id (from WhoIs) is compared with those ids.
// A configured machine that resolves to no node (a plain SSH host off the
// tailnet) cannot be the calling node, so it is simply not compared. When the
// tailnet's status cannot be read, nothing can be ruled out, and every node
// is treated as a worker until it can.

const (
	// defaultTailnetTTL is how long a tailnet status read is reused. Short,
	// so a machine that joins is seen soon; the list of configured machines
	// is read fresh on every check, so adding a machine takes effect at once.
	defaultTailnetTTL = 10 * time.Second
	// tailnetTimeout bounds one status read.
	tailnetTimeout = 5 * time.Second
)

// errNoTailnet: the chat was built without a tailnet status source.
var errNoTailnet = errors.New("no tailnet status source")

// tailnetCache is the tailnet status source and its last read, kept for
// TailnetTTL.
type tailnetCache struct {
	mu  sync.Mutex
	src Statuser
	st  *ipnstate.Status
	at  time.Time
}

// tailnetStatus returns the tailnet status, read at most once per TTL. A
// failed read is not cached: the next check asks again.
func (c *Chat) tailnetStatus(ctx context.Context) (*ipnstate.Status, error) {
	c.tailnet.mu.Lock()
	defer c.tailnet.mu.Unlock()
	now := c.now()
	if c.tailnet.st != nil && !now.Before(c.tailnet.at) && now.Sub(c.tailnet.at) < c.opts.TailnetTTL {
		return c.tailnet.st, nil
	}
	c.tailnet.st = nil
	if c.tailnet.src == nil {
		return nil, errNoTailnet
	}
	ctx, cancel := context.WithTimeout(ctx, tailnetTimeout)
	defer cancel()
	st, err := c.tailnet.src.Status(ctx)
	if err == nil && st == nil {
		err = errors.New("empty tailnet status")
	}
	if err != nil {
		return nil, err
	}
	c.tailnet.st, c.tailnet.at = st, now
	return st, nil
}

// workerNode reports whether the calling node must be treated as a worker:
// its node id is unknown, it is one of the machines Papaya runs work on, or
// the tailnet status needed to tell is unavailable (fail closed).
func (s *Server) workerNode(ctx context.Context, f connFacts) bool {
	if f.node == "" {
		return true
	}
	hosts, complete := s.sessionMachines()
	if !complete {
		return true
	}
	if len(hosts) == 0 {
		return false
	}
	st, err := s.chat.tailnetStatus(ctx)
	if err != nil {
		log.Printf("chat: tailnet status unavailable, so no node can be ruled out as a worker: %v", err)
		return true
	}
	return nodeIDsOf(st, hosts)[f.node]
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
	if s.hub != nil {
		for _, sess := range s.hub.ListOwners(func(string) bool { return true }) {
			out = append(out, s.preciseHost(sess.Host))
		}
	}
	threadHosts, ok := s.chat.threadHosts(s.chat.ctx)
	for _, h := range threadHosts {
		out = append(out, s.preciseHost(h))
	}
	return out, ok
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

// canonMachine is the canonical name of a machine for its account claim
// (12 T3): a setup machine's own name, however it was typed; otherwise the
// host, normalised.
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

// nodeIDsOf resolves hosts to the stable ids of the tailnet nodes they name.
// A full name matches only that node's full MagicDNS name; an address only a
// node with that tailnet address; a bare name the first label of a node's
// MagicDNS name or its hostname. A bare name two nodes answer to resolves to
// both, which errs towards worker.
func nodeIDsOf(st *ipnstate.Status, hosts []string) map[string]bool {
	nodes := make([]*ipnstate.PeerStatus, 0, len(st.Peer)+1)
	if st.Self != nil {
		nodes = append(nodes, st.Self)
	}
	for _, p := range st.Peer {
		if p != nil {
			nodes = append(nodes, p)
		}
	}
	out := map[string]bool{}
	for _, h := range hosts {
		h = normHost(h)
		if h == "" {
			continue
		}
		ip := net.ParseIP(h)
		for _, n := range nodes {
			if n.ID == "" {
				continue
			}
			if matchesNode(n, h, ip) {
				out[string(n.ID)] = true
			}
		}
	}
	return out
}

func matchesNode(n *ipnstate.PeerStatus, h string, ip net.IP) bool {
	if ip != nil {
		for _, a := range n.TailscaleIPs {
			if net.ParseIP(a.String()).Equal(ip) {
				return true
			}
		}
		return false
	}
	dns := normHost(n.DNSName)
	if strings.Contains(h, ".") {
		return dns != "" && dns == h
	}
	return (dns != "" && firstLabel(dns) == h) || normHost(n.HostName) == h
}

func normHost(h string) string { return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), ".")) }

func firstLabel(h string) string {
	if i := strings.Index(h, "."); i > 0 {
		return h[:i]
	}
	return h
}
