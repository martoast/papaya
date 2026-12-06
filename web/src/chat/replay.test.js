// Every fixture, played through the mock socket into the store. The expected
// end states are written out by hand, so a broken fixture or a broken store
// shows up here. A new fixture must be added to the table.

import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, readdirSync } from 'node:fs'
import { createMockSocket } from './mockSocket.js'
import { createStore } from './store.js'
import { createManualClock } from './fakes/manualClock.js'

const dir = new URL('./fixtures/', import.meta.url)
const fixtureNames = readdirSync(dir).filter((f) => f.endsWith('.json')).sort()

const THREAD_FIXTURES = {
  '01-plain-answer.json': {
    status: 'idle',
    seq: 11,
    types: { assistant_message: 1, reasoning: 1, user_message: 1 },
    runs: { r_1: 'completed' },
    requests: {},
  },
  '02-tools-approval.json': {
    status: 'idle',
    seq: 25,
    types: {
      approval: 1,
      assistant_message: 2,
      checkpoint: 1,
      command: 2,
      file_change: 1,
      file_read: 1,
      search: 1,
      todo_list: 1,
      user_message: 1,
    },
    runs: { r_1: 'completed' },
    requests: { q_1: 'resolved' },
  },
  '03-question-plan.json': {
    status: 'waiting',
    seq: 12,
    types: { plan: 1, question: 1, user_message: 1 },
    runs: { r_1: 'running' },
    requests: { q_2: 'resolved', q_3: 'pending' },
  },
  '04-error-queue-steer-limit.json': {
    status: 'limited',
    seq: 20,
    types: { compaction: 1, error: 2, interrupt: 1, user_message: 3 },
    runs: { r_1: 'interrupted', r_2: 'failed' },
    requests: {},
  },
  '05-attachments-xss-agent-message.json': {
    status: 'idle',
    seq: 16,
    types: { assistant_message: 2, file_read: 2, tool: 2, user_message: 2 },
    runs: { r_1: 'completed', r_2: 'completed' },
    requests: {},
  },
  '06-long-stream.json': {
    status: 'idle',
    seq: 7,
    types: { assistant_message: 1, user_message: 1 },
    runs: { r_1: 'completed' },
    requests: {},
  },
  '08-composer.json': {
    status: 'idle',
    seq: 23,
    types: { assistant_message: 2, command: 1, interrupt: 1, user_message: 2 },
    runs: { r_1: 'interrupted', r_2: 'completed' },
    requests: {},
  },
  '13-not-sent.json': {
    status: 'idle',
    seq: 17,
    types: { approval: 1, assistant_message: 1, notice: 2, user_message: 2 },
    runs: { r_1: 'completed', r_2: 'cancelled' },
    requests: { a_1: 'undeliverable' },
  },
  '12-force-stop.json': {
    status: 'idle',
    seq: 39,
    types: { command: 3, interrupt: 7, notice: 2, user_message: 3 },
    runs: { r_1: 'interrupted', r_2: 'interrupted', r_3: 'interrupted' },
    requests: {},
  },
  '15-queue-edit.json': {
    status: 'running',
    seq: 16,
    types: { command: 1, user_message: 3 },
    runs: { r_1: 'running', r_2: 'cancelled', r_3: 'queued' },
    requests: {},
  },
  '17-proof-media.json': {
    status: 'idle',
    seq: 1,
    types: { assistant_message: 1, command: 1, media: 2, tool: 2, user_message: 1 },
    runs: { r_1: 'completed' },
    requests: {},
  },
  '16-handoff.json': {
    status: 'idle',
    seq: 8,
    types: { assistant_message: 3, handoff: 2, user_message: 3 },
    runs: { r_1: 'completed', r_2: 'completed', r_3: 'completed' },
    requests: {},
  },
  '14-undisclosed-thinking.json': {
    status: 'idle',
    seq: 6,
    types: { assistant_message: 1, user_message: 1 },
    runs: { r_1: 'completed' },
    requests: {},
  },
  '09-hostile-markdown.json': {
    status: 'idle',
    seq: 6,
    types: { assistant_message: 1, user_message: 1 },
    runs: { r_1: 'completed' },
    requests: {},
  },
  '10-requests.json': {
    status: 'idle',
    seq: 41,
    types: { approval: 4, assistant_message: 1, plan: 1, question: 1, user_message: 1 },
    runs: { r_1: 'completed' },
    requests: { a_1: 'resolved', a_2: 'cancelled', a_3: 'resolved', q_4: 'resolved', p_5: 'resolved', a_6: 'undeliverable' },
  },
  '11-sidebar.json': {
    status: 'idle',
    seq: 6,
    types: { assistant_message: 1, user_message: 1 },
    runs: { 't_robin:r1': 'completed' },
    requests: {},
  },
  '07-more-items.json': {
    status: 'idle',
    seq: 15,
    types: { assistant_message: 1, file_read: 1, notice: 1, search: 1, subagent: 1, user_message: 1, web: 2 },
    runs: { r_1: 'completed' },
    requests: {},
  },
}

