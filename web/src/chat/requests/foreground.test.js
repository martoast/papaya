import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createRequestsUi, ADVANCE_AFTER_MS } from './ui.js'
import { createForegroundForTest } from '../foreground.js'

// Sol (review of 54fc9b6, blocking 3): only the chat in front answers, with
// the authority it needs now; a chat leaving the front loses its pending
// auto-advance and keeps its pick for its return.

const tick = () => new Promise((r) => setImmediate(r))
function fake() {
  const sent = []
  return { sent, send(c) { return new Promise((resolve) => sent.push({ c, resolve })) }, forgetCommand() {} }
}
function fakeStore(pending) {
  return {
    selectThreadState: (id) => (pending[id] ? { closed: null } : null),
    selectRequest: (threadId, id) => (pending[threadId]?.includes(id) ? { status: 'pending' } : null),
  }
}
function fakeTimers() {
  const due = new Map()
  let n = 0
  return {
    setTimeout: (fn) => (due.set(++n, fn), n),
    clearTimeout: (id) => due.delete(id),
    run: () => {
      for (const [id, fn] of [...due]) {
        due.delete(id)
        fn()
      }
    },
    size: () => due.size,
  }
}
const question = (id, threadId) => ({ id, threadId, kind: 'question', payload: { questions: [{ question: 'Which?', options: [{ label: 'A' }, { label: 'B' }] }] } })
const approval = (id, threadId) => ({ id, threadId, kind: 'approval', payload: {} })

function setup({ may = true } = {}) {
  const fg = createForegroundForTest()
  const socket = fake()
  const timers = fakeTimers()
  let approve = may
  const ui = createRequestsUi({ socket, store: fakeStore({ t1: ['q1', 'a1'], t2: ['q2'] }), timers, isForeground: fg.isForeground, watchForeground: fg.watchForeground, mayApprove: () => approve, newClientId: () => 'c' })
  return { fg, socket, timers, ui, setMay: (v) => (approve = v) }
}
const responses = (socket) => socket.sent.filter((s) => s.c.type === 'request.respond')

test('the final pick, then another chat before the timer: no answer; the pick waits; one explicit answer after returning', async () => {
  const { fg, socket, timers, ui } = setup()
  fg.setForeground('t1')
  const q = question('q1', 't1')
  ui.pick(q, 0)
  assert.equal(timers.size(), 1)
  fg.setForeground('t2') // switched away before 250 ms
  assert.equal(timers.size(), 0, 'the auto-advance was cancelled on hide')
  timers.run()
  await tick()
  assert.equal(responses(socket).length, 0)
  assert.deepEqual(ui.question(q).picks['Which?'], ['A'], 'the unsent choice is kept')
  fg.setForeground('t1')
  await tick()
  assert.equal(responses(socket).length, 0, 'returning answers nothing by itself')
  ui.confirm(q) // Enter / the explicit answer
  await tick()
  assert.equal(responses(socket).length, 1)
  assert.deepEqual(responses(socket)[0].c.answers, { 'Which?': 'A' })
})

test('a timer already due when the chat is hidden answers nothing', async () => {
  const { fg, socket, timers, ui } = setup()
  fg.setForeground('t1')
  ui.pick(question('q1', 't1'), 1)
  // Hidden without a foreground change the watcher saw (e.g. the order of events): the timer itself checks.
  fg.setForegroundSilently(null)
  timers.run()
  await tick()
  assert.equal(responses(socket).length, 0)
})

test('Enter/Esc paths (decide, confirm, typeAnswer) from a chat not in front send nothing', async () => {
  const { fg, socket, ui } = setup()
  fg.setForeground('t2')
  assert.equal(await ui.decide(approval('a1', 't1'), 'allow'), false)
  assert.equal(await ui.decide(approval('a1', 't1'), 'deny', 'no'), false)
  assert.equal(await ui.typeAnswer(question('q1', 't1'), 'typed'), false)
  assert.equal(await ui.confirm(question('q1', 't1')), false)
  fg.setForeground(null) // a phone's home, or a terminal in front
  assert.equal(await ui.decide(approval('a1', 't1'), 'allow'), false)
  await tick()
  assert.equal(responses(socket).length, 0)
  fg.setForeground('t1')
  ui.decide(approval('a1', 't1'), 'allow')
  await tick()
  assert.equal(responses(socket).length, 1)
})

test('an approval needs the authority now: none (paused, another device) sends nothing; a question still may', async () => {
  const { fg, socket, ui, setMay } = setup({ may: false })
  fg.setForeground('t1')
  assert.equal(await ui.decide(approval('a1', 't1'), 'allow'), false)
  ui.typeAnswer(question('q1', 't1'), 'typed')
  await tick()
  assert.equal(responses(socket).length, 1)
  assert.equal(responses(socket)[0].c.requestId, 'q1')
  setMay(true)
  ui.decide(approval('a1', 't1'), 'allow')
  await tick()
  assert.equal(responses(socket).length, 2)
})

// Home (home/HomeView.jsx): a request card Home shows while it is in front
// answers as its chat would; any other chat's does not, and once Home
// leaves the front nothing it showed answers.
test('Home in front answers only the cards it shows', async () => {
  const fg = createForegroundForTest()
  const socket = fake()
  const ui = createRequestsUi({ socket, store: fakeStore({ t1: ['r1'], t2: ['r2'] }), isForeground: fg.isForeground, watchForeground: fg.watchForeground, newClientId: () => 'c' })
  fg.setHomeFront(['t1'])
  assert.equal(await Promise.race([ui.decide({ id: 'r2', threadId: 't2', kind: 'approval' }, 'allow'), tick().then(() => 'pending')]), false, 'a card Home does not show')
  ui.decide({ id: 'r1', threadId: 't1', kind: 'approval' }, 'allow')
  await tick()
  assert.equal(socket.sent.length, 1, 'the card Home shows answers')
  assert.equal(socket.sent[0].c.requestId, 'r1')
  fg.setHomeFront(null)
  assert.equal(fg.isForeground('t1'), false, 'Home left the front')
})
