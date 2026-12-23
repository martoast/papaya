package sshx

import (
	"context"
	"errors"
	"log"
	"slices"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// errPoolClosed is returned when a dial completes into a pool that was torn
// down while it was in flight.
var errPoolClosed = errors.New("connection pool closed during dial")

const (
	keepaliveInterval = 20 * time.Second

	// maxPerConn is how many users share one connection before another is
	// dialed to the same host. A user is a chat's attach, a tab or a short
	// command, each a session on it, and sshd takes 10 sessions a connection
	// by default (MaxSessions) and refuses the next with "open failed": nine
	// chats working on one Mac left no room to start another (2026-12-22).
	// Three are left over for a user that briefly opens more than one.
	maxPerConn = 7

	// keepaliveTimeout bounds how long a keepalive may wait for its reply.
	//
	// ssh.Client.SendRequest takes no context and blocks until the peer answers.
	// On a black-holed connection - a paused host, a silently dropped route -
	// the peer never answers and never sends a reset, so an unbounded
	// SendRequest hangs forever and the connection is never detected as dead.
	// That is the exact failure keepalives exist to catch.
	//
	// 45s rather than 15s: this box reaches the tailnet over a USB Wi-Fi dongle
	// that drops for a few seconds and recovers several times a day, and the
	// TCP connection underneath survives that. At 15s one blip killed every
	// connection — and with it every tab — although nothing on the far side
	// had gone anywhere. OpenSSH's own default (ServerAliveCountMax 3) is as
	// patient.
	keepaliveTimeout = 45 * time.Second
)

// clientKey names one pooled connection. Verified is the identity a verified
// acquisition was checked against (AcquireVerified); "" for an ordinary one.
// The two never share a connection: a connection is checked when it is
// established, so one dialled without the check can never be handed to a
// caller that needs it.
type clientKey struct{ Host, User, Verified string }

type pooledClient struct {
	client   *ssh.Client
	refs     int
	keepStop chan struct{}

	// ready is closed once the dial that created this entry has finished, at
	// which point exactly one of client or err is set. The entry is published
	// before the dial starts, so callers that arrive mid-dial wait here instead
	// of opening a second connection to the same host.
	ready chan struct{}
	err   error
}

// DeathFunc is invoked when a pooled connection dies underneath its users.
//
// The dead client is passed because (host, user) does not identify a
// connection: a replacement may already have been dialed for the same pair,
// and its sessions are healthy. Only sessions actually using this client
// should be closed.
type DeathFunc func(host, user string, client *ssh.Client, err error)

type deathListener struct {
	id uint64
	fn DeathFunc
}

// Pool multiplexes tabs onto shared SSH connections.
//
// SSH multiplexes channels natively, so ten tabs across two hosts should cost
// two TCP dials and two handshakes, not ten of each. Opening a connection per
// tab is the mistake this type exists to prevent. A host with more than
// maxPerConn users at once gets one more connection for each maxPerConn.
type Pool struct {
	mu      sync.Mutex
	dialer  Dialer
	cfg     Config
	clients map[clientKey][]*pooledClient

	// OnDeath is invoked when a pooled connection dies underneath its users, so
	// the hub can mark every dependent session closed. A tab must never show a
	// live cursor on a dead connection. Set before first use.
	//
	// New callers should prefer AddOnDeath so multiple subsystems (terminals,
	// chat threads) can observe the same pool without overwriting each other.
	OnDeath func(host, user string, client *ssh.Client, err error)

	deathMu        sync.Mutex
	nextDeathID    uint64
	deathListeners []deathListener
}

// SetOnDeath sets OnDeath under the pool's lock, for a caller that sets it
// while connections may already be pooled (a terminal hub built on a pool
// in use).
func (p *Pool) SetOnDeath(fn func(host, user string, client *ssh.Client, err error)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.OnDeath = fn
}

// AddOnDeath registers a listener invoked whenever a pooled connection dies.
// Callbacks execute serially after OnDeath and must return promptly.
// The returned function unregisters the listener and is safe to call more than
// once; a callback already in an in-flight notification snapshot may still run
// once after removal.
func (p *Pool) AddOnDeath(fn DeathFunc) func() {
	if fn == nil {
		return func() {}
	}
	p.deathMu.Lock()
	p.nextDeathID++
	id := p.nextDeathID
	p.deathListeners = append(p.deathListeners, deathListener{id: id, fn: fn})
	p.deathMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			p.deathMu.Lock()
			defer p.deathMu.Unlock()
			for i, l := range p.deathListeners {
				if l.id == id {
					p.deathListeners = append(p.deathListeners[:i], p.deathListeners[i+1:]...)
					return
				}
			}
		})
	}
}