const flush = () => new Promise((resolve) => setImmediate(resolve))

async function replay(name, onApplied = () => {}) {
  const fixture = JSON.parse(readFileSync(new URL(name, dir), 'utf8'))
  const clock = createManualClock()
  const store = createStore()
  const apply = (frame) => {
    store.apply(frame)
    onApplied(frame, store)
  }
  const mock = createMockSocket({ fixture, clock, onFrame: apply })
  const threadId = fixture.frames.find((f) => f.frame.threadId)?.frame.threadId
  if (threadId) mock.subscribeThread(threadId)
  else mock.subscribeShell()

  for (let guard = 0; !mock.finished && guard < 50; guard++) {
    clock.runAll()
    if (mock.waitingFor) {
      const { clientId, ...command } = mock.waitingFor
      const ack = mock.send(command)
      clock.runAll()
      await ack
    }
    await flush()
  }
  clock.runAll()
  assert.equal(mock.finished, true, `${name} played to the end`)
  assert.deepEqual(mock.mismatches, [], `${name} had no mismatches`)
  return { store, threadId }
}

const countByType = (entries) => {
  const out = {}
  for (const e of entries) out[e.type] = (out[e.type] ?? 0) + 1
  return Object.fromEntries(Object.entries(out).sort(([a], [b]) => (a < b ? -1 : 1)))
}

test('every fixture has an expected end state here', () => {
  const covered = ['00-shell.json', ...Object.keys(THREAD_FIXTURES)].sort()
  assert.deepEqual(fixtureNames, covered)
})

test('00-shell: the thread list ends with the live update applied', async () => {
  const { store } = await replay('00-shell.json')
  const shell = store.selectShell()
  assert.equal(shell.seq, 11)
  assert.equal(shell.threads.length, 5)
  assert.equal(shell.machines.length, 3)
  const first = shell.threads.find((t) => t.id === 't_demo1')
  assert.equal(first.status, 'idle')
  assert.equal(first.lastLine, 'All 42 tests pass.')
  assert.deepEqual(
    shell.threads.map((t) => t.status),
    ['idle', 'waiting', 'idle', 'limited', 'failed'],
  )
})

for (const [name, want] of Object.entries(THREAD_FIXTURES)) {
  test(`${name}: final status, seq, items by type, runs and requests`, async () => {
    const { store, threadId } = await replay(name)
    const state = store.selectThreadState(threadId)
    assert.equal(state.thread.status, want.status)
    assert.equal(state.seq, want.seq)
    assert.equal(state.synced, true)
    assert.deepEqual(state.overlays, {})
    assert.deepEqual(countByType(store.selectTimeline(threadId)), want.types)
    assert.deepEqual(Object.fromEntries(state.runs.map((r) => [r.id, r.status])), want.runs)
    assert.deepEqual(Object.fromEntries(state.requests.map((r) => [r.id, r.status])), want.requests)
    // Order holds: (pos, id) ascending.
    const items = state.items
    for (let i = 1; i < items.length; i++) {
      const a = items[i - 1]
      const b = items[i]
      assert.ok(a.pos < b.pos || (a.pos === b.pos && a.id < b.id), `${name}: ${a.id} before ${b.id}`)
    }
  })
}

test('01-plain-answer: the final assistant text is the committed one', async () => {
  const { store, threadId } = await replay('01-plain-answer.json')
  const answer = store.selectTimeline(threadId).find((e) => e.type === 'assistant_message')
  assert.equal(answer.status, 'completed')
  assert.equal(answer.payload.final, true)
  assert.ok(answer.payload.text.endsWith('See `deploy/deploy.sh:41`.\n'))
})

// Streaming text travels as thread.stream frames (no seq) and shows as an
// overlay entry until the committed item replaces it (12 R2).
for (const name of ['01-plain-answer.json', '02-tools-approval.json', '05-attachments-xss-agent-message.json', '06-long-stream.json', '07-more-items.json']) {
  test(`${name}: thread.stream frames show as overlays, then the committed item replaces them`, async () => {
    const seen = []
    const { store, threadId } = await replay(name, (frame, s) => {
      if (frame.type !== 'thread.stream') return
      const entry = s.selectTimeline(frame.threadId).find((e) => e.id === frame.itemId)
      seen.push({ overlay: entry?.overlay === true, text: entry?.payload.text === frame.text, seq: 'seq' in frame })
    })
    assert.ok(seen.length > 0, `${name} has stream frames`)
    for (const s of seen) assert.deepEqual(s, { overlay: true, text: true, seq: false })
    assert.ok(store.selectTimeline(threadId).every((e) => !e.overlay))
  })
}
