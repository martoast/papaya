import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createSocket, isMutating, CommandError, ACK_TIMEOUT_MS } from './socket.js'
import { preopenChatSocket } from './earlySocket.js'
import { createManualClock } from './fakes/manualClock.js'

// A WebSocket stand-in the test drives by hand.
function fakeWebSocketClass() {
  const instances = []
  class FakeWebSocket {
    constructor(url) {
      this.url = url
      this.sent = []
      this.closed = false
      this.readyState = 0
      instances.push(this)
    }
    send(data) {
      this.sent.push(JSON.parse(data))
    }
    close() {
      this.closed = true
      this.readyState = 3
    }
    // test controls
    serverOpen() {
      this.readyState = 1
      this.onopen?.({})
    }
    serverSend(frame) {
      this.onmessage?.({ data: JSON.stringify(frame) })
    }
    serverClose() {
      this.readyState = 3
      this.onclose?.({ code: 1006 })
    }
  }
  return { FakeWebSocket, instances }
}

function setup(extra = {}) {
  const { FakeWebSocket, instances } = fakeWebSocketClass()
  const clock = createManualClock()
  const frames = []
  const states = []
  let n = 0
  const socket = createSocket({
    url: 'ws://test/ws/chat',
    WebSocketImpl: FakeWebSocket,
    clock,
    onFrame: (f) => frames.push(f),
    onState: (s) => states.push(s),
    newClientId: () => `id-${++n}`,
    ...extra,
  })
  return { socket, instances, clock, frames, states, ws: () => instances[instances.length - 1] }
}

const respond = { type: 'request.respond', requestId: 'q_1', decision: 'allow' }

test('isMutating matches the commands that need a clientId in wire.go', () => {
  for (const type of ['message.send', 'run.interrupt', 'request.respond', 'thread.set', 'queue.edit']) {
    assert.equal(isMutating({ type }), true, type)
  }
  for (const type of ['shell.subscribe', 'thread.subscribe', 'thread.unsubscribe', 'output.subscribe', 'output.unsubscribe', 'ping']) {
    assert.equal(isMutating({ type }), false, type)
  }
})

test('opens at once and reports connecting, then open', () => {
  const { socket, ws, states } = setup()
  assert.equal(socket.state, 'connecting')
  ws().serverOpen()
  assert.equal(socket.state, 'open')
  assert.deepEqual(states, ['connecting', 'open'])
})

test('a state-changing command gets a clientId and resolves with its ack', async () => {
  const { socket, ws, frames } = setup()
  ws().serverOpen()
  const done = socket.send(respond)
  assert.deepEqual(ws().sent, [{ ...respond, clientId: 'id-1' }])
  ws().serverSend({ type: 'ack', clientId: 'id-1', ok: true })
  const ack = await done
  assert.equal(ack.ok, true)
  assert.equal(frames.at(-1).type, 'ack', 'acks reach the frame listeners too')
  assert.deepEqual(socket.pendingCommands(), [])
})

test('a caller-supplied clientId is kept, for a deliberate manual retry', async () => {
  const { socket, ws } = setup()
  ws().serverOpen()
  const done = socket.send({ ...respond, clientId: 'retry-7' })
  assert.equal(ws().sent[0].clientId, 'retry-7')
  ws().serverSend({ type: 'ack', clientId: 'retry-7', ok: true })
  await done
})

test('ok:false rejects with the code and the error', async () => {
  const { socket, ws } = setup()
  ws().serverOpen()
  const done = socket.send(respond)
  ws().serverSend({ type: 'ack', clientId: 'id-1', ok: false, code: 'already_answered', error: 'answered already', by: 'someone' })
  await assert.rejects(done, (err) => {
    assert.ok(err instanceof CommandError)
    assert.equal(err.code, 'already_answered')
    assert.equal(err.message, 'answered already')
    assert.equal(err.ack.by, 'someone')
    return true
  })
})

test('an ack for another command does not settle this one', async () => {
  const { socket, ws, clock } = setup()
  ws().serverOpen()
  let settled = false
  socket.send(respond).then(() => (settled = true), () => (settled = true))
  ws().serverSend({ type: 'ack', clientId: 'someone-else', ok: true })
  await Promise.resolve()
  assert.equal(settled, false)
  assert.equal(socket.pendingCommands().length, 1)
  clock.runAll()
})

