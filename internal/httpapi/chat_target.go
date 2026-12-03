package httpapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"slices"

	"golang.org/x/crypto/ssh"

	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/sshx"
	"github.com/martoast/papaya/internal/tsnode"
)

// Execution bound to the verified endpoint (docs/chat/12-review-resolutions.md
// T1 and T3; reviews/chat-core-b7-452bf5b.md finding 4).
//
// A thread's execution target is its machine's verified identity, as one
// immutable key (claimKey: "node:<id>" or "ssh:<host key>@<address>"), never
// a host name: a name can be re-pointed at another machine between the
// verification and the next dial. The address is resolved when the
// connection is made, from the recorded identities, and every connection
// used for chat work (resolving an account's identity, and running the
// agent) is checked against the identity ON THAT CONNECTION before anything
// is sent on it: for a tailnet target, the node the tailnet names for the
// address the connection actually reached (WhoIs); for a plain SSH target,
// the host key the server presented on it and the address. DialTarget is
// the one way to such a connection; it installs the check (an
// sshx.ConnVerifier) and hands out the connection only when it passed.
//
// A connection that answers as another node or key quarantines the target
// at once, as a policy transition (quarantine, with its fail-closed latch),
// before any work is dispatched, and the work is refused.

// TargetDialer opens SSH connections checked by a per-connection verifier.
// *sshx.Pool is one; the terminal side keeps using the pool's Acquire,
// unchanged.
type TargetDialer interface {
	AcquireVerified(ctx context.Context, host, user, id string, verify sshx.ConnVerifier) (*ssh.Client, func(), error)
}

// EndpointIdentifier identifies the endpoint of an established connection
// from the address it reached and the host key it presented. *tsnode.Node is
// one; a HostIdentifier that is also one is used for it.
type EndpointIdentifier interface {
	IdentifyEndpoint(ctx context.Context, remoteAddr, hostKey string) (tsnode.HostIdentity, error)
}

// TargetConn is a connection to a chat execution target that was checked
// against the target's verified identity on this very connection, before it
// was handed out. Account resolution and agent execution receive it, never a
// host name, so both provably use a checked connection. Close releases it.
type TargetConn struct {
	// Target is the verified identity key the connection was checked against.
	Target string
	// Host is the name that was dialled for it; User the account.
	Host, User string
	// Client is the SSH connection. Nil only from a test dialer.
	Client  *ssh.Client
	release func()
}

// Close releases the connection to its pool. Safe to call more than once.
func (t *TargetConn) Close() {
	if t != nil && t.release != nil {
		t.release()
		t.release = nil
	}
}

// errNoTargetDialer: the hub was built without a way to reach machines for
// chat work, so nothing can be resolved or run on one.
var errNoTargetDialer = errors.New("this version cannot reach machines for chat work yet")

// errEndpointMismatch is the verifier's refusal of a connection that reached
// a different node, address or host key than the verified one.
var errEndpointMismatch = errors.New("the endpoint answers as a different machine than the one verified")

// DialTarget returns a connection to target (a verified identity key) as
// user, checked on the connection itself against that identity. It is the
// function the runner wiring must use to reach a thread's machine, and the
// one account resolution uses. A connection whose endpoint answers as
// another machine is refused and the target quarantined before this
// returns; one whose endpoint could not be identified is refused.
//
// It may take the gate's write side (a quarantine): never call it with the
// gate held. Lock order: no code path requests the write side while holding
// the read side, directly or through a callback. A caller under the gate
// marks its context (runner.WithGateHeld; a thread creation's
// withReadSideHeld does too) and is refused here with
// runner.ErrAcquireUnderGate before anything is dialled, so a mismatch, and
// so a quarantine, can never be reached with the read side held: work fenced
// by the gate runs on a transport acquired and checked before the gate was
// taken (runner.Lease; reviews/chat-wire-d039b30.md, blocking 1).
func (c *Chat) DialTarget(ctx context.Context, target, user string) (*TargetConn, error) {
	s := c.srv.Load()
	if s == nil {
		return nil, errNoTargetDialer
	}
	return s.dialTarget(ctx, target, user)
}

