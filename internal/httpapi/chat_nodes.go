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

	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/threads"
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
// The rule, chosen strict and simple: while ANY configured machine chat may
// run on has no verified identity (it is quarantined), or any machine Papaya
// runs work on has no known identity at all (never identified, or answering
// differently from its record), no device may approve; otherwise a device is
// a worker exactly when its node id is the verified (or, for a machine chat
// may not run on, any recorded) node id of a configured machine
// (chat_restart.go, "Only machines chat may run on"). A quarantined machine also cannot have a thread
// created on it. Identities are verified when a machine is first needed
// (outside the gate, retried with a backoff while it fails), again on every
// verifyEvery tick and whenever the machine list is saved, and on demand
// (POST /api/chat/machines/verify). They persist in the settings file, but a
// record read from disk is trusted only once it was verified again in this
// process (chat_restart.go).

const (
	// defaultVerifyEvery is how often every machine identity is checked
	// again: a machine re-registered under the same name shows up as a new
	// node id.
	defaultVerifyEvery = 10 * time.Minute
	// verifyTimeout bounds one identification (a dial and a WhoIs). 5 s was
	// too short: over HP's Wi-Fi or a relayed (DERP) path, machines that were
	// online failed it every few passes (2026-12-06 logs: the mini, omarchy).
	verifyTimeout = 15 * time.Second
	// verifyRetryCap is the longest wait before a machine that is not
	// trusted yet is identified again. Until then no chat on it can reach
	// its agent, so it is not left for the full verification interval.
	verifyRetryCap = time.Minute
	// verifyRetryFirst is how long a machine that could not be identified
	// waits before it is tried again; each further failure doubles the wait,
	// up to the verification interval (ChatOptions.VerifyEvery), so an
	// offline machine is neither dialled by every request nor forgotten.
	verifyRetryFirst = 5 * time.Second
	// verifyLogEvery is how often a machine that still does not answer is
	// logged again; a change of its state is logged at once.
	verifyLogEvery = 10 * time.Minute
)

// failState is a machine that could not be identified: how many attempts in
// a row failed, when it may be tried again, and when that was last logged.
type failState struct {
	n        int
	next     time.Time
	loggedAt time.Time
}

// HostIdentifier finds what the tailnet says answers at the address Papaya
// dials for a host. *tsnode.Node is one (a dial and a WhoIs of the dialled
// address); tests pass a fake.
type HostIdentifier interface {
	IdentifyHost(ctx context.Context, host string) (tsnode.HostIdentity, error)
}

// errNoIdentifier: the chat has no way to identify machines.
var errNoIdentifier = errors.New("no way to identify machines (no tailnet node)")

// errIdentifyUnderGate: an identification was asked with the gate held.
var errIdentifyUnderGate = errors.New("a machine is never identified with the policy gate held")

// identityCache holds what is not kept in the settings: the identities of a
// Server with no settings file, and when each failed host may be tried
// again.
type identityCache struct {
	mu    sync.Mutex
	src   HostIdentifier
	mem   map[string]setup.MachineID
	fails map[string]*failState
	// inflight are the hosts being identified now: a caller that would
	// identify one of them inline goes on without waiting for it.
	inflight map[string]bool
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
	if h := s.chat.saveIDErr.Load(); h != nil {
		if err := (*h)(m); err != nil {
			return err
		}
	}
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
	c := s.chat
	if c.isLatched(h) {
		// A quarantine of h could not be recorded: whatever the record says,
		// h is not trusted (the fail-closed latch).
		m, _ := s.recordedID(h)
		return m, false
	}
	if m, ok := s.recordedID(h); ok {
		if !m.Changed && !c.verifiedRun(h) {
			// A record this process has not confirmed (loaded from disk, or
			// left by a host that was not configured when the hub started)
			// is not trusted until the verifier checks it, which cannot run
			// here: it may take the write side. Ask for a pass, at most once
			// per backoff while the host does not answer.
			if !c.waitingRetry(h) {
				c.kickVerifier()
			}
			return m, false
		}
		return m, !m.Changed
	}
	return s.verifyHost(ctx, h, verifyNew)
}

