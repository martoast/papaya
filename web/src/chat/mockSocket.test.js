import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, readdirSync } from 'node:fs'
import { createMockSocket, commandMatches } from './mockSocket.js'
import { createManualClock } from './fakes/manualClock.js'

const dir = new URL('./fixtures/', import.meta.url)
const fixtureNames = readdirSync(dir).filter((f) => f.endsWith('.json')).sort()
const load = (name) => JSON.parse(readFileSync(new URL(name, dir), 'utf8'))

const frame = (at, f) => ({ at, frame: f })
const expectRespond = { type: 'request.respond', clientId: 'c9', requestId: 'q_1', decision: 'allow' }

// A small fixture: two frames, a wait for an approval, two more.
const tiny = {
  frames: [
    frame(0, { type: 'thread.snapshot', threadId: 't', seq: 0, thread: { id: 't' }, runs: [], items: [], requests: [] }),
    frame(100, { type: 'thread.synced', threadId: 't', seq: 0 }),
    frame(1000, { type: '_expect', command: expectRespond }),
    frame(1100, { type: 'thread.event', threadId: 't', seq: 1, event: { kind: 'thread', payload: { id: 't', status: 'running' } } }),
    frame(1500, { type: 'thread.event', threadId: 't', seq: 2, event: { kind: 'thread', payload: { id: 't', status: 'idle' } } }),
  ],
}

function play(fixture, options = {}) {
  const clock = createManualClock()
  const frames = []
  let n = 0
  const mock = createMockSocket({
    fixture,
    clock,
    onFrame: (f) => frames.push(f),
    newClientId: () => `page-${++n}`,
    ...options,
  })
  return { mock, clock, frames, types: () => frames.map((f) => f.type) }
}

// Lets promise callbacks (acks settling) run between clock steps.
const flush = () => new Promise((resolve) => setImmediate(resolve))

test('commandMatches compares every field except the clientId value', () => {
  assert.equal(commandMatches(expectRespond, { ...expectRespond, clientId: 'anything' }), true)
  assert.equal(commandMatches(expectRespond, { ...expectRespond, clientId: '' }), false)
  assert.equal(commandMatches(expectRespond, { ...expectRespond, clientId: 7 }), false)
  const { clientId, ...noId } = expectRespond
  assert.equal(commandMatches(expectRespond, noId), false, 'clientId is required when expected')
  assert.equal(commandMatches(expectRespond, { ...expectRespond, decision: 'deny' }), false)
  assert.equal(commandMatches(expectRespond, { ...expectRespond, feedback: 'extra' }), false, 'no extra fields')
  const { decision, ...missing } = expectRespond
  assert.equal(commandMatches(expectRespond, missing), false, 'no missing fields')
  assert.equal(commandMatches({ type: 'thread.subscribe', threadId: 't' }, { type: 'thread.subscribe', threadId: 't' }), true)
  assert.equal(commandMatches(expectRespond, null), false)
})

test('nothing plays until the page subscribes', () => {
  const { mock, clock, frames } = play(tiny)
  clock.runAll()
  assert.equal(mock.state, 'open')
  assert.equal(frames.length, 0)
  mock.subscribeThread('t')
  clock.runAll()
  assert.deepEqual(frames.map((f) => f.type), ['thread.snapshot', 'thread.synced'])
})

test('playback waits at _expect, acks the matching command and continues', async () => {
  const { mock, clock, types } = play(tiny)
  mock.subscribeThread('t')
  clock.runAll()
  assert.deepEqual(mock.waitingFor, expectRespond)
  assert.equal(mock.finished, false)
  clock.advance(60_000)
  assert.deepEqual(types(), ['thread.snapshot', 'thread.synced'], 'still waiting, however long')

  const { clientId, ...command } = expectRespond
  const answered = mock.send(command)
  clock.runAll()
  const ack = await answered
  assert.equal(ack.ok, true)
  assert.equal(ack.clientId, 'page-1')
  assert.deepEqual(types(), ['thread.snapshot', 'thread.synced', 'ack', 'thread.event', 'thread.event'])
  assert.equal(mock.finished, true)
  assert.equal(mock.waitingFor, null)
  assert.deepEqual(mock.mismatches, [])
  await mock.done
})

