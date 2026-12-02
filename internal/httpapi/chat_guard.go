package httpapi

import "github.com/martoast/papaya/internal/agent"

// The last cancellable point of a frame (docs/chat/12-review-resolutions.md
// T7, Part 5).
//
// A frame is authorised when it is queued (under the gate's read side), but
// it can wait in the socket's queue behind a slow client while a revocation
// lands. So every protected frame (a thread subscription's snapshot, events,
// stream fragments and synced marker; the sidebar's rows; an ack that
// carries a thread's run, item or answerer; a command status) is queued with
// a guard that the socket writer asks immediately before it writes the
// bytes. The guard carries the policy generation the frame was authorised
// under, and the principal and thread it is for:
//
//   - same generation as now: written, at the cost of one atomic load;
//   - newer generation: authorised again against current policy (the login
//     still on the team, the thread still visible to it), under the gate's
//     read side; passes are remembered per generation, so a queue full of
//     one thread's frames costs one store read;
//   - failed: the frame is dropped; a thread subscription it belongs to is
//     ended with thread.closed {code: forbidden} (not itself protected), and
//     a dropped sidebar frame makes the poller send a fresh snapshot.
//
// The terminal socket's frames carry no guard and are written as before.

// sendProtected queues a protected frame of threadID ("" for one that is
// only the principal's) authorised under policy generation gen. cs is the
// subscription it belongs to, if any.
func (k *chatSocket) sendProtected(v any, threadID string, cs *chatSub, gen int64) bool {
	guard := func() bool {
		if k.reauthorise(threadID, gen) {
			return true
		}
		if cs != nil {
			k.end(cs, closedForbidden)
		}
		return false
	}
	if !k.sock.SendGuarded(v, guard) {
		k.sock.Close()
		return false
	}
	if f := k.c.frameQueued; f != nil {
		f(v)
	}
	return true
}

// sendShell queues a sidebar frame authorised under gen. A snapshot lists
// many threads, so on a policy change it is not filtered but dropped, and the
// poller sends a new one under the current policy.
func (k *chatSocket) sendShell(v any, gen int64) bool {
	threadID := ""
	if t, ok := v.(agent.ShellThreadFrame); ok {
		threadID = t.Thread.ID
	}
	guard := func() bool {
		if _, snapshot := v.(agent.ShellSnapshotFrame); snapshot && k.c.gen.Load() != gen {
			k.shellResync.Store(true)
			return false
		}
		if k.reauthorise(threadID, gen) {
			return true
		}
		k.shellResync.Store(true)
		return false
	}
	if !k.sock.SendGuarded(v, guard) {
		k.sock.Close()
		return false
	}
	if f := k.c.frameQueued; f != nil {
		f(v)
	}
	return true
}

// reauthorise is the writer's check of a frame authorised under gen, for
// threadID ("": the principal only). It runs on the writer goroutine.
func (k *chatSocket) reauthorise(threadID string, gen int64) bool {
	k.c.gate.RLock()
	defer k.c.gate.RUnlock()
	if k.s.chatOff() != "" {
		return false
	}
	cur := k.c.gen.Load()
	if cur == gen {
		return true
	}
	k.authMu.Lock()
	if k.authGen != cur {
		k.authGen, k.authOK = cur, map[string]bool{}
	}
	ok, known := k.authOK[threadID]
	k.authMu.Unlock()
	if known {
		return ok
	}
	if threadID == "" {
		_, err := k.s.scopeFor(k.facts)
		ok = err == nil
	} else {
		ok = k.stillVisible(threadID)
	}
	k.authMu.Lock()
	if k.authGen == cur {
		k.authOK[threadID] = ok
	}
	k.authMu.Unlock()
	return ok
}
