import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createConnection, backoff, BACKOFF_MAX_MS, PING_TIMEOUT_MS } from './connection.js'
import { createManualClock } from './fakes/manualClock.js'

const flush = () => new Promise((r) => setImmediate(r))

function fakeSocket() {
  const stateFns = new Set()
  const frameFns = new Set()
  const s = {
    state: 'open',
    log: [],
    watchState: (fn) => (stateFns.add(fn), () => stateFns.delete(fn)),
    listen: (fn) => (frameFns.add(fn), () => frameFns.delete(fn)),
    set(state) {
      s.state = state
      for (const fn of [...stateFns]) fn(state)
    },
    frame: (f) => [...frameFns].forEach((fn) => fn(f)),
    reopen() {
      s.log.push('reopen')
      s.set('connecting')
    },
    close() {
      s.log.push('close')
      s.set('closed')
    },
    send(c) {
      s.log.push(c.type)
      return Promise.resolve(null)
    },
  }
  return s
}

function fakeReach(up = true) {
  const fns = new Set()
  const r = {
    up,
    probes: 0,
    check: async () => (r.probes++, r.up),
    subscribe: (fn) => (fns.add(fn), fn(r.up), () => fns.delete(fn)),
    set(v) {
      r.up = v
      for (const fn of [...fns]) fn(v)
    },
  }
  return r
}

test('backoff: 500 ms doubling to 10 s', () => {
  assert.deepEqual([0, 1, 2, 3, 4, 5, 6].map(backoff), [500, 1000, 2000, 4000, 8000, BACKOFF_MAX_MS, BACKOFF_MAX_MS])
})

test('an unasked close: wait, probe, then reopen; open resets the backoff', async () => {
  const clock = createManualClock()
  const socket = fakeSocket()
  const reach = fakeReach(true)
  const c = createConnection({ socket, reachability: reach, clock })
  socket.set('closed')
  assert.equal(c.phase, 'reconnecting')
  clock.advance(499)
  await flush()
  assert.deepEqual(socket.log, [])
  clock.advance(1)
  await flush()
  assert.equal(reach.probes, 1, 'probed before reopening')
  assert.deepEqual(socket.log, ['reopen'])
  socket.set('closed') // failed again: the next wait is longer
  clock.advance(999)
  await flush()
  assert.deepEqual(socket.log, ['reopen'])
  clock.advance(1)
  await flush()
  assert.deepEqual(socket.log, ['reopen', 'reopen'])
  socket.set('open')
  assert.equal(c.phase, 'open')
  socket.set('closed')
  clock.advance(500)
  await flush()
  assert.deepEqual(socket.log, ['reopen', 'reopen', 'reopen'], 'back to 500 ms after an open')
})

test('hub unreachable: nothing is reopened until reachability returns, then at once', async () => {
  const clock = createManualClock()
  const socket = fakeSocket()
  const reach = fakeReach(false)
  const c = createConnection({ socket, reachability: reach, clock })
  socket.set('closed')
  clock.advance(500)
  await flush()
  assert.equal(c.phase, 'unreachable')
  clock.advance(60_000)
  await flush()
  assert.deepEqual(socket.log, [])
  reach.set(true)
  await flush()
  assert.equal(reach.probes, 2, 'probed again before the reopen')
  assert.deepEqual(socket.log, ['reopen'])
})

test('wake: a closed socket reconnects at once; an open one is pinged and replaced if silent', async () => {
  const clock = createManualClock()
  const socket = fakeSocket()
  const reach = fakeReach(true)
  const c = createConnection({ socket, reachability: reach, clock })
  c.wake()
  assert.deepEqual(socket.log, ['ping'])
  socket.frame({ type: 'pong' })
  clock.advance(PING_TIMEOUT_MS)
  await flush()
  assert.deepEqual(socket.log, ['ping'], 'answered: left alone')
  c.wake()
  clock.advance(PING_TIMEOUT_MS)
  await flush()
  assert.deepEqual(socket.log, ['ping', 'ping', 'close', 'reopen'], 'silent: replaced without waiting')
  socket.set('closed')
  c.wake()
  await flush()
  assert.equal(socket.log.at(-1), 'reopen')
})

test('a close the page asked for (dispose) schedules nothing', async () => {
  const clock = createManualClock()
  const socket = fakeSocket()
  const c = createConnection({ socket, reachability: fakeReach(true), clock })
  c.dispose()
  socket.set('closed')
  clock.advance(20_000)
  await flush()
  assert.deepEqual(socket.log, [])
})

test('refresh: close and reopen at once (a new hello), without backoff', async () => {
  const clock = createManualClock()
  const socket = fakeSocket()
  const reach = fakeReach(true)
  const c = createConnection({ socket, reachability: reach, clock })
  c.refresh()
  await flush()
  assert.deepEqual(socket.log, ['close', 'reopen'])
  clock.advance(9000)
  await flush()
  assert.deepEqual(socket.log, ['close', 'reopen'], 'a live handshake is left alone')
  socket.set('open')
  clock.advance(20_000)
  await flush()
  assert.deepEqual(socket.log, ['close', 'reopen'], 'no second reopen from the close')
})

test('a fast route shortens a silent wake, repeated wake events preserve one handshake', async () => {
  const clock = createManualClock()
  const socket = fakeSocket()
  const c = createConnection({ socket, reachability: fakeReach(), clock })
  c.wake()
  c.wake()
  await flush()
  clock.advance(1000)
  await flush()
  assert.deepEqual(socket.log, ['ping', 'close', 'reopen'])
  c.wake()
  c.reconnectNow()
  await flush()
  assert.equal(socket.log.length, 3)
  clock.advance(10_000)
  clock.advance(1000)
  await flush()
  assert.deepEqual(socket.log.slice(3), ['close', 'reopen'])
  socket.set('open')
  clock.advance(20_000)
  assert.equal(c.phase, 'open')
})

test('a slow route keeps the full ping allowance and concurrent probes reopen once', async () => {
  const clock = createManualClock()
  const socket = fakeSocket()
  const c = createConnection({ socket, reachability: fakeReach(), clock })
  c.wake()
  clock.advance(600)
  await flush()
  clock.advance(1000)
  socket.frame({ type: 'pong' })
  clock.advance(2000)
  assert.deepEqual(socket.log, ['ping'])
  socket.set('closed')
  c.wake()
  c.wake()
  await flush()
  assert.deepEqual(socket.log, ['ping', 'reopen'])
})