func NewPool(d Dialer, cfg Config) *Pool {
	return &Pool{
		dialer:  d,
		cfg:     cfg,
		clients: make(map[clientKey][]*pooledClient),
	}
}

// Acquire returns a client for (host, user), dialing only if none is pooled
// or every pooled one has its share of users (maxPerConn).
// The caller must pair every successful Acquire with exactly one Release; a
// failed Acquire needs none.
//
// The dial runs outside the lock. Holding the lock across it is simpler, but it
// stalls every other host: an unreachable peer holds a dial open for the whole
// context, and a Tailscale SSH policy in "check" mode extends the handshake
// deadline further still. Nothing anywhere could open or close a tab meanwhile.
//
// What makes dialing outside the lock safe is publishing the entry first, with
// this caller's reference already on it. A concurrent Acquire then waits on that
// entry rather than dialing a second connection, and a concurrent Release cannot
// take the count to zero underneath a connection that is about to be handed out.
func (p *Pool) Acquire(ctx context.Context, host, user string) (*ssh.Client, func(), error) {
	return p.acquire(ctx, clientKey{Host: host, User: user}, nil)
}

// errNoVerifier refuses a verified acquisition without its verifier.
var errNoVerifier = errors.New("a verified connection needs an identity and a verifier")

// AcquireVerified is Acquire for a connection that must be checked against
// a verified identity: verify (see ConnVerifier) runs on the connection when
// it is established, before it is returned to anyone, and a refusal closes
// it and fails the acquisition with an *EndpointRefusedError. id names the
// identity verify checks against: connections are pooled per (host, user,
// id) and never shared with ordinary ones, so every connection this returns
// passed verify for id. Callers that pass no verifier use Acquire, which is
// unchanged.
func (p *Pool) AcquireVerified(ctx context.Context, host, user, id string, verify ConnVerifier) (*ssh.Client, func(), error) {
	if id == "" || verify == nil {
		return nil, nil, errNoVerifier
	}
	return p.acquire(ctx, clientKey{Host: host, User: user, Verified: id}, verify)
}

func (p *Pool) acquire(ctx context.Context, k clientKey, verify ConnVerifier) (*ssh.Client, func(), error) {
	host, user := k.Host, k.User

	p.mu.Lock()
	for _, pc := range p.clients[k] {
		if pc.refs < maxPerConn {
			pc.refs++
			p.mu.Unlock()
			return p.await(ctx, k, pc)
		}
	}

	pc := &pooledClient{refs: 1, keepStop: make(chan struct{}), ready: make(chan struct{})}
	p.clients[k] = append(p.clients[k], pc)
	nth := len(p.clients[k])
	p.mu.Unlock()

	c, err := DialVerified(ctx, p.dialer, host, user, p.cfg, verify)

	p.mu.Lock()
	if err != nil {
		pc.err = err
		// Withdraw only our own entry: a later dial for the same key may
		// already have replaced it.
		p.unmap(k, pc)
		full := p.shareFull(ctx, k, err)
		p.mu.Unlock()
		close(pc.ready)
		if full != nil {
			log.Printf("pool: another connection to %s@%s failed (%v); sharing a full one", user, host, err)
			return full.client, p.releaser(k, full), nil
		}
		return nil, nil, err
	}

	// CloseAll may have run while this dial was in flight. Handing back a
	// connection the pool no longer tracks would leak it, along with the two
	// goroutines below.
	if !slices.Contains(p.clients[k], pc) {
		p.mu.Unlock()
		pc.err = errPoolClosed
		close(pc.ready)
		c.Close()
		return nil, nil, errPoolClosed
	}

	pc.client = c
	p.mu.Unlock()
	close(pc.ready)

	go p.keepalive(pc)
	go p.watch(k, pc)

	if nth > 1 {
		log.Printf("pool: dialed %s@%s (connection %d: the others have %d users each)", user, host, nth, maxPerConn)
	} else {
		log.Printf("pool: dialed %s@%s", user, host)
	}
	return c, p.releaser(k, pc), nil
}