test('a timeout reports unknown, keeps the command pending and does not resend', async () => {
  const { socket, ws, clock, frames } = setup()
  ws().serverOpen()
  const done = socket.send(respond)
  clock.advance(ACK_TIMEOUT_MS - 1)
  assert.equal(socket.pendingCommands()[0].status, 'waiting')
  clock.advance(1)
  await assert.rejects(done, (err) => err.code === 'unknown' && err.clientId === 'id-1')
  assert.deepEqual(socket.pendingCommands(), [{ clientId: 'id-1', command: { ...respond, clientId: 'id-1' }, status: 'unknown' }])
  clock.advance(10 * ACK_TIMEOUT_MS)
  assert.equal(ws().sent.length, 1, 'never re-sent')

  // A late ack still reaches the listeners and clears the entry.
  ws().serverSend({ type: 'ack', clientId: 'id-1', ok: true })
  assert.equal(frames.at(-1).clientId, 'id-1')
  assert.deepEqual(socket.pendingCommands(), [])
})

test('forgetCommand drops an unknown command once reconciled, and only an unknown one', async () => {
  const { socket, ws, clock } = setup()
  ws().serverOpen()
  const a = socket.send(respond)
  clock.advance(ACK_TIMEOUT_MS)
  await assert.rejects(a)
  const b = socket.send({ ...respond, requestId: 'q_2' })
  socket.forgetCommand('id-1')
  socket.forgetCommand('id-2')
  assert.deepEqual(socket.pendingCommands().map((c) => c.clientId), ['id-2'])
  ws().serverSend({ type: 'ack', clientId: 'id-2', ok: true })
  await b
})

test('a command sent while not open is refused as offline and never written', async () => {
  const { socket, ws } = setup()
  await assert.rejects(socket.send(respond), (err) => err.code === 'offline')
  await assert.rejects(socket.send({ type: 'ping' }), (err) => err.code === 'offline')
  assert.equal(ws().sent.length, 0)
})

test('a socket that closes with a command waiting reports it unknown', async () => {
  const { socket, ws } = setup()
  ws().serverOpen()
  const done = socket.send(respond)
  ws().serverClose()
  assert.equal(socket.state, 'closed')
  await assert.rejects(done, (err) => err.code === 'unknown')
})

test('a second command with a clientId still waiting is refused', async () => {
  const { socket, ws, clock } = setup()
  ws().serverOpen()
  const first = socket.send({ ...respond, clientId: 'same' })
  await assert.rejects(socket.send({ ...respond, clientId: 'same' }), (err) => err.code === 'pending')
  assert.equal(ws().sent.length, 1)
  clock.advance(ACK_TIMEOUT_MS)
  await assert.rejects(first)
})

test('non-mutating commands carry no clientId and resolve at once', async () => {
  const { socket, ws } = setup()
  ws().serverOpen()
  assert.equal(await socket.send({ type: 'ping' }), null)
  assert.deepEqual(ws().sent, [{ type: 'ping' }])
})

test('subscriptions made before the socket opens are sent when it opens', () => {
  const { socket, ws } = setup()
  socket.subscribeShell()
  socket.subscribeThread('t_1')
  socket.subscribeThread('t_2', 41)
  assert.equal(ws().sent.length, 0)
  ws().serverOpen()
  assert.deepEqual(ws().sent, [
    { type: 'shell.subscribe' },
    { type: 'thread.subscribe', threadId: 't_1' },
    { type: 'thread.subscribe', threadId: 't_2', afterSeq: 41 },
  ])
})

test('unsubscribe is sent once and forgets the thread', () => {
  const { socket, ws } = setup()
  ws().serverOpen()
  socket.subscribeThread('t_1')
  socket.unsubscribeThread('t_1')
  socket.unsubscribeThread('t_1')
  assert.deepEqual(ws().sent, [
    { type: 'thread.subscribe', threadId: 't_1' },
    { type: 'thread.unsubscribe', threadId: 't_1' },
  ])
})

test('reopen opens a new socket and subscribes again with the current cursor', () => {
  const { socket, ws, instances, states } = setup()
  let seq = 3
  socket.subscribeThread('t_1', () => seq)
  ws().serverOpen()
  seq = 9
  socket.reopen()
  assert.equal(instances.length, 2)
  assert.equal(instances[0].closed, true)
  ws().serverOpen()
  assert.deepEqual(ws().sent, [{ type: 'thread.subscribe', threadId: 't_1', afterSeq: 9 }])
  assert.deepEqual(states, ['connecting', 'open', 'closed', 'connecting', 'open'])
})

