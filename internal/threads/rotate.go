package threads

import (
	"github.com/martoast/papaya/internal/agent"
)

// Rotation: the Conductor (agent.Thread.Conductor) lives long, so its
// context fills up. Once a turn leaves it at RotateAt of the context window
// or more, its next run starts a fresh native session of the same agent and
// account instead of resuming the full one. This is a switch of agent to
// itself (switch.go): the next run is held, the process is closed as soon
// as it is idle, and the run begins with a handoff whose text is the
// Conductor's seed (Config.RotationSeed: its ledger and the overview)
// followed by the recent conversation, as any handoff carries it. The chat
// stays one chat; the page shows the handoff as a fresh context.

// DefaultRotateAt is the share of the context window that starts a rotation.
const DefaultRotateAt = 0.6

// rotateDue reports whether t is a Conductor whose next run must start a
// fresh session.
func (a *actor) rotateDue(t agent.Thread) bool {
	if !t.Conductor || a.m.cfg.RotationSeed == nil || t.ContextWindow <= 0 || t.ContextTokens <= 0 {
		return false
	}
	// Rotating closes the process, and with it the background work it runs
	// (Astra on c43f616): the turns go on in this session until that work
	// has ended, and the next turn after it rotates.
	if a.bgRunning() {
		return false
	}
	at := a.m.cfg.RotateAt
	if at <= 0 || at >= 1 {
		at = DefaultRotateAt
	}
	return float64(t.ContextTokens) >= at*float64(t.ContextWindow)
}

// rotate moves the Conductor to a fresh session of its own agent and starts
// the held run with the seed (syncSwitch has checked that it may).
func (a *actor) rotate(b *batch) {
	old := agent.NativeSession{
		Agent: b.t.Agent, Account: b.t.Account, ID: b.t.NativeSessionID, Opened: b.t.NativeOpened,
		LastRun: b.queued()[0].Ordinal - 1,
	}
	b.switchFrom, b.rotation = &old, true
	b.seed = a.m.cfg.RotationSeed(a.ctx, b.t)
	b.t.NativeSessionID, b.t.NativeOpened = a.adapter.NewSessionID(), false
	b.t.ContextTokens = 0
	swap := &adapterSwap{adapter: a.adapter, sess: a.sess}
	a.sess = a.adapter.NewSession(b.t, batchWriter{a})
	if err := b.startNextQueued(); err != nil {
		a.adapter, a.sess = swap.adapter, swap.sess
		a.fail(err)
		return
	}
	a.commitSwitch(b, swap)
}

// rotationText is a rotation's handoff text: the seed, then the recent
// conversation.
func rotationText(seed, conversation string) string {
	head := "[Papaya: this is a fresh session of the same Conductor chat; your earlier context was full. " +
		"Read your ledger and the overview below, then carry on with the message that follows.]"
	out := head + "\n\n" + seed
	if conversation != "" {
		out += "\n\nThe conversation so far:\n" + conversation
	}
	return out
}
