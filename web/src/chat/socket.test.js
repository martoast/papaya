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

test('preopenChatSocket runs handshake+hello only, replays hello before sending subscriptions, and wipes buffered frames', async () => {
  const { FakeWebSocket, instances } = fakeWebSocketClass()
  const early = preopenChatSocket({ url: 'ws://test/ws/chat', WebSocketImpl: FakeWebSocket })
  assert.equal(instances.length, 1)
  const raw = instances[0]
  raw.serverOpen()
  // Security invariant: no protected subscriptions are sent before chat-on + live hello.
  assert.deepEqual(raw.sent, [])
  raw.serverSend({ type: 'hello', capabilities: { models: ['opus'] } })
  // Unsolicited notices/captions/snapshots arriving pre-adoption must be dropped, never buffered for replay.
  raw.serverSend({ type: 'voice.caption', text: 'unsolicited caption' })
  raw.serverSend({ type: 'conductor.notice', text: 'unsolicited notice' })
  raw.serverSend({ type: 'thread.snapshot', threadId: 't_1', seq: 1 })
  raw.serverSend({ type: 'providers', providers: [{ id: 'claude' }] })

  const frames = []
  const socket = createSocket({ url: 'ws://test/ws/chat', WebSocketImpl: FakeWebSocket, early })
  assert.equal(instances.length, 1)
  assert.equal(socket.state, 'open')
  // A second take() must return null (buffer already transferred and wiped).
  assert.equal(early.take(), null)
  socket.listen((f) => frames.push(f.type))
  socket.subscribeShell()
  socket.subscribeThread('t_1')
  // Subscriptions wait until buffered hello drains cleanly.
  assert.deepEqual(raw.sent, [])
  await Promise.resolve()
  assert.deepEqual(frames, ['hello', 'providers'])
  assert.deepEqual(socket.models(), ['opus'])
  assert.deepEqual(raw.sent, [
    { type: 'shell.subscribe' },
    { type: 'thread.subscribe', threadId: 't_1' },
  ])
  socket.close()
})

test('adopting a still-connecting preopenChatSocket waits for live hello before subscribing; closed early falls back to open()', () => {
  const { FakeWebSocket, instances } = fakeWebSocketClass()
  const earlyConnecting = preopenChatSocket({ url: 'ws://test/ws/chat', WebSocketImpl: FakeWebSocket })
  const s1 = createSocket({ url: 'ws://test/ws/chat', WebSocketImpl: FakeWebSocket, early: earlyConnecting })
  assert.equal(instances.length, 1)
  assert.equal(s1.state, 'connecting')
  s1.subscribeShell()
  s1.subscribeThread('t_1')
  instances[0].serverOpen()
  // Still awaiting live hello on the adopted socket.
  assert.deepEqual(instances[0].sent, [])
  instances[0].serverSend({ type: 'hello', capabilities: { models: ['sonnet'] } })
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

test('preopenChatSocket enforces lifetime cap, byte cap, and close() cleanup', () => {
  const { FakeWebSocket, instances } = fakeWebSocketClass()
  let scheduled = null
  const earlyTimeout = preopenChatSocket({
    url: 'ws://test/ws/chat',
    WebSocketImpl: FakeWebSocket,
    timeoutMs: 5000,
    setTimeoutImpl: (fn) => {
      scheduled = fn
      return 1
    },
    clearTimeoutImpl: () => {},
  })
  instances[0].serverOpen()
  instances[0].serverSend({ type: 'hello', capabilities: {} })
  assert.equal(typeof scheduled, 'function')
  scheduled()
  assert.equal(instances[0].closed, true)
  assert.equal(earlyTimeout.take(), null)

  const earlyCap = preopenChatSocket({
    url: 'ws://test/ws/chat',
    WebSocketImpl: FakeWebSocket,
    maxBytes: 32,
  })
  instances[1].serverOpen()
  instances[1].serverSend({ type: 'hello', capabilities: { padding: 'x'.repeat(64) } })
  assert.equal(instances[1].closed, true)
  assert.equal(earlyCap.take(), null)

  const earlyClose = preopenChatSocket({ url: 'ws://test/ws/chat', WebSocketImpl: FakeWebSocket })
  instances[2].serverOpen()
  instances[2].serverSend({ type: 'hello', capabilities: {} })
  earlyClose.close()
  assert.equal(instances[2].closed, true)
  assert.equal(earlyClose.take(), null)
})
