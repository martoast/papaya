import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createOutbox, sendErrorText } from './outbox.js'
import { createDrafts } from './drafts.js'
import { CommandError } from '../socket.js'
import { createStore } from '../store.js'

const tick = () => new Promise((r) => setImmediate(r))

function fakeSocket({ caps = [] } = {}) {
  const sent = []
  const statuses = []
  const forgotten = []
  const frameFns = new Set()
  const stateFns = new Set()
  const s = {
    sent,
    statuses,
    forgotten,
    state: 'open',
    send(command) {
      return new Promise((resolve, reject) => sent.push({ command, resolve, reject }))
    },
    status(clientId) {
      return new Promise((resolve, reject) => statuses.push({ clientId, resolve, reject }))
    },
    can: (name) => caps.includes(name),
    forgetCommand: (id) => forgotten.push(id),
    listen: (fn) => (frameFns.add(fn), () => frameFns.delete(fn)),
    watchState: (fn) => (stateFns.add(fn), () => stateFns.delete(fn)),
    frame: (f) => [...frameFns].forEach((fn) => fn(f)),
    setState(v) {
      s.state = v
      ;[...stateFns].forEach((fn) => fn(v))
    },
  }
  return s
}

function setup({ caps = [], storage = null } = {}) {
  const socket = fakeSocket({ caps })
  const store = createStore()
  store.apply({ type: 'thread.snapshot', threadId: 't', seq: 0, thread: { id: 't' }, runs: [], items: [], requests: [] })
  const refused = []
  let n = 0
  const outbox = createOutbox({ socket, store, storage, onRefused: (...a) => refused.push(a), newClientId: () => `c${++n}` })
  return { socket, store, outbox, refused }
}
const statusOf = (outbox) => outbox.list('t').map((e) => e.status)
const unknownErr = () => new CommandError('unknown', 'no answer')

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
  assert.deepEqual(statusOf(outbox), ['sent'])
  store.apply({ type: 'thread.event', threadId: 't', seq: 1, event: { kind: 'item', payload: { id: 'u1', pos: 1, type: 'user_message', payload: { text: 'hello' } } } })
  assert.deepEqual(outbox.list('t'), [])
})

// Sol on home-ed28b3a: a sent attempt whose item is already in the store is
// pruned in the same moment as its ack; its outcome stays readable, so
// nothing reads its going as a refusal.
test('the outcome of an attempt is kept after its entry goes: sent, refused', async () => {
  const { socket, store, outbox } = setup()
  outbox.send('t', 'hello')
  store.apply({ type: 'thread.event', threadId: 't', seq: 1, event: { kind: 'item', payload: { id: 'u1', pos: 1, type: 'user_message', payload: { text: 'hello' } } } })
  assert.equal(outbox.outcome('c1'), '', 'not ended yet')
  socket.sent[0].resolve({ type: 'ack', clientId: 'c1', ok: true, itemId: 'u1' })
  await tick()
  assert.deepEqual(outbox.list('t'), [], 'pruned at once: its item was there before the ack')
  assert.equal(outbox.outcome('c1'), 'sent')
  outbox.send('t', 'again')
  socket.sent[1].resolve({ type: 'ack', clientId: 'c2', ok: false, code: 'forbidden', error: 'no' })
  await tick()
  assert.equal(outbox.outcome('c2'), 'refused')
})