test('close does not reconnect, and frames from a replaced socket are ignored', () => {
  const { socket, ws, instances, frames } = setup()
  ws().serverOpen()
  const old = instances[0]
  socket.close()
  assert.equal(socket.state, 'closed')
  old.onmessage?.({ data: JSON.stringify({ type: 'pong' }) })
  assert.equal(frames.length, 0)
  assert.equal(instances.length, 1)
})

test('frames that are not JSON objects with a type are dropped', () => {
  const { ws, frames } = setup()
  ws().serverOpen()
  ws().onmessage({ data: 'not json' })
  ws().onmessage({ data: '42' })
  ws().onmessage({ data: '{"no":"type"}' })
  ws().serverSend({ type: 'pong' })
  assert.deepEqual(frames, [{ type: 'pong' }])
})

test('listen and watchState add listeners that can be removed', () => {
  const { socket, ws } = setup()
  const seen = []
  const states = []
  const unlisten = socket.listen((f) => seen.push(f.type))
  const unwatch = socket.watchState((s) => states.push(s))
  ws().serverOpen()
  ws().serverSend({ type: 'pong' })
  unlisten()
  unwatch()
  ws().serverSend({ type: 'pong' })
  socket.close()
  assert.deepEqual(seen, ['pong'])
  assert.deepEqual(states, ['open'])
})

test('adopting an already-open preopenChatSocket replays buffered frames in FIFO order without duplicate subscribes', async () => {
  const { FakeWebSocket, instances } = fakeWebSocketClass()
  const early = preopenChatSocket({ url: 'ws://test/ws/chat', selectedThreadId: 't_1', WebSocketImpl: FakeWebSocket })
  assert.equal(instances.length, 1)
  const raw = instances[0]
  raw.serverOpen()
  assert.deepEqual(raw.sent, [
    { type: 'shell.subscribe' },
    { type: 'thread.subscribe', threadId: 't_1' },
  ])
  raw.serverSend({ type: 'hello', capabilities: { models: ['opus'] } })
  raw.serverSend({ type: 'shell.snapshot', seq: 1, threads: [] })

  const frames = []
  const socket = createSocket({ url: 'ws://test/ws/chat', WebSocketImpl: FakeWebSocket, early })
  assert.equal(instances.length, 1)
  assert.equal(socket.state, 'open')
  socket.listen((f) => frames.push(f.type))
  socket.subscribeShell()
  socket.subscribeThread('t_1')
  // Already sent on early open: no duplicate subscribe frames written.
  assert.equal(raw.sent.length, 2)
  // A live frame arriving before the microtask drains must stay strictly after buffered frames.
  raw.serverSend({ type: 'thread.snapshot', threadId: 't_1', seq: 2 })
  await Promise.resolve()
  assert.deepEqual(frames, ['hello', 'shell.snapshot', 'thread.snapshot'])
  assert.deepEqual(socket.models(), ['opus'])
  socket.close()
})

test('adopting a still-connecting preopenChatSocket hands off onopen cleanly; closed early falls back to open()', () => {
  const { FakeWebSocket, instances } = fakeWebSocketClass()
  const earlyConnecting = preopenChatSocket({ url: 'ws://test/ws/chat', selectedThreadId: 't_1', WebSocketImpl: FakeWebSocket })
  const s1 = createSocket({ url: 'ws://test/ws/chat', WebSocketImpl: FakeWebSocket, early: earlyConnecting })
  assert.equal(instances.length, 1)
  assert.equal(s1.state, 'connecting')
  s1.subscribeShell()
  s1.subscribeThread('t_1')
  instances[0].serverOpen()
  assert.deepEqual(instances[0].sent, [
    { type: 'shell.subscribe' },
    { type: 'thread.subscribe', threadId: 't_1' },
  ])
  s1.close()

  const earlyClosed = preopenChatSocket({ url: 'ws://test/ws/chat', WebSocketImpl: FakeWebSocket })
  instances[1].serverClose()
  const s2 = createSocket({ url: 'ws://test/ws/chat', WebSocketImpl: FakeWebSocket, early: earlyClosed })
  assert.equal(instances.length, 3)
  assert.equal(s2.state, 'connecting')
  s2.close()
})