func (s *Server) dialTarget(ctx context.Context, target, user string) (*TargetConn, error) {
	c := s.chat
	if runner.GateHeld(ctx) || readSideHeld(ctx) {
		return nil, runner.ErrAcquireUnderGate
	}
	if c.opts.Targets == nil {
		return nil, errNoTargetDialer
	}
	rec, err := s.targetRecord(target)
	if err != nil {
		return nil, err
	}
	client, release, err := c.opts.Targets.AcquireVerified(ctx, rec.Host, user, target, s.endpointVerifier(rec))
	var refused *sshx.EndpointRefusedError
	switch {
	case errors.As(err, &refused) && errors.Is(err, errEndpointMismatch):
		log.Printf("chat: %s reached a different machine than the one verified; it is quarantined and no work is sent", rec.Host)
		s.quarantine(context.WithoutCancel(ctx), rec.Host, rec)
		// A pass follows, which notes the quarantine on the threads of
		// that machine (refreshMachines); never from here, where a caller
		// may be the thread manager itself.
		c.kickVerifier()
		return nil, errQuarantined{rec.Host}
	case err != nil:
		return nil, fmt.Errorf("could not reach %s: %w", rec.Host, err)
	}
	return &TargetConn{Target: target, Host: rec.Host, User: user, Client: client, release: release}, nil
}

// targetRecord resolves a target key to the recorded identity to dial: one
// whose key is target, not quarantined, not latched, and confirmed in this
// process. Any alias of the
// key that is quarantined or latched refuses the target: one of its names
// answers differently now. The setup machine with that identity is preferred
// (by name order), else the host first recorded for it.
func (s *Server) targetRecord(target string) (setup.MachineID, error) {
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
	var cands []setup.MachineID
	unconfirmed := false
	for _, r := range all {
		if claimKey(r) != target {
			continue
		}
		if r.Changed || s.chat.isLatched(r.Host) {
			return setup.MachineID{}, errQuarantined{r.Host}
		}
		if !s.chat.verifiedRun(r.Host) {
			// Not confirmed in this process yet (a record loaded from disk):
			// not a name to dial for new work until the verifier checked it.
			unconfirmed = true
			continue
		}
		cands = append(cands, r)
	}
	if len(cands) == 0 {
		if unconfirmed {
			s.chat.kickVerifier()
		}
		return setup.MachineID{}, errQuarantined{target}
	}
	if st := s.store(); st != nil {
		machines := st.Get().Machines
		slices.SortFunc(machines, func(a, b setup.Machine) int { return cmp.Compare(a.Name, b.Name) })
		for _, sm := range machines {
			for _, r := range cands {
				if r.Host == preciseName(sm.Name, sm.FQDN) {
					return r, nil
				}
			}
		}
	}
	slices.SortFunc(cands, func(a, b setup.MachineID) int {
		return cmp.Or(cmp.Compare(a.FirstAt, b.FirstAt), cmp.Compare(a.Host, b.Host))
	})
	return cands[0], nil
}

// endpointVerifier is the check of one connection against rec: the
// endpoint the connection reached must be rec's node (tailnet), or rec's
// address and host key (plain SSH).
func (s *Server) endpointVerifier(rec setup.MachineID) sshx.ConnVerifier {
	return func(ctx context.Context, remote net.Addr, key ssh.PublicKey) error {
		src := s.chat.endpointIdentifier()
		if src == nil {
			return errNoIdentifier
		}
		got, err := src.IdentifyEndpoint(ctx, remote.String(), ssh.FingerprintSHA256(key))
		if err != nil {
			return fmt.Errorf("the endpoint could not be identified: %w", err)
		}
		if rec.NotTailnet {
			if got.Tailnet || got.HostKey != rec.HostKey || got.Address != rec.Address {
				return errEndpointMismatch
			}
			return nil
		}
		if !got.Tailnet || got.NodeID != rec.NodeID {
			return errEndpointMismatch
		}
		return nil
	}
}

// endpointIdentifier is the chat's machine identifier, when it can also
// identify the endpoint of an established connection.
func (c *Chat) endpointIdentifier() EndpointIdentifier {
	if e, ok := c.identifier().(EndpointIdentifier); ok {
		return e
	}
	return nil
}