// shareFull takes a reference on the least used live connection of k when a
// further one could not be dialed (err): the host answers on it, so it is
// shared past maxPerConn, as every connection was before there was a limit.
// nil when there is none, or when what answered the dial is not the machine
// it must be. The caller holds p.mu.
func (p *Pool) shareFull(ctx context.Context, k clientKey, err error) *pooledClient {
	var refused *EndpointRefusedError
	if errors.As(err, &refused) || ctx.Err() != nil {
		return nil
	}
	var full *pooledClient
	for _, o := range p.clients[k] {
		if o.client != nil && (full == nil || o.refs < full.refs) {
			full = o
		}
	}
	if full != nil {
		full.refs++
	}
	return full
}

// unmap takes pc out of the connections of k and reports whether it was
// there. The caller holds p.mu.
func (p *Pool) unmap(k clientKey, pc *pooledClient) bool {
	i := slices.Index(p.clients[k], pc)
	if i < 0 {
		return false
	}
	if rest := slices.Delete(slices.Clone(p.clients[k]), i, i+1); len(rest) > 0 {
		p.clients[k] = rest
	} else {
		delete(p.clients, k)
	}
	return true
}

// await waits for an in-flight dial on an entry this caller already holds a
// reference to.
func (p *Pool) await(ctx context.Context, k clientKey, pc *pooledClient) (*ssh.Client, func(), error) {
	select {
	case <-pc.ready:
	case <-ctx.Done():
		// Both may be ready at once, and select picks at random. Prefer a real
		// result over a cancellation that arrived at the same moment.
		select {
		case <-pc.ready:
		default:
			p.drop(pc)
			return nil, nil, ctx.Err()
		}
	}

	if pc.err != nil {
		p.drop(pc)
		p.mu.Lock()
		full := p.shareFull(ctx, k, pc.err)
		p.mu.Unlock()
		if full != nil {
			return full.client, p.releaser(k, full), nil
		}
		return nil, nil, pc.err
	}
	return pc.client, p.releaser(k, pc), nil
}

// releaser returns the release for one specific acquisition.
//
// Scoping it to the entry rather than to (host, user) is what makes it safe
// across a connection dying. A session that acquired connection N releases
// connection N, even if by then the pool has moved on to N+1 — releasing by key
// alone would decrement whichever connection happened to be current, and a
// session releasing late after an abrupt disconnect would take a freshly dialed
// replacement to zero references underneath its new owner.
//
// Calling it more than once counts once.
func (p *Pool) releaser(k clientKey, pc *pooledClient) func() {
	var once sync.Once
	return func() {
		once.Do(func() { p.release(k, pc) })
	}
}

// drop undoes the reference taken for an Acquire that then failed.
//
// It never closes anything. Either the dial failed, so there is no connection
// and the entry is already unmapped, or the dial is still in flight and the
// caller that started it still holds the reference that keeps the count above
// zero. A mapped entry can therefore never reach zero references here.
func (p *Pool) drop(pc *pooledClient) {
	p.mu.Lock()
	pc.refs--
	p.mu.Unlock()
}

