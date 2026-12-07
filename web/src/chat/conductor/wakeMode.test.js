import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createWakeMode, WAKE_KEY, WAKE_IDLE_MS } from './wakeMode.js'

function setup({ stored = '0', startFails = null } = {}) {
  const store = new Map([[WAKE_KEY, stored]])
  const storage = { getItem: (k) => store.get(k) ?? null, setItem: (k, v) => store.set(k, v) }
  const log = []
  const listener = {
    st: 'off',
    start() {
      log.push('start')
      if (startFails) return Promise.reject(startFails)
      this.st = 'listening'
      return Promise.resolve()
    },
    stop() {
      log.push('stop')
      this.st = 'off'
    },
    pause() {
      log.push('pause')
    },
    resume() {
      log.push('resume')
    },
    state() {
      return this.st
    },
  }
  let subscriber = null
  const voice = { active: false, getState() { return { active: this.active } }, subscribe(fn) { subscriber = fn } }
  const calls = []
  const timers = []
  const errors = []
  const w = createWakeMode({
    voice, listener, storage,
    call: (o) => calls.push(o),
    chime: () => log.push('chime'),
    onError: (m) => errors.push(m),
    setTimeoutFn: (fn) => timers.push(fn),
  })
  return { w, store, log, listener, voice, calls, timers, errors, emit: (s) => subscriber(s) }
}

test('off by default; toggling starts, remembers and stops', () => {
  const t = setup()
  assert.equal(t.w.isOn(), false)
  assert.equal(t.w.state(), 'off')
  t.w.toggle()
  assert.equal(t.store.get(WAKE_KEY), '1')
  assert.deepEqual(t.log, ['start'])
  t.w.toggle()
  assert.equal(t.store.get(WAKE_KEY), '0')
  assert.deepEqual(t.log, ['start', 'stop'])
})

test('remembered on: starts at once; the phrase chimes and calls with woken + short idle', () => {
  const t = setup({ stored: '1' })
  assert.deepEqual(t.log, ['start'])
  t.listener.onWake(0.97)
  assert.deepEqual(t.calls, [{ idleMs: WAKE_IDLE_MS, woken: true }])
  assert.ok(t.log.includes('chime'))
  // Not while a call runs.
  t.voice.active = true
  t.listener.onWake(0.99)
  assert.equal(t.calls.length, 1)
})

test('paused during a call, listening again shortly after it, and notifies subscribers', () => {
  const t = setup({ stored: '1' })
  const snaps = []
  const off = t.w.subscribe((s) => snaps.push(s))
  t.emit({ active: true })
  assert.ok(t.log.includes('pause'))
  t.emit({ active: false })
  assert.equal(t.timers.length, 1)
  t.timers[0]()
  assert.ok(t.log.includes('resume'))
  assert.ok(snaps.length >= 2)
  off()
})

test('no microphone: turned off, with a reason', async () => {
  const t = setup({ stored: '0', startFails: Object.assign(new Error('no'), { name: 'NotAllowedError' }) })
  t.w.toggle()
  await new Promise((r) => setTimeout(r, 0))
  assert.equal(t.w.isOn(), false)
  assert.equal(t.store.get(WAKE_KEY), '0')
  assert.match(t.errors[0], /microphone/)
})
