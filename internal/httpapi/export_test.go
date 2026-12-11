package httpapi

import (
	"context"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/setup"
)

// Test seams for the external test package. They exist only in test builds.

// SetSocketBeforeWrite makes every chat socket's writer call f as it takes a
// frame from its queue, before the frame's guard is asked. Set it before any
// socket opens.
func SetSocketBeforeWrite(c *Chat, f func()) { c.beforeWrite = f }

// SetFrameQueued makes every chat socket call f after it queued a protected
// frame. Set it before any socket opens.
func SetFrameQueued(c *Chat, f func(v any)) { c.frameQueued = f }

// The seams below, except SetSaveIDErr, must be set before the fixture
// serves any request.

// SetGateWait makes every authority call f with the caller's login just
// before it takes the gate's read side.
func SetGateWait(c *Chat, f func(login string)) { c.gateWait = f }

// SetCallerBuilt makes every authority call f once it is built, under the
// gate.
func SetCallerBuilt(c *Chat, f func(login string, caller agent.Caller, err error)) { c.callerBuilt = f }

// SetAfterBump makes every policy transition call f after its durable bump
// and before it applies its change, with the write side held.
func SetAfterBump(c *Chat, f func()) { c.afterBump = f }

// SetLockWait makes every policy transition call f just before it takes the
// gate's write side.
func SetLockWait(c *Chat, f func()) { c.lockWait = f }

// SetBeforeHandoff makes every chat socket's writer call f after a
// protected frame passed its check, with the gate's read side held, just
// before the write; SetAfterHandoff after the write returned, just before
// the read side is released.
func SetBeforeHandoff(c *Chat, f func()) { c.beforeHandoff = f }

// SetAfterHandoff: see SetBeforeHandoff.
func SetAfterHandoff(c *Chat, f func()) { c.afterHandoff = f }

// SetSaveIDErr makes recording a machine identity fail with what f returns
// (nil: recorded as usual).
func SetSaveIDErr(c *Chat, f func(setup.MachineID) error) {
	if f == nil {
		c.saveIDErr.Store(nil)
		return
	}
	c.saveIDErr.Store(&f)
}

// SetSessionCap sets the most live sessions one login may hold.
func SetSessionCap(c *Chat, n int) { c.sessionCap = n }

// GateFree reports whether nobody holds the gate on either side now.
func GateFree(c *Chat) bool {
	if !c.gate.TryLock() {
		return false
	}
	c.gate.Unlock()
	return true
}

// JournalClaim records a pending claim in c's journal, as a creation does
// just before it claims: what a crash at that moment leaves behind.
func JournalClaim(c *Chat, machine, key, account, owner string) error {
	return c.claims.begin(pendingClaim{Machine: machine, Key: key, Account: account, Owner: owner})
}

// GateWriterWaiting reports whether a policy transition is waiting for, or
// holds, the gate's write side (a waiting writer makes TryRLock fail).
func GateWriterWaiting(c *Chat) bool {
	if c.gate.TryRLock() {
		c.gate.RUnlock()
		return false
	}
	return true
}

// SetCommitGateWait makes the thread manager's commit gate call f just
// before it takes the gate's read side: after a command was decided and
// before anything of it is committed.
func SetCommitGateWait(c *Chat, f func()) { c.commitGateWait = f }

// SetBeforeIDSave makes every verification call f with the host after its
// remote lookup, just before it takes the write side to save what it found.
func SetBeforeIDSave(c *Chat, f func(host string)) { c.beforeIDSave = f }

// SetMarkerErr makes writing a quarantine marker fail with what f returns
// (nil: as normal). Safe while the hub runs.
func SetMarkerErr(c *Chat, f func(host string) error) {
	if f == nil {
		c.markerErr.Store(nil)
		return
	}
	c.markerErr.Store(&f)
}

// PilotDeleteThread is the hub's own deletion switch (pilotDeleteThread),
// what applies when PAPAYA_CHAT_DELETE is unset.
const PilotDeleteThread = pilotDeleteThread

