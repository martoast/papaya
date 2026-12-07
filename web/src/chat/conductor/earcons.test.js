import { test } from 'node:test'
import assert from 'node:assert/strict'
import { EARCONS, createEarconPlayer, playEarcon } from './earcons.js'

function makeFakeAudioContext() {
  const log = []
  class FakeCtx {
    constructor() {
      this.currentTime = 0
      this.state = 'running'
      this.destination = { kind: 'dest' }
      this.closed = false
      log.push({ kind: 'new', ctx: this })
    }
    createOscillator() {
      const rec = { kind: 'osc', freqs: [], ramps: [], started: null, stopped: null, type: 'sine' }
      log.push(rec)
      return {
        set type(v) {
          rec.type = v
        },
        get type() {
          return rec.type
        },
        frequency: {
          setValueAtTime: (f, t) => rec.freqs.push([f, t]),
          exponentialRampToValueAtTime: (f, t) => rec.ramps.push([f, t]),
        },
        connect: (target) => target,
        start: (t) => (rec.started = t),
        stop: (t) => (rec.stopped = t),
      }
    }
    createGain() {
      return {
        gain: {
          setValueAtTime() {},
          exponentialRampToValueAtTime() {},
        },
        connect: (target) => target,
      }
    }
    close() {
      this.closed = true
      return Promise.resolve()
    }
  }
  return { FakeCtx, log }
}

test('playEarcon synthesizes distinct acoustic shapes for woken, working, done, and sleep', () => {
  const signatures = {}
  for (const kind of EARCONS) {
    const { FakeCtx, log } = makeFakeAudioContext()
    const timers = []
    const ok = playEarcon(kind, { AudioContextCtor: FakeCtx, setTimeoutFn: (fn) => timers.push(fn) })
    assert.equal(ok, true, `${kind} should schedule`)
    const oscs = log.filter((x) => x.kind === 'osc')
    assert.ok(oscs.length >= 2, `${kind} should play at least two voices/notes`)
    signatures[kind] = oscs.map((o) => [o.freqs[0]?.[0], o.ramps[0]?.[0] ?? null])
    assert.equal(timers.length, 1)
    timers[0]()
    assert.equal(log[0].ctx.closed, true)
  }
  // Every earcon has a distinct pitch contour.
  const unique = new Set(Object.values(signatures).map((s) => JSON.stringify(s)))
  assert.equal(unique.size, EARCONS.length)
  // woken rises, sleep descends.
  assert.ok(signatures.woken[0][1] > signatures.woken[0][0], 'woken rises')
  assert.ok(signatures.sleep[1][0] < signatures.sleep[0][0], 'sleep descends')
  // Unknown kind or missing AudioContext returns false cleanly without throwing.
  assert.equal(playEarcon('bogus', { AudioContextCtor: makeFakeAudioContext().FakeCtx }), false)
  assert.equal(playEarcon('woken', { AudioContextCtor: null }), false)
})

test('createEarconPlayer throttles repeated sounds and maps voice state transitions', () => {
  const played = []
  let t = 1000
  const player = createEarconPlayer({
    play: (k) => {
      played.push(k)
      return true
    },
    now: () => t,
  })

  // Transition into thinking triggers working, then cooldown suppresses jitter.
  assert.equal(player.onVoiceChange({ active: true, state: 'listening' }, { active: true, state: 'thinking' }), 'working')
  t += 500
  assert.equal(player.onVoiceChange({ active: true, state: 'listening' }, { active: true, state: 'thinking' }), null)
  t += 3000
  assert.equal(player.onVoiceChange({ active: true, state: 'listening' }, { active: true, state: 'thinking' }), 'working')

  // A watch notice (an agent's turn ended) plays no done earcon: a turn
  // ending is not a confirmed completion.
  const doneNotice = { id: 'n1', kind: 'done', about: 'Builder', text: 'Tests passed' }
  assert.equal(player.onVoiceChange({ active: true, state: 'listening', notices: [] }, { active: true, state: 'listening', notices: [doneNotice] }), null)

  // Activity working/done triggers corresponding earcon.
  t += 3000
  assert.equal(
    player.onVoiceChange(
      { active: true, state: 'listening', activity: null },
      { active: true, state: 'listening', activity: { kind: 'working', text: 'Sent to the builder…' } },
    ),
    'working',
  )

  // Session ending triggers sleep.
  t += 3000
  assert.equal(player.onVoiceChange({ active: true, state: 'listening' }, { active: false, state: 'ended', reason: 'idle' }), 'sleep')

  // Muted suppresses everything.
  player.setMuted(true)
  t += 10_000
  assert.equal(player.play('woken'), false)
  assert.deepEqual(played, ['working', 'working', 'working', 'sleep'])
})