test('an ack without an item id: the entry waits for a new committed message with its text', async () => {
  const { socket, store, outbox } = setup()
  store.apply({ type: 'thread.event', threadId: 't', seq: 1, event: { kind: 'item', payload: { id: 'old', pos: 1, type: 'user_message', payload: { text: 'hello' } } } })
  outbox.send('t', 'hello')
  socket.sent[0].resolve({ type: 'ack', clientId: 'c1', ok: true })
  await tick()
  assert.equal(outbox.list('t').length, 1)
  store.apply({ type: 'thread.event', threadId: 't', seq: 2, event: { kind: 'item', payload: { id: 'new', pos: 2, type: 'user_message', payload: { text: 'hello' } } } })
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

test('without command.status: an unknown attempt stays, is never resent, and only a copy can be kept', async () => {
  const { socket, outbox, refused } = setup()
  outbox.send('t', 'hello')
  socket.sent[0].reject(unknownErr())
  await tick()
  assert.deepEqual(statusOf(outbox), ['unknown'])
  assert.equal(socket.statuses.length, 0, 'no capability: nothing asked')
  socket.setState('closed')
  socket.setState('open')
  assert.equal(socket.sent.length, 1, 'never sent again')
  outbox.keepCopy('t', 'c1')
  assert.deepEqual(refused, [['t', 'hello', '']])
  assert.deepEqual(statusOf(outbox), ['unknown'], 'the attempt stays visible')
  assert.equal(outbox.list('t')[0].copied, true)
})

test('a late ack settles an unknown attempt', async () => {
  const { socket, outbox } = setup()
  outbox.send('t', 'hello')
  socket.sent[0].reject(unknownErr())
  await tick()
  socket.frame({ type: 'ack', clientId: 'c1', ok: true, itemId: 'u1' })
  assert.deepEqual(statusOf(outbox), ['sent'])
})

test('command.status: applied, confirmed not applied, or no receipt (uncertain for good)', async () => {
  const { socket, outbox, refused } = setup({ caps: ['commandStatus'] })
  outbox.send('t', 'one')
  outbox.send('t', 'two')
  outbox.send('t', 'three')
  for (const s of socket.sent) s.reject(unknownErr())
  await tick()
  assert.deepEqual(statusOf(outbox), ['checking', 'checking', 'checking'])
  assert.deepEqual(socket.statuses.map((s) => s.clientId), ['c1', 'c2', 'c3'])
  socket.statuses[0].resolve({ state: 'found', ack: { type: 'ack', clientId: 'c1', ok: true, itemId: 'u1' } })
  socket.statuses[1].resolve({ state: 'found', ack: { type: 'ack', clientId: 'c2', ok: false, code: 'busy', error: 'The machine was busy.' } })
  socket.statuses[2].resolve({ state: 'none' })
  await tick()
  assert.deepEqual(statusOf(outbox), ['sent', 'uncertain'])
  assert.deepEqual(refused, [['t', 'two', 'Not sent: The machine was busy.']])
  assert.equal(socket.sent.length, 3, 'nothing was sent again')
})

test('command.status with no answer: still unknown, asked again on the next open', async () => {
  const { socket, outbox } = setup({ caps: ['commandStatus'] })
  outbox.send('t', 'one')
  socket.sent[0].reject(unknownErr())
  await tick()
  socket.statuses[0].reject(new CommandError('offline', 'closed'))
  await tick()
  assert.deepEqual(statusOf(outbox), ['unknown'])
  socket.setState('open')
  assert.equal(socket.statuses.length, 2)
})

test('unsettled attempts survive a reload with their client ids, and are asked about', async () => {
  const storage = memoryStorage()
  const first = setup({ storage })
  first.outbox.send('t', 'kept across reload')
  first.socket.sent[0].reject(unknownErr())
  await tick()
  const second = setup({ storage, caps: ['commandStatus'] })
  assert.deepEqual(second.outbox.list('t').map((e) => [e.clientId, e.text]), [['c1', 'kept across reload']])
  assert.deepEqual(second.socket.statuses.map((s) => s.clientId), ['c1'])
  second.socket.statuses[0].resolve({ state: 'found', ack: { type: 'ack', clientId: 'c1', ok: true, itemId: 'u1' } })
  await tick()
  assert.deepEqual(statusOf(second.outbox), ['sent'])
})

test('a closed thread drops its attempts; a late answer cannot bring them back; no send from it', async () => {
  const { socket, store, outbox } = setup()
  outbox.send('t', 'hello')
  socket.sent[0].reject(unknownErr())
  await tick()
  store.apply({ type: 'thread.closed', threadId: 't', code: 'forbidden' })
  outbox.dropThread('t')
  assert.deepEqual(outbox.list('t'), [])
  socket.frame({ type: 'ack', clientId: 'c1', ok: true, itemId: 'u1' })
  assert.deepEqual(outbox.list('t'), [])
  assert.equal(outbox.send('t', 'again'), null)
  assert.equal(socket.sent.length, 1)
})

test('error words', () => {
  assert.equal(sendErrorText({ code: 'invalid', ack: { error: 'Too long.' } }), 'Not sent: Too long.')
  assert.match(sendErrorText({ code: 'offline' }), /^Not connected/)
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

test('Send again and Edit exist only after command.status answered "no receipt"', async () => {
  const { socket, outbox, refused } = setup({ caps: ['commandStatus'] })
  outbox.send('t', 'one')
  outbox.send('t', 'two')
  socket.sent[0].reject(unknownErr())
  socket.sent[1].reject(unknownErr())
  await tick()
  // Still checking: neither action does anything.
  assert.equal(outbox.sendAgain('t', 'c1'), null)
  socket.statuses[0].resolve({ state: 'none' })
  socket.statuses[1].resolve({ state: 'none' })
  await tick()
  assert.deepEqual(statusOf(outbox), ['uncertain', 'uncertain'])
  const again = outbox.sendAgain('t', 'c1')
  assert.equal(again.clientId, 'c3', 'a new message with a new id')
  assert.equal(socket.sent.at(-1).command.text, 'one')
  outbox.edit('t', 'c2')
  assert.deepEqual(refused.at(-1), ['t', 'two', ''])
  assert.deepEqual(outbox.list('t').map((e) => e.clientId), ['c3'])
})

test('without commandStatus, Send again and Edit do nothing', async () => {
  const { socket, outbox } = setup()
  outbox.send('t', 'one')
  socket.sent[0].reject(unknownErr())
  await tick()
  assert.equal(outbox.sendAgain('t', 'c1'), null)
  outbox.edit('t', 'c1')
  assert.deepEqual(statusOf(outbox), ['unknown'])
})

test('a failed lookup is not a refusal: the attempt stays; a later real ack settles it', async () => {
  const { socket, outbox, refused } = setup({ caps: ['commandStatus'] })
  outbox.send('t', 'one')
  socket.sent[0].reject(unknownErr())
  await tick()
  socket.statuses[0].resolve({ state: 'error', error: 'store unreadable' })
  await tick()
  assert.deepEqual(statusOf(outbox), ['unknown'], 'nothing known: still unknown, not refused')
  assert.deepEqual(refused, [])
  socket.frame({ type: 'ack', clientId: 'c1', ok: true, itemId: 'u1' })
  assert.deepEqual(statusOf(outbox), ['sent'])
})

test('a real ack wins over a lookup answer, in either order', async () => {
  // The real ack first, then a stale "none".
  const a = setup({ caps: ['commandStatus'] })
  a.outbox.send('t', 'one')
  a.socket.sent[0].reject(unknownErr())
  await tick()
  a.socket.frame({ type: 'ack', clientId: 'c1', ok: true, itemId: 'u1' })
  a.socket.statuses[0].resolve({ state: 'none' })
  await tick()
  assert.deepEqual(statusOf(a.outbox), ['sent'])
  // "none" first, then the real ack.
  const b = setup({ caps: ['commandStatus'] })
  b.outbox.send('t', 'one')
  b.socket.sent[0].reject(unknownErr())
  await tick()
  b.socket.statuses[0].resolve({ state: 'none' })
  await tick()
  assert.deepEqual(statusOf(b.outbox), ['uncertain'])
  b.socket.frame({ type: 'ack', clientId: 'c1', ok: true, itemId: 'u1' })
  assert.deepEqual(statusOf(b.outbox), ['sent'])
})

const refs = [
  { id: 'att_1', name: 'a.png', mime: 'image/png', size: 1, kind: 'image' },
  { id: 'att_2', name: 'b.png', mime: 'image/png', size: 1, kind: 'image' },
]

test('a refused message gives its attachments back with the text; not_found/conflict mark them to upload again (the named ones, else all)', async () => {
  const { socket, outbox, refused } = setup()
  outbox.send('t', 'look', refs)
  assert.deepEqual(socket.sent[0].command.attachments, ['att_1', 'att_2'])
  socket.sent[0].reject(new CommandError('invalid', 'invalid', { ack: { error: 'Over the inline budget.' } }))
  await tick()
  assert.deepEqual(refused[0].slice(0, 2), ['t', 'look'])
  assert.deepEqual(refused[0][3], { attachments: refs, stale: [] }) // still on the hub: ready again
  outbox.send('t', 'look', refs)
  socket.sent[1].resolve({ type: 'ack', clientId: 'c2', ok: false, code: 'conflict', error: 'sent with another message', attachments: ['att_2'] })
  await tick()
  assert.deepEqual(refused[1][3], { attachments: refs, stale: ['att_2'] })
  outbox.send('t', 'look', refs)
  socket.sent[2].reject(new CommandError('not_found', 'not_found', { ack: { error: 'no such attachment' } }))
  await tick()
  assert.deepEqual(refused[2][3].stale, ['att_1', 'att_2'])
})

test('an accepted message hands its attachments over; an unsettled one keeps them across a reload', async () => {
  const storage = memoryStorage()
  const socket = fakeSocket()
  const store = createStore()
  store.apply({ type: 'thread.snapshot', threadId: 't', seq: 0, thread: { id: 't' }, runs: [], items: [], requests: [] })
  const accepted = []
  const outbox = createOutbox({ socket, store, storage, onRefused: () => {}, onAccepted: (t, e) => accepted.push(e.attachments), newClientId: () => 'c1' })
  outbox.send('t', 'a', refs)
  socket.sent[0].resolve({ type: 'ack', clientId: 'c1', ok: true, itemId: 'u1' })
  await tick()
  assert.deepEqual(accepted, [refs])
  outbox.send('t', 'b', [refs[0]])
  const again = createOutbox({ socket: fakeSocket(), store, storage, onRefused: () => {}, newClientId: () => 'c9' })
  assert.deepEqual(again.list('t')[0].attachments, [refs[0]])
})
