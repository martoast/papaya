package httpapi

import "github.com/martoast/papaya/internal/agent"

// The last cancellable point of a frame (docs/chat/12-review-resolutions.md
// T7, Part 5), and its handoff.
//
// A frame is authorised when it is queued (under the gate's read side), but
// it can wait in the socket's queue behind a slow client while a revocation
// lands. So every protected frame (a thread subscription's snapshot, events,
// stream fragments and synced marker; the sidebar's rows; an ack that
// carries a thread's run, item or answerer; a command status) is queued with
// a guard (hub.Guard) that the socket writer asks when it takes the frame.
// The guard carries the policy generation the frame was authorised under,
// and the principal and thread it is for:
//
//   - it takes the gate's read side;
//   - same generation as now: authorised, at the cost of one atomic load;
//   - newer generation: authorised again against current policy (the login
//     still on the team, the thread still visible to it); passes are
//     remembered per generation, so a queue full of one thread's frames
//     costs one store read;
//   - failed: the read side is released, the frame is dropped, and a thread
//     subscription it belongs to is ended with thread.closed {code:
//     forbidden} (not itself protected); a dropped sidebar frame makes the
//     poller send a fresh snapshot;
//   - passed: the read side stays held while the writer writes the frame,
//     and is released when WriteMessage returns.
//
// Linearisation point: the guard's acquisition of the read side. A
// revocation takes the write side, so it happens entirely before the check
// (the frame is dropped) or entirely after the handoff (the frame was
// already written, and is not recalled).
//
// Bound: the write of a guarded frame has a deadline (hub.Guard, 5 s by
// default; ChatOptions.SocketWriteTimeout), past which the socket is closed.
// Each socket has its own writer, so sockets write concurrently and a
// revocation waits at most one such deadline (plus the check itself) however
// many slow clients there are.
//
// The terminal socket's frames carry no guard and are written as before.

// sendProtected queues a protected frame of threadID ("" for one that is
// only the principal's) authorised under policy generation gen. cs is the
// subscription it belongs to, if any.
func (k *chatSocket) sendProtected(v any, threadID string, cs *chatSub, gen int64) bool {
	guard := func() (bool, func()) {
		if k.holdForHandoff(threadID, gen) {
			return true, k.releaseHandoff
		}
		if cs != nil {
			k.end(cs, closedForbidden)
		}
		return false, nil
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

// sendProtectedAll is sendProtected for a frame about several threads: the
// writer re-authorises every one of them. With strict, any policy change
// since gen drops the frame (for what the writer cannot recheck).
func (k *chatSocket) sendProtectedAll(v any, threadIDs []string, strict bool, gen int64) bool {
	guard := func() (bool, func()) {
		k.c.gate.RLock()
		if strict && k.c.gen.Load() != gen {
			k.c.gate.RUnlock()
			return false, nil
		}
		for _, id := range threadIDs {
			if !k.reauthoriseLocked(id, gen) {
				k.c.gate.RUnlock()
				return false, nil
			}
		}
		return true, k.releaseHandoff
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

// sidebarView is a sidebar frame as it may go to every open page: what runs
// in the background only by kind (agent.BackgroundList.Summary); the details
// go with the thread's own stream, to those who open it.
func sidebarView(v any) any {
	switch f := v.(type) {
	case agent.ShellThreadFrame:
		f.Thread = sidebarThread(f.Thread)
		return f
	case agent.ShellSnapshotFrame:
		f.Threads = sidebarThreads(f.Threads)
		return f
	}
	return v
}

func sidebarThread(t agent.Thread) agent.Thread {
	t.Background = t.Background.Summary()
	return t
}

func sidebarThreads(ts []agent.Thread) []agent.Thread {
	out := make([]agent.Thread, len(ts))
	for i, t := range ts {
		out[i] = sidebarThread(t)
	}
	return out
}

// sendShell queues a sidebar frame authorised under gen. A snapshot lists
// many threads, so on a policy change it is not filtered but dropped, and the
// poller sends a new one under the current policy.
func (k *chatSocket) sendShell(v any, gen int64) bool {
	v = sidebarView(v)
	threadID := ""
	if t, ok := v.(agent.ShellThreadFrame); ok {
		threadID = t.Thread.ID
	}
	_, snapshot := v.(agent.ShellSnapshotFrame)
	guard := func() (bool, func()) {
		k.c.gate.RLock()
		if (!snapshot || k.c.gen.Load() == gen) && k.reauthoriseLocked(threadID, gen) {
			return true, k.releaseHandoff
		}
		k.c.gate.RUnlock()
		k.shellResync.Store(true)
		k.wakeShell()
		return false, nil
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

// holdForHandoff takes the gate's read side and checks a frame authorised
// under gen, for threadID ("": the principal only). On true the read side is
// still held, for the writer to release after the write; on false it was
// released. It runs on the writer goroutine.
func (k *chatSocket) holdForHandoff(threadID string, gen int64) bool {
	k.c.gate.RLock()
	if k.reauthoriseLocked(threadID, gen) {
		return true
	}
	k.c.gate.RUnlock()
	return false
}

// releaseHandoff releases the read side holdForHandoff kept, once the
// writer's WriteMessage has returned.
func (k *chatSocket) releaseHandoff() {
	if h := k.c.afterHandoff; h != nil {
		h()
	}
	k.c.gate.RUnlock()
}

// reauthoriseLocked is the writer's check of a frame authorised under gen.
// The caller holds the gate's read side.
func (k *chatSocket) reauthoriseLocked(threadID string, gen int64) bool {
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