// verifiedRun reports whether h's identity was confirmed in this process.
func (c *Chat) verifiedRun(h string) bool {
	c.recMu.Lock()
	defer c.recMu.Unlock()
	return c.runVerified[h]
}

// waitingRetry reports whether h failed its last identification and its
// backoff has not run out yet.
func (c *Chat) waitingRetry(h string) bool {
	c.ids.mu.Lock()
	var next time.Time
	f := c.ids.fails[h]
	if f != nil {
		next = f.next // read under the lock: identifyFailed writes it
	}
	c.ids.mu.Unlock()
	return f != nil && c.now().Before(next)
}

// identifyFailed records a failed identification of h: the next attempt
// waits verifyRetryFirst, doubled for each failure in a row, up to the
// verification interval. It logs the first failure, then at most one line
// per verifyLogEvery while h keeps failing.
func (c *Chat) identifyFailed(h string, err error) {
	now := c.now()
	c.ids.mu.Lock()
	f := c.ids.fails[h]
	first := f == nil
	if first {
		f = &failState{}
		c.ids.fails[h] = f
	}
	wait := verifyRetryFirst
	for i := 0; i < f.n && wait < min(c.opts.VerifyEvery, verifyRetryCap); i++ {
		wait *= 2
	}
	wait = min(wait, max(min(c.opts.VerifyEvery, verifyRetryCap), verifyRetryFirst))
	f.n++
	f.next = now.Add(wait)
	logIt := first || now.Sub(f.loggedAt) >= verifyLogEvery
	if logIt {
		f.loggedAt = now
	}
	n := f.n
	c.ids.mu.Unlock()
	switch {
	case first:
		log.Printf("chat: machine %s is not verified: %v (retrying, at most every %v)", h, err, c.opts.VerifyEvery)
	case logIt:
		log.Printf("chat: machine %s is still not verified after %d attempts: %v", h, n, err)
	}
}

// identifyAnswered clears h's failures, logging that it answers again when
// it had failed.
func (c *Chat) identifyAnswered(h string) {
	c.ids.mu.Lock()
	f := c.ids.fails[h]
	delete(c.ids.fails, h)
	c.ids.mu.Unlock()
	if f != nil {
		log.Printf("chat: machine %s answers again", h)
	}
}

// nextRetry is how long until the earliest backoff of a machine chat may run
// on that is not trusted yet runs out; ok is false when there is none.
func (s *Server) nextRetry() (d time.Duration, ok bool) {
	c := s.chat
	now := c.now()
	for _, h := range s.scopeHosts() {
		rec, had := s.recordedID(h)
		if c.trusted(h, rec, had) || (had && rec.Changed && !c.isLatched(h)) {
			continue
		}
		c.ids.mu.Lock()
		f := c.ids.fails[h]
		c.ids.mu.Unlock()
		if f == nil {
			continue
		}
		w := max(f.next.Sub(now), 0)
		if !ok || w < d {
			d, ok = w, true
		}
	}
	return d, ok
}