// SetBeforeUploadCommit makes every attachment upload call f once its bytes
// are received and inspected, just before its commit takes the gate.
func SetBeforeUploadCommit(c *Chat, f func()) { c.beforeUploadCommit = f }

// SetBeforeServe makes every attachment download call f once it is
// authorised, just before its headers and bytes go out.
func SetBeforeServe(c *Chat, f func()) { c.beforeServe = f }

// SetServeHandoff makes every attachment download call before(n) before its
// n-th bounded write (0: the headers, 1: the first chunk, ...) takes the
// gate's read side, and during(n) once that write was admitted, with the
// read side held, just before the write. Either may be nil.
func SetServeHandoff(c *Chat, before, during func(n int)) {
	c.beforeServeHandoff, c.duringServeHandoff = before, during
}

// SetWatchTick sets how often watch_agent looks; set it before any watch.
func SetWatchTick(d time.Duration) { watchTick = d }

// SetSelfTurnGrace sets how long a watch waits for the agent's own turn
// after its background work ended.
func SetSelfTurnGrace(d time.Duration) { selfTurnGrace = d }

// SetBeforeAccountWrite makes every browser account change call f after its
// request was read and checked, before its caller is checked again and the
// vault written.
func SetBeforeAccountWrite(c *Chat, f func()) { c.beforeAccountWrite = f }

// SetVoiceTiming sets how often a voice call checks itself and looks at the
// agents and the screen; set it before any call.
func SetVoiceTiming(tick, watch time.Duration) {
	voiceTick.Store(int64(tick))
	voiceWatchEvery.Store(int64(watch))
}

// BackedOff reports whether host's last identification failed and its
// backoff has not run out.
func BackedOff(c *Chat, host string) bool { return c.waitingRetry(normHost(host)) }

// HoldPersonTurn is peerBackend.holdPersonTurn for th (released at once).
func HoldPersonTurn(c *Chat, th agent.Thread) bool {
	release, ok := peerBackend{s: c.srv.Load()}.holdPersonTurn(context.Background(), th)
	if ok {
		release()
	}
	return ok
}

// WatchPass makes the watcher look at everyone's chats now (chat_watcher.go).
func WatchPass(c *Chat) { c.watchPass(context.Background(), c.srv.Load()) }

// SetDiskFree replaces how the watcher reads the hub's free disk space.
func SetDiskFree(f func(dir string) (free, total uint64, err error)) func() {
	old := diskFree
	diskFree = f
	return func() { diskFree = old }
}

// BriefPass makes the morning brief look whose brief is due now (chat_brief.go).
func BriefPass(c *Chat) { c.briefPass(context.Background(), c.srv.Load()) }

// RecordActivity is Chat.recordActivity.
func RecordActivity(c *Chat, owner string, a Activity) {
	c.recordActivity(context.Background(), owner, a)
}

// ConductorActivity is Chat.conductorActivity's line for a tool call.
func ConductorActivity(name, args, result string) (Activity, bool) {
	return conductorActivity(name, []byte(args), result)
}

// SetLedgerReadErr makes c's ledger reads fail (on) or work (off).
func SetLedgerReadErr(c *Chat, on bool) { c.ledgerReadErr.Store(on) }

// SetRelayCrashAfterSend makes relay_approval with decision stop right
// after its send committed, before recording it.
func SetRelayCrashAfterSend(c *Chat, on bool) { c.relayCrashAfterSend.Store(on) }

// SetRelayBeforeSend runs h in relay_approval with decision just before
// its send (nil: nothing).
func SetRelayBeforeSend(c *Chat, h func()) {
	if h == nil {
		c.relayBeforeSend.Store(nil)
		return
	}
	c.relayBeforeSend.Store(&h)
}

// SetHomeDoneItems sets how many items a done goal's chat is read back (0: the default).
func SetHomeDoneItems(n int) {
	if n <= 0 {
		n = 2000
	}
	homeDoneItems = n
}