test('a wrong command is refused as invalid, recorded, and does not advance', async () => {
  const { mock, clock, types } = play(tiny)
  mock.subscribeThread('t')
  clock.runAll()
  const wrong = mock.send({ type: 'request.respond', requestId: 'q_1', decision: 'deny' })
  clock.runAll()
  await assert.rejects(wrong, (err) => err.code === 'invalid')
  assert.equal(mock.mismatches.length, 1)
  assert.deepEqual(mock.mismatches[0].expected, expectRespond)
  assert.equal(mock.mismatches[0].received.decision, 'deny')
  assert.deepEqual(mock.waitingFor, expectRespond)
  assert.equal(types().filter((t) => t === 'thread.event').length, 0)
})

test('a command without the expected fields does not advance', async () => {
  const { mock, clock } = play(tiny)
  mock.subscribeThread('t')
  clock.runAll()
  // Missing the decision.
  const partial = mock.send({ type: 'request.respond', requestId: 'q_1' })
  clock.runAll()
  await assert.rejects(partial, (err) => err.code === 'invalid')
  // Missing the clientId (only possible by bypassing the client).
  const { clientId, ...noId } = expectRespond
  mock.hubReceive(noId)
  clock.runAll()
  assert.equal(mock.mismatches.length, 2)
  assert.deepEqual(mock.waitingFor, expectRespond)
  assert.equal(mock.finished, false)
})

test('a state-changing command where nothing is expected is a mismatch', async () => {
  const { mock, clock } = play(tiny, { realtime: true })
  mock.subscribeThread('t')
  clock.advance(1)
  // Playback has not reached the _expect yet.
  assert.equal(mock.waitingFor, null)
  const early = mock.send({ type: 'run.interrupt', threadId: 't' })
  clock.advance(1)
  await assert.rejects(early, (err) => err.code === 'invalid')
  assert.equal(mock.mismatches[0].expected, null)
})

test('realtime honours at, and times after a wait count from the answer', async () => {
  const { mock, clock, types } = play(tiny, { realtime: true })
  mock.subscribeThread('t')
  clock.advance(1) // socket open + subscribe handled
  clock.advance(98)
  assert.deepEqual(types(), ['thread.snapshot'])
  clock.advance(2)
  assert.deepEqual(types(), ['thread.snapshot', 'thread.synced'])
  assert.deepEqual(mock.waitingFor, expectRespond)

  clock.advance(5000) // the person takes their time
  const { clientId, ...command } = expectRespond
  const answered = mock.send(command)
  clock.advance(1)
  await answered
  clock.advance(98)
  assert.equal(types().filter((t) => t === 'thread.event').length, 0)
  clock.advance(2) // 100 ms after the answer (1100 - 1000)
  assert.equal(types().filter((t) => t === 'thread.event').length, 1)
  clock.advance(400)
  assert.equal(types().filter((t) => t === 'thread.event').length, 2)
  assert.equal(mock.finished, true)
})

test('a ping is answered with a pong and is not a mismatch', async () => {
  const { mock, clock, types } = play(tiny)
  clock.runAll()
  await mock.send({ type: 'ping' })
  clock.runAll()
  assert.deepEqual(types(), ['pong'])
  assert.deepEqual(mock.mismatches, [])
})

test('closing pauses playback and reopening resumes it without losing a frame', () => {
  const { mock, clock, types } = play(tiny, { realtime: true })
  mock.subscribeThread('t')
  clock.advance(1)
  mock.close()
  clock.advance(5000)
  assert.deepEqual(types(), ['thread.snapshot'])
  mock.reopen()
  clock.runAll()
  // The page resubscribes on reopen and is answered "synced at your cursor"
  // (a resume), then playback goes on with the fixture's own frames.
  assert.deepEqual(types(), ['thread.snapshot', 'thread.synced', 'thread.synced'])
})

