import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createOutbox, sendErrorText } from './outbox.js'
import { createDrafts } from './drafts.js'
import { CommandError } from '../socket.js'
import { createStore } from '../store.js'

const tick = () => new Promise((r) => setImmediate(r))

function fakeSocket() {
  const sent = []
  const forgotten = []
  return {
    sent,
    forgotten,
    send(command) {
      return new Promise((resolve, reject) => sent.push({ command, resolve, reject }))
    },
    forgetCommand: (id) => forgotten.push(id),
  }
}

function setup() {
  const socket = fakeSocket()
  const store = createStore()
  store.apply({ type: 'thread.snapshot', threadId: 't', seq: 0, thread: { id: 't' }, runs: [], items: [], requests: [] })
  const refused = []
  let n = 0
  const outbox = createOutbox({ socket, store, onRefused: (...a) => refused.push(a), newClientId: () => `c${++n}` })
  return { socket, store, outbox, refused }
}

test('a send shows at once, with clientId and mode auto', () => {
  const { socket, outbox } = setup()
  outbox.send('t', 'hello')
  assert.deepEqual(outbox.list('t').map((e) => [e.clientId, e.status, e.text]), [['c1', 'sending', 'hello']])
  assert.deepEqual(socket.sent[0].command, { type: 'message.send', clientId: 'c1', threadId: 't', text: 'hello', mode: 'auto' })
})

test('ok: the entry stays until the committed item arrives, then goes', async () => {
  const { socket, store, outbox } = setup()
  outbox.send('t', 'hello')
  socket.sent[0].resolve({ type: 'ack', clientId: 'c1', ok: true, itemId: 'u1' })
  await tick()
  assert.equal(outbox.list('t')[0].status, 'sent')
  store.apply({ type: 'thread.event', threadId: 't', seq: 1, event: { kind: 'item', payload: { id: 'u1', pos: 1, type: 'user_message', payload: { text: 'hello' } } } })
  assert.deepEqual(outbox.list('t'), [])
})

test('ok after the item already arrived: gone at once', async () => {
  const { socket, store, outbox } = setup()
  outbox.send('t', 'hello')
  store.apply({ type: 'thread.event', threadId: 't', seq: 1, event: { kind: 'item', payload: { id: 'u1', pos: 1, type: 'user_message', payload: {} } } })
  socket.sent[0].resolve({ type: 'ack', clientId: 'c1', ok: true, itemId: 'u1' })
  await tick()
  assert.deepEqual(outbox.list('t'), [])
})

test('a refusal removes the entry and gives the text back with the reason', async () => {
  const { socket, outbox, refused } = setup()
  outbox.send('t', 'hello')
  socket.sent[0].reject(new CommandError('busy', 'busy', { ack: { error: 'The machine is busy.' } }))
  await tick()
  assert.deepEqual(outbox.list('t'), [])
  assert.deepEqual(refused, [['t', 'hello', 'Not sent: The machine is busy.']])
})

test('offline gives the text back with the offline words', async () => {
  const { socket, outbox, refused } = setup()
  outbox.send('t', 'hello')
  socket.sent[0].reject(new CommandError('offline', 'offline'))
  await tick()
  assert.equal(refused[0][2], 'Not connected: message not sent. Try again once it is connected.')
})

test('unknown keeps the entry; a retry uses the same clientId; dismiss gives the text back', async () => {
  const { socket, outbox, refused } = setup()
  outbox.send('t', 'hello')
  socket.sent[0].reject(new CommandError('unknown', 'unknown'))
  await tick()
  assert.equal(outbox.list('t')[0].status, 'unknown')
  outbox.retry('t', 'c1')
  assert.equal(socket.sent[1].command.clientId, 'c1')
  assert.deepEqual(socket.forgotten, ['c1'])
  assert.equal(outbox.list('t')[0].status, 'sending')
  socket.sent[1].reject(new CommandError('unknown', 'unknown'))
  await tick()
  outbox.dismiss('t', 'c1')
  assert.deepEqual(outbox.list('t'), [])
  assert.deepEqual(refused, [['t', 'hello', '']])
})

test('error words', () => {
  assert.match(sendErrorText({ code: 'unknown' }), /cannot be sent twice/)
  assert.equal(sendErrorText({ code: 'invalid', ack: { error: 'Too long.' } }), 'Not sent: Too long.')
})

function memoryStorage() {
  const m = new Map()
  return { m, getItem: (k) => m.get(k) ?? null, setItem: (k, v) => m.set(k, String(v)), removeItem: (k) => m.delete(k) }
}
const instant = { setTimeout: (fn) => (fn(), 0), clearTimeout: () => {} }

test('drafts survive a reload, per thread', () => {
  const storage = memoryStorage()
  const a = createDrafts({ storage, timers: instant })
  a.set('t1', 'half a thought')
  a.set('t2', 'other')
  const b = createDrafts({ storage, timers: instant })
  assert.equal(b.get('t1'), 'half a thought')
  assert.equal(b.get('t2'), 'other')
  b.clear('t1')
  assert.equal(createDrafts({ storage, timers: instant }).get('t1'), '')
})

test('returned text goes in front of what was typed since, and listeners hear it', () => {
  const d = createDrafts({ storage: memoryStorage(), timers: instant })
  const heard = []
  d.subscribe('t', (text, reason) => heard.push([text, reason]))
  d.set('t', 'typed since')
  d.restore('t', 'the refused message', 'Not sent: busy')
  assert.equal(d.get('t'), 'the refused message\n\ntyped since')
  assert.deepEqual(heard, [['the refused message\n\ntyped since', 'Not sent: busy']])
})

test('drafts work without storage, and with storage that throws', () => {
  const none = createDrafts({ storage: null, timers: instant })
  none.set('t', 'x')
  assert.equal(none.get('t'), 'x')
  const throwing = { getItem() { throw new Error('no') }, setItem() { throw new Error('no') }, removeItem() { throw new Error('no') } }
  const d = createDrafts({ storage: throwing, timers: instant })
  d.set('t', 'y')
  assert.equal(d.get('t'), 'y')
})

test('an ack without an item id: the entry waits for a new committed message with its text', async () => {
  const { socket, store, outbox } = setup()
  store.apply({ type: 'thread.event', threadId: 't', seq: 1, event: { kind: 'item', payload: { id: 'old', pos: 1, type: 'user_message', payload: { text: 'hello' } } } })
  outbox.send('t', 'hello')
  socket.sent[0].resolve({ type: 'ack', clientId: 'c1', ok: true })
  await tick()
  assert.equal(outbox.list('t').length, 1, 'an older message with the same text does not count')
  store.apply({ type: 'thread.event', threadId: 't', seq: 2, event: { kind: 'item', payload: { id: 'new', pos: 2, type: 'user_message', payload: { text: 'hello' } } } })
  assert.deepEqual(outbox.list('t'), [])
})
