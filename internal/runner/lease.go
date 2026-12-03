package runner

import (
	"context"
	"errors"

	"golang.org/x/crypto/ssh"
)

// Checked transports and the policy gate (reviews/chat-wire-d039b30.md,
// blocking 1).
//
// Acquiring a transport for chat work may verify a NEW connection against
// the machine's recorded identity, and a connection that answers as another
// machine quarantines the machine, which is a policy transition: it takes
// the hub's policy gate on its write side. The hub holds the gate's read
// side across the operations it fences (a launch's Start, a runner write).
// sync.RWMutex is not reentrant and a waiting writer blocks new readers, so
// an acquisition made while the read side is held could wait forever for a
// quarantine that waits for that same read side.
//
// The rule, therefore: nothing acquires a transport while a gate is held.
// An operation that must run under a gate runs on a Lease, a transport
// acquired (and verified, and quarantined on mismatch) BEFORE the gate is
// taken, and a Lease never acquires again. A connection's endpoint cannot
// change once it is established (the TCP peer and the host key it presented
// are fixed), so the check made when the lease was taken holds for every
// command later sent on it; if the connection dies, the operation fails and
// the caller takes a new lease, outside the gate, on its next attempt.
//
// As a structural guard, a caller marks the context it passes under a gate
// with WithGateHeld; every acquisition by this package (and the hub's own
// DialTarget) refuses such a context with ErrAcquireUnderGate before
// dialling, so no verification, and so no quarantine, can ever be attempted
// while the read side is held, even by a future code path that forgets the
// rule. The refusal is an ordinary error: the caller releases the gate and
// fails or retries the operation.

// ErrAcquireUnderGate is the refusal of a transport acquisition attempted
// with a context marked by WithGateHeld. Nothing was dialled.
var ErrAcquireUnderGate = errors.New("runner: a transport may not be acquired while the policy gate is held")

type gateHeldKey struct{}

// WithGateHeld marks ctx as used by a goroutine that holds the hub's policy
// gate (either side): an acquisition with it is refused (ErrAcquireUnderGate).
func WithGateHeld(ctx context.Context) context.Context {
	return context.WithValue(ctx, gateHeldKey{}, true)
}

// GateHeld reports whether ctx was marked by WithGateHeld.
func GateHeld(ctx context.Context) bool {
	held, _ := ctx.Value(gateHeldKey{}).(bool)
	return held
}

// Lease is one checked transport to a target's machine, held by the caller
// for a sequence of operations. Its operations send commands on that
// transport only: they never acquire another, so they may run while the
// policy gate is held. Close releases the transport; it is safe to call more
// than once.
type Lease interface {
	// EnsureBinary is Client.EnsureBinary on the leased transport.
	EnsureBinary(ctx context.Context) (version string, err error)
	// Start is Client.Start on the leased transport.
	Start(ctx context.Context, spec Spec) error
	Close()
}

// Leaser is a Client that hands out leases. *SSHClient is one.
type Leaser interface {
	// Lease acquires and verifies a transport for t. It may quarantine the
	// machine (the hub's DialTarget), so it must be called with no gate held;
	// a context marked by WithGateHeld is refused.
	Lease(ctx context.Context, t Target) (Lease, error)
}

var _ Leaser = (*SSHClient)(nil)

// LeaseOf returns a lease on t from c: c's own when c is a Leaser (the
// production client always is), otherwise one that calls c's per-target
// methods, for a Client that holds no transports of its own (the tests'
// fakes). Call it with no gate held.
func LeaseOf(ctx context.Context, c Client, t Target) (Lease, error) {
	if l, ok := c.(Leaser); ok {
		return l.Lease(ctx, t)
	}
	if GateHeld(ctx) {
		return nil, ErrAcquireUnderGate
	}
	return clientLease{c: c, t: t}, nil
}

type clientLease struct {
	c Client
	t Target
}

func (l clientLease) EnsureBinary(ctx context.Context) (string, error) {
	return l.c.EnsureBinary(ctx, l.t)
}

func (l clientLease) Start(ctx context.Context, spec Spec) error { return l.c.Start(ctx, l.t, spec) }

func (clientLease) Close() {}

// Lease acquires a checked transport for t (through the configured
// TransportAcquirer, which verifies a new connection and may quarantine the
// machine) and returns it as a Lease whose operations use only it.
func (c *SSHClient) Lease(ctx context.Context, t Target) (Lease, error) {
	client, release, err := c.acquire(ctx, t)
	if err != nil {
		return nil, err
	}
	return &sshLease{c: c, t: t, client: client, release: release}, nil
}

type sshLease struct {
	c       *SSHClient
	t       Target
	client  *ssh.Client
	release func()
}

func (l *sshLease) EnsureBinary(ctx context.Context) (string, error) {
	return l.c.ensureBinaryOn(ctx, l.client)
}

func (l *sshLease) Start(ctx context.Context, spec Spec) error {
	return l.c.startOn(ctx, l.client, spec)
}

func (l *sshLease) Close() {
	if l.release != nil {
		l.release()
		l.release = nil
	}
}

// acquire is the one place this client acquires a transport: it refuses a
// context marked by WithGateHeld before the acquirer can dial (and so verify,
// and so quarantine).
func (c *SSHClient) acquire(ctx context.Context, t Target) (*ssh.Client, func(), error) {
	if GateHeld(ctx) {
		return nil, nil, ErrAcquireUnderGate
	}
	return c.acquirer.Acquire(ctx, t)
}