test('every fixture plays to the end when the expected commands are sent', async () => {
  assert.ok(fixtureNames.length >= 6, 'fixtures are found')
  for (const name of fixtureNames) {
    const fixture = load(name)
    const expects = fixture.frames.filter((f) => f.frame.type === '_expect').length
    const { mock, clock, frames } = play(fixture)
    if (name.startsWith('00-')) mock.subscribeShell()
    else mock.subscribeThread(fixture.frames[0].frame.threadId)

    let answered = 0
    for (let guard = 0; !mock.finished && guard < 50; guard++) {
      clock.runAll()
      if (mock.waitingFor) {
        const { clientId, ...command } = mock.waitingFor
        const ack = mock.send(command)
        clock.runAll()
        assert.equal((await ack).ok, true, `${name}: ack`)
        answered++
      }
      await flush()
    }
    clock.runAll()
    assert.equal(mock.finished, true, `${name}: finished`)
    assert.equal(answered, expects, `${name}: every _expect answered`)
    assert.deepEqual(mock.mismatches, [], `${name}: no mismatches`)
    const delivered = frames.filter((f) => f.type !== 'ack').length
    assert.equal(delivered, fixture.frames.length - expects, `${name}: every frame delivered`)
    await mock.done
  }
})

test('test controls: a refused command, a lost ack, and the receipt answering a retry', async () => {
  const fixture = {
    frames: [
      { at: 0, frame: { type: 'thread.snapshot', threadId: 't', seq: 0, thread: { id: 't' }, runs: [], items: [], requests: [] } },
      { at: 0, frame: { type: '_expect', command: { type: 'message.send', clientId: 'c1', threadId: 't', text: 'hi', mode: 'auto' } } },
      { at: 10, frame: { type: 'thread.synced', threadId: 't', seq: 0 } },
    ],
  }
  const clock = createManualClock()
  const mock = createMockSocket({ fixture, clock, ackTimeoutMs: 1000 })
  mock.subscribeThread('t')
  clock.runAll()
  const cmd = { type: 'message.send', threadId: 't', text: 'hi', mode: 'auto' }

  const settle = async (p) => {
    p?.catch(() => {}) // rejections are asserted below, after the clock runs
    for (let i = 0; i < 5; i++) {
      clock.runAll()
      await new Promise((r) => setImmediate(r))
    }
    return p
  }
  mock.refuseNext({ code: 'busy', error: 'Try again.' })
  await assert.rejects(settle(mock.send({ ...cmd })), (e) => e.code === 'busy')
  assert.ok(mock.waitingFor, 'a refused command does not advance playback')

  mock.loseNextAck({ applied: true })
  const lost = mock.send({ ...cmd, clientId: 'k1' })
  await assert.rejects(settle(lost), (e) => e.code === 'unknown')
  assert.equal(mock.waitingFor, null, 'applied: playback went on')

  // The manual retry with the same clientId gets the first result.
  mock.forgetCommand('k1')
  const ack = await settle(mock.send({ ...cmd, clientId: 'k1' }))
  assert.equal(ack.ok, true)
  assert.deepEqual(mock.mismatches, [])
})

test('hello: capabilities are false until it arrives, cleared on close, read again on the next connection', () => {
  const clock = createManualClock()
  const hello = { commandStatus: true, planMode: false, steer: false, queueEdit: false, attachments: false, approveHere: true, models: ['opus', 7] }
  const mock = createMockSocket({ fixture: { frames: [] }, clock, hello })
  const seen = []
  mock.watchCapabilities(() => seen.push(mock.can('approveHere')))
  assert.equal(mock.can('commandStatus'), false, 'nothing before the hello')
  clock.runAll()
  assert.equal(mock.can('commandStatus'), true)
  assert.equal(mock.can('planMode'), false)
  assert.deepEqual(mock.models(), ['opus'], 'only string aliases')
  mock.close()
  assert.equal(mock.can('approveHere'), false, 'a closed connection grants nothing')
  mock.setHello({ ...hello, approveHere: false }, { now: false })
  mock.reopen()
  clock.runAll()
  assert.equal(mock.can('commandStatus'), true)
  assert.equal(mock.can('approveHere'), false, 'the new connection has its own hello')
  assert.deepEqual(seen, [true, false, false])
})
