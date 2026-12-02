package tsnode

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/net/tsaddr"
)

// HostIdentity is what answers at the address Papaya actually connects to
// for a host (docs/chat/12-review-resolutions.md T1).
type HostIdentity struct {
	// Tailnet is true when the dialled address is a tailnet address; NodeID
	// is then that node's stable id, from the tailnet's own answer for the
	// address. False means a plain host reached some other way (a subnet
	// route), which is never the node a request comes from.
	Tailnet bool
	NodeID  string
	// Address is the address the connection reached.
	Address string
	// HostKey is the SHA-256 fingerprint of the SSH host key the endpoint
	// presented; always set for a plain host.
	HostKey string
}

// handshakeTimeout bounds the SSH handshake that reads the host key.
const handshakeTimeout = 5 * time.Second

// IdentifyHost dials host the way Papaya's SSH sessions do (port 22 through
// the tailnet), takes the address the connection actually reached and the
// host key the endpoint presents, and asks the tailnet who holds the
// address. No name is matched against a peer list: the answer is about the
// endpoint Papaya would talk to.
func (n *Node) IdentifyHost(ctx context.Context, host string) (HostIdentity, error) {
	conn, err := n.srv.Dial(ctx, "tcp", net.JoinHostPort(host, "22"))
	if err != nil {
		return HostIdentity{}, fmt.Errorf("dial %s: %w", host, err)
	}
	defer conn.Close()
	addr := conn.RemoteAddr().String()
	key := hostKeyOf(conn, addr)
	return identifyAddr(ctx, n.lc, addr, key)
}

// IdentifyEndpoint is the identity of the endpoint of a connection that is
// already established: remoteAddr is the address it actually reached, and
// hostKey the SHA-256 fingerprint of the host key the server presented on
// it. For a tailnet address the node id is the tailnet's own answer (WhoIs)
// for that address. It is the check Papaya runs on every connection used for
// chat work, before any work is sent (internal/sshx ConnVerifier).
func (n *Node) IdentifyEndpoint(ctx context.Context, remoteAddr, hostKey string) (HostIdentity, error) {
	return identifyAddr(ctx, n.lc, remoteAddr, hostKey)
}

// errGotKey ends the identification handshake once the host key is known:
// Papaya does not log in, it only reads the key.
var errGotKey = errors.New("host key read")

// hostKeyOf runs an SSH handshake on conn far enough to read the server's
// host key, and returns its fingerprint ("" when none was presented).
func hostKeyOf(conn net.Conn, addr string) string {
	var fp string
	conn.SetDeadline(time.Now().Add(handshakeTimeout))
	cfg := &ssh.ClientConfig{
		User: "papaya-identify",
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			fp = ssh.FingerprintSHA256(key)
			return errGotKey
		},
		Timeout: handshakeTimeout,
	}
	if c, _, _, err := ssh.NewClientConn(conn, addr, cfg); err == nil {
		c.Close()
	}
	return fp
}

// identifyAddr is the identity of the endpoint at a dialled address that
// presented host key key.
func identifyAddr(ctx context.Context, w WhoIser, addr, key string) (HostIdentity, error) {
	ap, err := netip.ParseAddrPort(addr)
	if err != nil {
		return HostIdentity{}, fmt.Errorf("the connection reached an unreadable address %q", addr)
	}
	if !tsaddr.IsTailscaleIP(ap.Addr().Unmap()) {
		// Outside the tailnet only the endpoint itself can be pinned.
		if key == "" {
			return HostIdentity{}, fmt.Errorf("%s presented no SSH host key", ap.Addr())
		}
		return HostIdentity{Address: ap.String(), HostKey: key}, nil
	}
	who, err := w.WhoIs(ctx, ap.String())
	if err != nil {
		return HostIdentity{}, fmt.Errorf("the tailnet does not know %s: %w", ap.Addr(), err)
	}
	if who == nil || who.Node == nil || who.Node.StableID == "" {
		return HostIdentity{}, fmt.Errorf("the tailnet named no node for %s", ap.Addr())
	}
	return HostIdentity{Tailnet: true, NodeID: string(who.Node.StableID), Address: ap.String(), HostKey: key}, nil
}
