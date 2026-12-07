// The listener never wakes twice on one "Hey Jarvis": after a wake, and
// whenever it resumes after a call, it forgets what it heard and needs a
// fresh phrase (Alex: "it kept looping starting the call over and over after
// I hung up").
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createWakeListener, WARMUP_FRAMES } from './wakeListener.js'

function rig() {
  // A detector that keeps scoring the phrase it heard until it is reset,
  // as the real one did with "Hey Jarvis" still in its 1.3 s window.
  const det = {
    heard: false,
    resets: 0,
    push() {
      return Promise.resolve(this.heard ? 0.99 : 0.01)
    },
    reset() {
      this.heard = false
      this.resets++
    },
  }
  let port = null
  class Ctx {
    constructor() {
      this.state = 'running'
      this.audioWorklet = { addModule: () => Promise.resolve() }
    }
    createMediaStreamSource() {
      return { connect() {} }
    }
    close() {
      return Promise.resolve()
    }
  }
  class Node {
    constructor() {
      this.port = {}
      port = this.port
    }
  }
  const wakes = []
  let t = 0
  const l = createWakeListener({
    onWake: (s) => wakes.push(s),
    mediaDevices: { getUserMedia: () => Promise.resolve({ getTracks: () => [] }) },
    AudioContextCtor: Ctx,
    AudioWorkletNodeCtor: Node,
    loadOrt: () => Promise.resolve({ env: { wasm: {} } }),
    makeDetector: () => Promise.resolve(det),
    now: () => (t += 10000), // well past the cooldown between frames
  })
  const frames = async (n) => {
    for (let i = 0; i < n; i++) {
      port.onmessage({ data: new Float32Array(1280) })
      await new Promise((r) => setImmediate(r))
    }
  }
  return { l, det, wakes, frames }
}

test('one phrase, one wake: the phrase is forgotten after waking', async () => {
  const { l, det, wakes, frames } = rig()
  await l.start()
  await frames(WARMUP_FRAMES) // the start-up window is not scored
  det.heard = true
  await frames(3)
  assert.equal(wakes.length, 1)
  assert.equal(det.resets, 1)
  await frames(WARMUP_FRAMES + 5)
  assert.equal(wakes.length, 1, 'woke again on the same phrase')
})

test('after a call, the old phrase does not start another', async () => {
  const { l, det, wakes, frames } = rig()
  await l.start()
  await frames(WARMUP_FRAMES)
  det.heard = true
  await frames(1)
  assert.equal(wakes.length, 1)
  // The call: paused; the stale buffer (as before the fix) still holds it.
  l.pause()
  det.heard = true
  await frames(10)
  // Hung up: resumed. It is reset and hears a fresh window first.
  l.resume()
  await frames(WARMUP_FRAMES + 10)
  assert.equal(wakes.length, 1, 'the call started again by itself')
  // A new "Hey Jarvis" after that wakes it.
  det.heard = true
  await frames(1)
  assert.equal(wakes.length, 2)
})

// Sol (voice-live-41cc8bb): a worklet that fails to load must not leave the
// microphone open, and turning wake mode off while it starts must stop it.
function startRig({ addModule }) {
  const tracks = [{ stopped: false, stop() { this.stopped = true } }]
  class Ctx {
    constructor() {
      this.state = 'running'
      this.closed = false
      this.audioWorklet = { addModule }
    }
    createMediaStreamSource() {
      return { connect() {} }
    }
    close() {
      this.closed = true
      return Promise.resolve()
    }
  }
  class Node {
    constructor() {
      this.port = {}
    }
  }
  const states = []
  const l = createWakeListener({
    onWake: () => {},
    onState: (s) => states.push(s),
    mediaDevices: { getUserMedia: () => Promise.resolve({ getTracks: () => tracks }) },
    AudioContextCtor: Ctx,
    AudioWorkletNodeCtor: Node,
    loadOrt: () => Promise.resolve({ env: { wasm: {} } }),
    makeDetector: () => Promise.resolve({ push: () => Promise.resolve(0), reset() {} }),
  })
  return { l, tracks, states }
}

test('a worklet that fails to load leaves the microphone closed', async () => {
  const { l, tracks, states } = startRig({ addModule: () => Promise.reject(new Error('worklet failed')) })
  await assert.rejects(l.start())
  assert.equal(tracks[0].stopped, true, 'the microphone was left open')
  assert.equal(l.state(), 'error')
  assert.ok(!states.includes('listening'))
})

test('turned off while the worklet loads: the mic closes and it never listens', async () => {
  let release
  const { l, tracks, states } = startRig({ addModule: () => new Promise((r) => (release = r)) })
  const started = l.start()
  while (!release) await new Promise((r) => setImmediate(r))
  l.stop()
  release()
  await started
  assert.equal(tracks[0].stopped, true, 'the microphone was left open')
  assert.equal(l.state(), 'off')
  assert.ok(!states.includes('listening'), 'it started listening after being turned off')
})