// retryPass identifies again, outside the gate, each machine chat may run on
// that is not trusted yet and whose backoff has run out; the machines that
// are trusted are left for the periodic pass.
func (s *Server) retryPass(ctx context.Context) {
	c := s.chat
	var wg sync.WaitGroup
	for _, h := range s.scopeHosts() {
		rec, had := s.recordedID(h)
		if c.trusted(h, rec, had) || (had && rec.Changed && !c.isLatched(h)) || c.waitingRetry(h) {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func() { // all at once, as identifyFirst
			defer wg.Done()
			s.verifyHost(ctx, h, verifyAgain)
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	if c.verifyFlipped.Swap(false) {
		c.nudgeAll()
		c.refreshMachines(ctx)
	}
}

// trusted reports whether h, whose record is rec (had: there is one), is a
// verified machine now: recorded, not quarantined, not latched, and
// confirmed in this process.
func (c *Chat) trusted(h string, rec setup.MachineID, had bool) bool {
	return had && !rec.Changed && !c.isLatched(h) && c.verifiedRun(h)
}

// How verifyHost treats a host that already has a record.
type verifyMode int

const (
	// verifyNew identifies only a host with no record, at most once per
	// backoff while it fails. It never changes a record; it dials, so
	// it never runs under the gate (identify refuses a marked context).
	verifyNew verifyMode = iota
	// verifyAgain identifies every host again: a record still answered the
	// same way is refreshed; one answered differently is marked Changed
	// (quarantined) as a policy change. Never under the gate.
	verifyAgain
)

// identify asks the identifier about h.
func (s *Server) identify(ctx context.Context, h string) (setup.MachineID, error) {
	if runner.GateHeld(ctx) || readSideHeld(ctx) {
		// Nothing dials while any side of the gate is held (hotfix 0.4.1):
		// a dial takes seconds, and a waiting writer would stop every new
		// reader behind it. A path that forgets fails here instead.
		return setup.MachineID{}, errIdentifyUnderGate
	}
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

// Writers of identity records (reviews/chat-core-b7-974546e.md finding 2).
//
// A verification looks a host up remotely, which takes time, and must not
// then write an answer that is stale: a quarantine that landed meanwhile
// would be overwritten. So every record carries an in-memory generation
// (Chat.recGen), raised by every write of it and by every transition of it
// (a quarantine raises it even when nothing could be recorded: the latch is
// its state then). A writer snapshots the record and its generation before
// the lookup (snapRecord), looks up OUTSIDE the gate, then saves only if the
// record and its generation are still what it saw (saveRecordIf); otherwise
// its answer is discarded. A record marked Changed (quarantined after a
// mismatch) is left only by the admin's acceptance, a policy transition;
// no verification result, matching or not, ever writes over it.
//
// The writers: the first identification of a host with no record (inline,
// verifyNew, possibly under the read side: create-only, under recMu); the
// refresh of a record that still answers the same (periodic, after the
// machines are saved, on demand: under the write side); the quarantine
// (a mismatch found by a verification or by a dial: under the write side,
// against the record as it is then); the acceptance (under the write side,
// a policy transition). Lock order: the gate, then recMu, then ids.mu and
// the settings store's own lock; recMu is never held while the gate is
// requested.

// recordSnap is what a writer saw of a host's record before its lookup.
type recordSnap struct {
	rec setup.MachineID
	had bool
	gen uint64
}

// snapRecord reads h's record and its generation together.
func (s *Server) snapRecord(h string) recordSnap {
	c := s.chat
	c.recMu.Lock()
	defer c.recMu.Unlock()
	rec, had := s.recordedID(h)
	return recordSnap{rec: rec, had: had, gen: c.recGen[h]}
}

// saveRecordIf records m for h, if snap is nil or h's record and its
// generation are still what snap saw; saved is false when they moved (the
// answer is then discarded, nothing written). Every attempt raises the
// generation, a failed one too (what the file holds is then unknown).
// verified says m was just confirmed on h's actual endpoint (a matching
// verification, a first identification, an acceptance): h is then trusted
// in this run, set under the same lock as the record. Any other save (a
// quarantine) takes that away.
func (s *Server) saveRecordIf(h string, snap *recordSnap, m setup.MachineID, verified bool) (saved bool, err error) {
	c := s.chat
	c.recMu.Lock()
	defer c.recMu.Unlock()
	if snap != nil {
		cur, had := s.recordedID(h)
		if c.recGen[h] != snap.gen || had != snap.had || cur != snap.rec {
			return false, nil
		}
	}
	c.recGen[h]++
	if !verified {
		delete(c.runVerified, h)
	}
	if err := s.saveID(m); err != nil {
		return false, err
	}
	if verified {
		c.runVerified[h] = true
	}
	return true, nil
}

// raiseRecordGen marks a transition of h's record that may write nothing
// (a quarantine whose persistence fails): its generation rises and h is no
// longer trusted in this run. The caller holds the write side.
func (c *Chat) raiseRecordGen(h string) {
	c.recMu.Lock()
	defer c.recMu.Unlock()
	c.recGen[h]++
	delete(c.runVerified, h)
}

// verifyHost identifies h and records the answer as mode says. A failure
// leaves what was recorded before (an offline machine keeps the identity it
// last proved) and delays the next attempt by its backoff (identifyFailed). The remote
// lookup runs outside the gate; what it found is saved only if h's record
// did not move meanwhile (see "Writers of identity records" above).
func (s *Server) verifyHost(ctx context.Context, h string, mode verifyMode) (setup.MachineID, bool) {
	c := s.chat
	snap := s.snapRecord(h)
	old, had := snap.rec, snap.had
	if mode == verifyNew {
		if had || c.isLatched(h) {
			// Never changes a record (it may run under the read side): a
			// record not yet confirmed in this run waits for the verifier.
			return old, c.trusted(h, old, had)
		}
		if c.waitingRetry(h) {
			return setup.MachineID{}, false
		}
	}
	c.ids.mu.Lock()
	if c.ids.inflight[h] {
		// Another identification of h runs now; it records what it finds.
		c.ids.mu.Unlock()
		return old, c.trusted(h, old, had)
	}
	c.ids.inflight[h] = true
	c.ids.mu.Unlock()
	began := time.Now()
	m, err := s.identify(ctx, h)
	c.ids.mu.Lock()
	delete(c.ids.inflight, h)
	c.ids.mu.Unlock()
	// One line per identification, with its time (the remote lookup only:
	// a quarantine or the record's save come after, so it is not proof the
	// machine is ready for work).
	if err != nil {
		log.Printf("chat: identify %s failed after %d ms", h, time.Since(began).Milliseconds())
	} else {
		log.Printf("chat: identify %s answered in %d ms", h, time.Since(began).Milliseconds())
	}
	if err != nil {
		if !errors.Is(err, errIdentifyUnderGate) && ctx.Err() == nil {
			c.identifyFailed(h, err)
		}
		return old, c.trusted(h, old, had)
	}
	c.identifyAnswered(h)
	if hook := c.beforeIDSave; hook != nil {
		hook(h)
	}
	switch {
	case c.isLatched(h):
		// A quarantine of h could not be recorded (in this process, or in a
		// previous one that left a marker). Whatever h answers now,
		// recording that quarantine is the only way out of the latch (then
		// the admin accepts); a matching answer never lifts it. With no
		// record, what answers now is recorded quarantined.
		log.Printf("chat: machine %s has a quarantine that was not recorded; recording it again", h)
		against := old
		if !had {
			against = m
		}
		s.quarantine(ctx, h, against)
		cur, _ := s.recordedID(h)
		return cur, false
	case !had:
		// The first record of h: created only if none appeared meanwhile. It
		// does not take the write side; recMu orders it against every other
		// writer, and no transition touches a host that has no record.
		saved, err := s.saveRecordIf(h, &snap, m, true)
		if err != nil {
			log.Printf("chat: record the identity of %s: %v", h, err)
			return setup.MachineID{}, false
		}
		if !saved {
			cur, ok := s.recordedID(h)
			return cur, c.trusted(h, cur, ok)
		}
		// Callers no longer identify inline under the gate, so an open
		// socket may have said paused for want of this record: tell them.
		c.verifyFlipped.Store(true)
	case old.Changed:
		// Quarantined: only an admin's acceptance leaves it, whatever this
		// answer says.
		return old, false
	case !old.SameEndpoint(m):
		log.Printf("chat: machine %s answers differently from when it was verified; it is quarantined until an admin accepts it", h)
		s.quarantine(ctx, h, old)
		cur, _ := s.recordedID(h)
		return cur, false
	default:
		// Still answering as recorded: the refresh, under the write side, and
		// only if nothing happened to h since the snapshot. It is also what
		// makes a record loaded from disk trusted in this run.
		m.FirstAt = old.FirstAt
		if !s.refresh(h, &snap, m) {
			cur, ok := s.recordedID(h)
			return cur, c.trusted(h, cur, ok)
		}
	}
	m, ok := s.recordedID(h)
	return m, c.trusted(h, m, ok)
}

// refresh records m, which h answered just now exactly as its record says,
// under the write side and only if the record did not move since snap. A
// save that fails still confirms h in this run: its endpoint matched the
// record, which stays as it was. It reports whether h is confirmed.
func (s *Server) refresh(h string, snap *recordSnap, m setup.MachineID) bool {
	c := s.chat
	c.writeGate()
	defer c.gate.Unlock()
	wasTrusted := c.verifiedRun(h)
	saved, err := s.saveRecordIf(h, snap, m, true)
	switch {
	case err != nil:
		log.Printf("chat: record the identity of %s: %v", h, err)
		// The record on disk is the one that matched; trust it in this run.
		c.recMu.Lock()
		c.runVerified[h] = true
		c.recMu.Unlock()
	case !saved:
		log.Printf("chat: the verification of %s is out of date (its record changed meanwhile); its answer is discarded", h)
		return false
	}
	c.clearPending(h)
	if !wasTrusted {
		c.verifyFlipped.Store(true)
	}
	return true
}

// quarantine takes host h out of use as a policy transition, on evidence
// that it no longer answers as against (the record a verification or a dial
// checked it against). Under the gate's write side it re-reads the record:
// if it was replaced since by another identity (an acceptance), the
// evidence is about an identity no longer recorded and nothing is done; if
// it is already quarantined (Changed, not latched) there is nothing to do.
// Otherwise the fail-closed latch is set FIRST (in memory, so it cannot
// fail) and the record's generation raised, then the policy version is
// raised durably and the record as it is now is saved marked Changed. Only
// when both persisted is the latch lifted, the Changed record then doing its
// work. If either fails, the latch stays: no device may approve anywhere,
// no decision commits (the commit gate refuses), and h is unusable as a
// target until a later quarantine of h is recorded, or the admin accepts.
// The recorded identity is never left trusted because persistence failed.
//
// It takes the write side: never call it with the gate held.
func (s *Server) quarantine(ctx context.Context, h string, against setup.MachineID) {
	c := s.chat
	c.writeGate()
	defer c.gate.Unlock()
	cur, had := s.recordedID(h)
	latched := c.isLatched(h)
	switch {
	case had && !latched && cur.Changed:
		return // already quarantined
	case had && !latched && !cur.SameEndpoint(against):
		log.Printf("chat: %s was accepted as another identity since it was checked; the old check is discarded", h)
		return
	}
	rec := against
	if had {
		rec = cur
	}
	c.setLatch(h, true)
	c.raiseRecordGen(h)
	rec.Changed = true
	err := c.policyChangeLocked(ctx, func(int64) error {
		_, err := s.saveRecordIf(h, nil, rec, false)
		return err
	})
	if err != nil {
		if errors.Is(err, errPolicyNotRaised) {
			// The version could not move; the in-memory generation does, so
			// open sockets re-check every queued frame against the latch.
			c.gen.Add(1)
		}
		log.Printf("chat: the quarantine of %s could not be recorded (%v); approvals stay off until it is", h, err)
		// The latch lives only in this process. A marker beside the
		// settings carries it over a restart; if that cannot be written
		// either, the next start still trusts no record before verifying
		// it (chat_restart.go).
		if merr := c.writeMarker(h); merr != nil {
			log.Printf("chat: the quarantine marker of %s could not be written either (%v); a restart re-verifies every machine before trusting it", h, merr)
		}
		return
	}
	c.setLatch(h, false)
	// Durably recorded now: the marker, if a failed attempt left one, has
	// done its work.
	c.dropMarker(h)
}

// setLatch sets or lifts the fail-closed latch of h. The caller holds the
// gate's write side.
func (c *Chat) setLatch(h string, on bool) {
	c.latchMu.Lock()
	defer c.latchMu.Unlock()
	if on {
		c.latch[h] = true
	} else {
		delete(c.latch, h)
	}
}

// isLatched reports whether h is held by the fail-closed latch.
func (c *Chat) isLatched(h string) bool {
	c.latchMu.Lock()
	defer c.latchMu.Unlock()
	return c.latch[h]
}

// approvalsHeld reports whether approvals are off install-wide for a reason
// kept in memory: the fail-closed latch holds a host, or a machine loaded
// from disk at start is not yet verified in this run. Every latch counts,
// whatever is selected for chat; only machines chat may run on can be start
// pending (chatScope, chat_restart.go).
func (c *Chat) approvalsHeld() bool {
	latched, pending := c.heldHosts()
	return len(latched) > 0 || len(pending) > 0
}

// heldHosts are the hosts that hold approvals off install-wide now: every
// host held by the fail-closed latch (special keys included), and those
// still pending their start-up verification among the machines chat may run
// on now. Sorted.
//
// A latch is never filtered by the selection (hub review, blocking 2): it
// stands for a quarantine whose policy bump may have failed, so the version
// cannot tell callers built before it from those built after, and a change
// of selection (which need not move the version) must not open the commit
// and dispatch fences again. A latch ends only with a durable resolution:
// the quarantine recorded (quarantine, recordLatchedElsewhere), an
// acceptance, or the machine's removal after a committed and audited
// version boundary (forgetRemovedLocked).
func (c *Chat) heldHosts() (latched, pending []string) {
	var scope map[string]bool
	if s := c.srv.Load(); s != nil {
		scope = s.chatScope()
	}
	c.latchMu.Lock()
	defer c.latchMu.Unlock()
	for h := range c.latch {
		latched = append(latched, h)
	}
	for h := range c.startPending {
		if scope[h] {
			pending = append(pending, h)
		}
	}
	slices.Sort(latched)
	slices.Sort(pending)
	return latched, pending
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

// VerifyMachines applies the operator's queued requests (chat_restart.go),
// then identifies every configured machine chat may run on again, now, and
// reports each one's identity. A machine that cannot be identified keeps the identity it
// last proved in this run, or stays unverified or quarantined; one that
// answers differently is quarantined (a policy change). When the pass made
// any machine trusted that was not, every open socket is told at once.
func (s *Server) VerifyMachines(ctx context.Context) []MachineStatus {
	c := s.chat
	applied := s.applyOperatorRequests(ctx)
	s.prunePending()
	s.recordLatchedElsewhere(ctx)
	hosts := s.scopeHosts()
	out := make([]MachineStatus, len(hosts))
	var wg sync.WaitGroup
	for i, h := range hosts {
		// Only machines chat may run on are dialled (chat_restart.go). All
		// at once, as identifyFirst: one machine that does not answer no
		// longer holds up the others.
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, ok := s.verifyHost(ctx, h, verifyAgain)
			out[i] = MachineStatus{Host: h, Verified: ok, Changed: m.Changed, NodeID: m.NodeID, NotTailnet: m.NotTailnet}
		}()
	}
	wg.Wait()
	if applied || c.verifyFlipped.Swap(false) {
		c.nudgeAll()
	}
	// Every change of the machine list (a rename included) is followed by
	// a pass, and so is a quarantine found on a dial (dialTarget): the
	// threads' machine names and quarantine notes follow here.
	c.refreshMachines(ctx)
	return out
}

// refreshMachines brings the threads' machine names and quarantine notes in
// line with the machines as configured and verified now
// (threads.Manager.RefreshMachines). It holds none of the hub's locks: the
// manager commits through its actors.
func (c *Chat) refreshMachines(ctx context.Context) {
	if c.opts.Manager == nil {
		return
	}
	if err := c.opts.Manager.RefreshMachines(ctx); err != nil && ctx.Err() == nil {
		log.Printf("chat: refresh the machines of threads: %v", err)
	}
}

// MachineState is what this hub knows now about the machine whose verified
// identity key is key (claimKey; agent.Thread.Machine). Its name is the
// display name configured for it: the setup machine with that identity (the
// first by name, as canonicalTarget chooses it), else the host it is
// configured as (PAPAYA_HOSTS, or a terminal tab's host); "" when no
// configured machine has that identity now with a clean record, and the
// thread then keeps the name it last had. It is quarantined when any
// recorded identity with that key is quarantined (Changed) or held by the
// fail-closed latch. It is the thread manager's lookup
// (threads.Config.Machine): it reads recorded identities only, dials
// nothing and takes neither the gate nor anything the manager holds.
func (c *Chat) MachineState(key string) threads.MachineState {
	s := c.srv.Load()
	if s == nil {
		return threads.MachineState{}
	}
	return s.machineState(key)
}

func (s *Server) machineState(key string) threads.MachineState {
	var out threads.MachineState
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
	for _, r := range all {
		if claimKey(r) == key && (r.Changed || s.chat.isLatched(r.Host)) {
			out.Quarantined = true
		}
	}
	clean := func(h string) bool {
		m, ok := s.recordedID(h)
		return ok && !m.Changed && !s.chat.isLatched(h) && claimKey(m) == key
	}
	if st := s.store(); st != nil {
		machines := st.Get().Machines
		slices.SortFunc(machines, func(a, b setup.Machine) int { return cmp.Compare(a.Name, b.Name) })
		for _, sm := range machines {
			if clean(preciseName(sm.Name, sm.FQDN)) {
				out.Name = sm.Name
				return out
			}
		}
	}
	var hosts []string
	hosts = append(hosts, s.opts.StaticHosts...)
	for _, t := range s.terminals() {
		hosts = append(hosts, t.Host)
	}
	for _, h := range hosts {
		if clean(s.preciseHost(h)) {
			out.Name = normHost(h)
			return out
		}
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
// quarantined for answering differently (Changed), or held by the
// fail-closed latch, does not make every node a worker, but the node it was
// verified as still is one. Only the acceptance of a changed identity uses
// it: otherwise nobody could ever accept one.
func (s *Server) workerNodeExcept(ctx context.Context, f connFacts, throughQuarantine bool) bool {
	paused, worker := s.machineStanding(ctx, f, throughQuarantine)
	return paused || worker
}

// machineStanding is what the machines Papaya runs work on say about the
// calling node: paused when approvals are off for the whole install (the
// machine list could not be read in full, some configured machine is not
// verified, or the fail-closed latch holds), worker when the node is one of
// those machines (or its node id is unknown).
func (s *Server) machineStanding(ctx context.Context, f connFacts, throughQuarantine bool) (paused, worker bool) {
	worker = f.node == ""
	if !throughQuarantine && s.chat.approvalsHeld() {
		paused = true
	}
	hosts, complete := s.sessionMachines()
	if !complete {
		paused = true
	}
	scope := s.chatScope()
	for _, h := range uniq(hosts) {
		if isTargetKey(h) {
			// A thread's execution target is a verified identity already.
			if node, ok := strings.CutPrefix(h, targetNode); ok && node == f.node {
				worker = true
			}
			continue
		}
		if !scope[h] {
			// A machine chat may not run on (chat_restart.go): the verifier
			// never dials it, and it is never start pending. It still runs
			// work (a terminal), so a node it was ever recorded as, verified
			// in this run or not, is a worker: the safe direction. Who it is
			// must be known, though (hub review, blocking 1): with no record
			// at all (never identified, its identification in flight or
			// backed off), or answering differently from its record (Changed,
			// latched), it might be the calling node, so approvals are
			// paused, fail closed. It is identified outside the gate
			// (identifyFirst, identifyFirstLater); nothing here dials.
			m, had := s.recordedID(h)
			if had && m.NodeID != "" && m.NodeID == f.node {
				worker = true
			}
			latched := s.chat.isLatched(h)
			known := had && !m.Changed && !latched
			if !known && !(throughQuarantine && (m.Changed || latched)) {
				paused = true
			}
			continue
		}
		m, ok := s.recordedStanding(h)
		if !ok && !(throughQuarantine && (m.Changed || s.chat.isLatched(h))) {
			paused = true
		}
		if m.NodeID != "" && m.NodeID == f.node {
			worker = true
		}
	}
	return paused, worker
}

// recordedStanding is identityOf from what is recorded, with no
// identification: it runs under the gate (an authority build), where nothing
// may dial (hotfix 0.4.1). A host that is not trusted (no record, or a record
// not confirmed in this run) asks the verifier for a pass, which identifies
// it outside the gate; ok is false until it has.
func (s *Server) recordedStanding(h string) (setup.MachineID, bool) {
	c := s.chat
	m, had := s.recordedID(h)
	if c.trusted(h, m, had) {
		return m, true
	}
	if !c.isLatched(h) && !(had && m.Changed) && !c.waitingRetry(h) {
		c.kickVerifier()
	}
	return m, false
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
		if isTargetKey(h) {
			out = append(out, h) // an identity: case and spelling matter
			continue
		}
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
		scope := s.chatScope()
		for _, sm := range machines {
			name := preciseName(sm.Name, sm.FQDN)
			if !scope[name] {
				// A machine chat may not run on is never identified for
				// chat (chat_restart.go): its record names its node only
				// when it is trusted in this run; otherwise it is passed
				// over, and an offline one refuses nothing here.
				if id, had := s.recordedID(name); s.chat.trusted(name, id, had) && id.NodeID == m.NodeID {
					return sm.Name, m, nil
				}
				continue
			}
			id, ok := s.identityOf(ctx, name)
			if !ok {
				// Another machine that cannot be verified now (asleep,
				// offline) never blocks this one: it is passed over, and
				// only a request for that machine itself is refused. The
				// claim and execution target use m's verified node, so a
				// name passed over can only make the answer fail closed.
				if h := normHost(host); h == normHost(sm.Name) || h == normHost(name) {
					return "", m, errQuarantined{sm.Name}
				}
				continue
			}
			if id.NodeID == m.NodeID {
				return sm.Name, m, nil
			}
		}
	}
	return s.firstHostOf(m), m, nil
}

// The two forms of a target key (claimKey).
const (
	targetNode = "node:"
	targetSSH  = "ssh:"
)

// claimKey is a machine's verified identity as one immutable string: the
// machine part of an account claim, and a chat thread's execution target
// (agent.Thread.Machine), so no spelling of the machine can take a second
// claim, and no rename or retarget of a name can move a thread to another
// machine. "node:<stable node id>" for a tailnet node, "ssh:<host key
// fingerprint>@<address>" for a plain SSH endpoint.
func claimKey(m setup.MachineID) string {
	if m.NotTailnet {
		return targetSSH + m.HostKey + "@" + m.Address
	}
	return targetNode + m.NodeID
}

// isTargetKey reports whether h is a target key rather than a host name.
// Neither prefix can begin a host name or an address (a colon is not allowed
// in a name, and "n" and "s" are not hexadecimal digits).
func isTargetKey(h string) bool {
	return strings.HasPrefix(h, targetNode) || strings.HasPrefix(h, targetSSH)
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
