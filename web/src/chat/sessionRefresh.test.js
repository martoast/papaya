import { test } from 'node:test'
import assert from 'node:assert/strict'
import { refreshForSession } from './sessionRefresh.js'

function fakeConnection() {
  const fns = new Set()
  let caps = { approval: 'confirm' }
  const socket = {
    capabilities: () => caps,
    watchCapabilities: (fn) => (fns.add(fn), () => fns.delete(fn)),
    hello(next) {
      caps = next
      for (const fn of [...fns]) fn(caps)
    },
    get listeners() {
      return fns.size
    },
  }
  let refreshed = 0
  return { connection: { refresh: () => refreshed++ }, socket, get refreshed() { return refreshed } }
}

test('the first new hello answers, and every listener is gone after it', () => {
  const a = fakeConnection()
  const b = fakeConnection()
  const heard = []
  let count = null
  refreshForSession([a, b], { onCount: (n) => (count = n), onHello: (x) => heard.push(x) })
  assert.equal(count, 2)
  assert.deepEqual([a.refreshed, b.refreshed], [1, 1])
  // The old connection's capabilities clear, then the new hello comes.
  a.socket.hello({})
  a.socket.hello({ approval: 'here' })
  assert.deepEqual(heard, ['here'])
  assert.deepEqual([a.socket.listeners, b.socket.listeners], [0, 0], 'the other connection is not waited for any more')
  b.socket.hello({})
  b.socket.hello({ approval: 'paused' })
  assert.deepEqual(heard, ['here'], 'answered once')
})

test('repeated timeouts (cancel with no hello, as in an outage) leave no listeners behind', () => {
  const a = fakeConnection()
  const b = fakeConnection()
  for (let i = 0; i < 25; i++) {
    const cancel = refreshForSession([a, b], { onHello: () => assert.fail('no hello in an outage') })
    assert.deepEqual([a.socket.listeners, b.socket.listeners], [1, 1])
    cancel()
    assert.deepEqual([a.socket.listeners, b.socket.listeners], [0, 0], `after try ${i + 1}`)
  }
  // A hello arriving long after the attempts were cancelled reaches no one.
  a.socket.hello({})
  a.socket.hello({ approval: 'here' })
})

test('no connections: the count is zero and nothing is waited for', () => {
  let count = null
  const cancel = refreshForSession([], { onCount: (n) => (count = n) })
  assert.equal(count, 0)
  cancel()
})

test('a connection that is not open is asked to reconnect but not waited for', () => {
  const open = fakeConnection()
  const down = fakeConnection()
  down.socket.state = 'closed'
  let count = null
  const cancel = refreshForSession([open, down], { onCount: (n) => (count = n) })
  assert.equal(count, 1)
  assert.deepEqual([open.refreshed, down.refreshed], [1, 1])
  assert.deepEqual([open.socket.listeners, down.socket.listeners], [1, 0])
  cancel()
})