// release drops one reference to a specific connection, closing it when the
// last tab on it goes away.
func (p *Pool) release(k clientKey, pc *pooledClient) {
	p.mu.Lock()
	defer p.mu.Unlock()

	pc.refs--
	if pc.refs > 0 {
		return
	}

	// An entry already unmapped — by watch() after the connection died, or by
	// CloseAll — is somebody else's business now. Deleting by key here is what
	// would remove a replacement that has since taken this key.
	if !p.unmap(k, pc) {
		return
	}
	close(pc.keepStop)
	closeClient(pc)
	log.Printf("pool: closed %s@%s (no remaining sessions)", k.User, k.Host)
}

// keepalive runs once per connection, not once per tab.
//
// Closing the client on failure is what makes death observable: it wakes the
// blocked Wait() in watch(), which evicts the connection and closes every
// dependent session.
func (p *Pool) keepalive(pc *pooledClient) {
	t := time.NewTicker(keepaliveInterval)
	defer t.Stop()

	for {
		select {
		case <-pc.keepStop:
			return

		case <-t.C:
			reply := make(chan error, 1)
			go func() {
				_, _, err := pc.client.SendRequest("keepalive@openssh.com", true, nil)
				reply <- err
			}()

			select {
			case <-pc.keepStop:
				return

			case err := <-reply:
				if err != nil {
					log.Printf("pool: keepalive failed, closing connection: %v", err)
					pc.client.Close()
					return
				}

			case <-time.After(keepaliveTimeout):
				// The peer is not merely quiet, it is unreachable. Closing here
				// also unblocks the pending SendRequest goroutine above.
				log.Printf("pool: keepalive timed out after %s, closing connection", keepaliveTimeout)
				pc.client.Close()
				return
			}
		}
	}
}

// watch propagates connection death to every dependent session.
func (p *Pool) watch(k clientKey, pc *pooledClient) {
	err := pc.client.Wait()

	p.mu.Lock()
	// Only evict if this exact client is still the pooled one; a newer dial for
	// the same key must not be torn down by an older connection's death.
	if p.unmap(k, pc) {
		select {
		case <-pc.keepStop:
		default:
			close(pc.keepStop)
		}
	}
	// Read under the lock: SetOnDeath may replace it while a connection of
	// an earlier user of the pool dies.
	onDeath := p.OnDeath
	p.mu.Unlock()

	if onDeath != nil {
		onDeath(k.Host, k.User, pc.client, err)
	}

	p.deathMu.Lock()
	listeners := append([]deathListener(nil), p.deathListeners...)
	p.deathMu.Unlock()
	for _, l := range listeners {
		l.fn(k.Host, k.User, pc.client, err)
	}
}

// Len reports the number of live pooled connections. Used by tests to assert
// that N tabs on M hosts produce M connections.
func (p *Pool) Len() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, pcs := range p.clients {
		n += len(pcs)
	}
	return n
}

// Refs reports the references held on (host, user)'s connections, 0 if none
// is pooled.
func (p *Pool) Refs(host, user string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, pc := range p.clients[clientKey{Host: host, User: user}] {
		n += pc.refs
	}
	return n
}

// CloseAll tears down every pooled connection.
func (p *Pool) CloseAll() {
	p.mu.Lock()
	clients := make([]*pooledClient, 0, len(p.clients))
	for k, pcs := range p.clients {
		clients = append(clients, pcs...)
		delete(p.clients, k)
	}
	p.mu.Unlock()

	for _, pc := range clients {
		select {
		case <-pc.keepStop:
		default:
			close(pc.keepStop)
		}
		closeClient(pc)
	}
}

// closeClient closes a pooled connection if it has one. An entry whose dial is
// still in flight has no client yet; that dial finds its entry gone and closes
// the connection itself.
func closeClient(pc *pooledClient) {
	if pc.client != nil {
		pc.client.Close()
	}
}
