import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createResponder, respondErrorText } from './respond.js'
import { initQuestion, pick, type, answerFor, next, answers, isLast, canAdvance } from './question.js'
import { CommandError } from '../socket.js'

const tick = () => new Promise((r) => setImmediate(r))

test('error words: device, already answered, unknown, offline, other', () => {
  assert.equal(respondErrorText({ code: 'forbidden' }), 'Approve from your phone or another enrolled device.')
  assert.equal(respondErrorText({ code: 'forbidden' }, 'question'), 'Answer from your phone or another enrolled device.')
  assert.equal(respondErrorText({ code: 'already_answered', ack: { by: 'a teammate' } }), 'Already answered by a teammate.')
  assert.match(respondErrorText({ code: 'unknown' }), /will not be applied twice/)
  assert.match(respondErrorText({ code: 'offline' }), /^Not connected/)
  assert.equal(respondErrorText({ code: 'invalid', ack: { error: 'Bad decision.' } }), 'Not answered: Bad decision.')
})

function fake() {
  const sent = []
  return { sent, forgotten: [], send(c) { return new Promise((resolve, reject) => sent.push({ c, resolve, reject })) }, forgetCommand(id) { this.forgotten.push(id) } }
}

test('a respond sends the command with a clientId and tracks its phase', async () => {
  const socket = fake()
  let n = 0
  const r = createResponder({ socket, newClientId: () => `k${++n}` })
  r.respond('a_1', { decision: 'deny', feedback: 'no' })
  assert.deepEqual(socket.sent[0].c, { type: 'request.respond', requestId: 'a_1', decision: 'deny', feedback: 'no', clientId: 'k1' })
  assert.equal(r.state('a_1').phase, 'sending')
  // A second press while sending sends nothing.
  r.respond('a_1', { decision: 'deny', feedback: 'no' })
  assert.equal(socket.sent.length, 1)
  socket.sent[0].resolve({ ok: true })
  await tick()
  assert.equal(r.state('a_1').phase, 'sent')
  r.settle('a_1')
  assert.equal(r.state('a_1'), null)
})

test('forbidden is shown as the device rule; unknown retries with the same clientId', async () => {
  const socket = fake()
  let n = 0
  const r = createResponder({ socket, newClientId: () => `k${++n}` })
  r.respond('a_1', { decision: 'allow' })
  socket.sent[0].reject(new CommandError('forbidden', 'no'))
  await tick()
  assert.equal(r.state('a_1').error, 'Approve from your phone or another enrolled device.')
  r.respond('a_1', { decision: 'allow' })
  assert.equal(socket.sent[1].c.clientId, 'k2', 'a refused answer gets a new id')
  socket.sent[1].reject(new CommandError('unknown', 'lost'))
  await tick()
  r.respond('a_1', { decision: 'allow' })
  assert.equal(socket.sent[2].c.clientId, 'k2', 'the same answer after unknown reuses the id')
  assert.deepEqual(socket.forgotten, ['k2'])
  socket.sent[2].reject(new CommandError('unknown', 'lost'))
  await tick()
  assert.equal(await r.respond('a_1', { decision: 'deny' }), false, 'a different answer while unknown is refused')
  assert.equal(socket.sent.length, 3)
})

const Q = [
  { question: 'Manager?', options: [{ label: 'npm' }, { label: 'pnpm' }] },
  { question: 'Targets?', multiSelect: true, options: [{ label: 'linux' }, { label: 'mac' }, { label: 'win' }] },
]

test('a question: pick by index, multi toggles and joins, typed replaces picks', () => {
  let s = initQuestion(Q)
  assert.equal(canAdvance(s), false)
  s = pick(s, 1)
  assert.equal(answerFor(s), 'pnpm')
  s = pick(s, 0)
  assert.equal(answerFor(s), 'npm', 'single choice replaces')
  assert.equal(isLast(s), false)
  s = next(s)
  s = pick(s, 0)
  s = pick(s, 2)
  assert.equal(answerFor(s), 'linux, win')
  s = pick(s, 0)
  assert.equal(answerFor(s), 'win', 'multi toggles')
  s = type(s, '  all three  ')
  assert.equal(answerFor(s), 'all three')
  assert.deepEqual(answers(s), { 'Manager?': 'npm', 'Targets?': 'all three' })
  assert.equal(pick(s, 9), s, 'no such option: unchanged')
})

test('answers is null until every question is answered', () => {
  let s = initQuestion(Q)
  s = pick(s, 0)
  assert.equal(answers(s), null)
})

import { createRequestsUi, ADVANCE_AFTER_MS } from './ui.js'

function manualTimers() {
  const q = []
  return { q, setTimeout: (fn, ms) => (q.push({ fn, ms }), q.length), clearTimeout: (id) => id && q[id - 1] && (q[id - 1].fn = null), run() { for (const t of q.splice(0)) t.fn?.() } }
}

test('a two-part question: a pick moves on after a pause, a typed answer submits', async () => {
  const socket = fake()
  const timers = manualTimers()
  const ui = createRequestsUi({ socket, timers, newClientId: () => 'k' })
  const req = { id: 'q_4', kind: 'question', payload: { questions: [Q[0], { question: 'When?', options: [{ label: 'CI' }] }] } }
  ui.pick(req, 1)
  assert.equal(ui.question(req).step, 0, 'the pick shows first')
  assert.equal(timers.q[0].ms, ADVANCE_AFTER_MS)
  timers.run()
  assert.equal(ui.question(req).step, 1)
  ui.typeAnswer(req, 'Only on CI')
  assert.deepEqual(socket.sent[0].c, { type: 'request.respond', requestId: 'q_4', answers: { 'Manager?': 'pnpm', 'When?': 'Only on CI' }, clientId: 'k' })
})

test('decide sends a decision, with feedback only when there is some', () => {
  const socket = fake()
  const ui = createRequestsUi({ socket, newClientId: () => 'k' })
  ui.decide({ id: 'a', kind: 'command' }, 'allow')
  ui.decide({ id: 'b', kind: 'command' }, 'deny', 'Use npm ci.')
  assert.deepEqual(socket.sent.map((s) => s.c), [
    { type: 'request.respond', requestId: 'a', decision: 'allow', clientId: 'k' },
    { type: 'request.respond', requestId: 'b', decision: 'deny', feedback: 'Use npm ci.', clientId: 'k' },
  ])
})

import { createStore } from '../store.js'

test('a pick whose timer fires after the thread closed sends nothing', () => {
  const socket = fake()
  const timers = manualTimers()
  const store = createStore()
  const req = { id: 'q_1', threadId: 't', kind: 'question', status: 'pending', payload: { questions: [Q[0]] } }
  store.apply({ type: 'thread.snapshot', threadId: 't', seq: 1, thread: { id: 't' }, runs: [], items: [], requests: [req] })
  const ui = createRequestsUi({ socket, store, timers, newClientId: () => 'k' })
  ui.pick(req, 1) // the final answer: would submit after the pause
  store.apply({ type: 'thread.closed', threadId: 't', code: 'forbidden' })
  timers.run()
  assert.equal(socket.sent.length, 0, 'closed before the timer: the boundary refuses')
  // And the close path drops the work outright.
  ui.pick(req, 0)
  ui.dropThread('t')
  timers.run()
  assert.equal(socket.sent.length, 0)
})

test('nothing is answered for a request no longer pending', async () => {
  const socket = fake()
  const store = createStore()
  const req = { id: 'a_1', threadId: 't', kind: 'command', status: 'resolved', payload: {} }
  store.apply({ type: 'thread.snapshot', threadId: 't', seq: 1, thread: { id: 't' }, runs: [], items: [], requests: [req] })
  const ui = createRequestsUi({ socket, store, newClientId: () => 'k' })
  assert.equal(await ui.decide(req, 'allow'), false)
  assert.equal(socket.sent.length, 0)
})

import { createSessionConfirm } from './session.js'

const SECURE = { isSecureContext: true }

test('confirm it is you on a page that cannot keep the session: nothing is sent, the reason says HTTPS', async () => {
  let fetched = 0
  const s = createSessionConfirm({ win: { isSecureContext: false }, connection: { refresh: () => {} }, socket: { watchCapabilities: () => () => {} }, fetchImpl: async () => (fetched++, { ok: true, status: 204 }) })
  assert.equal(await s.confirm(), false)
  assert.equal(fetched, 0)
  assert.match(s.state.reason, /^Approvals need Papaya over HTTPS/)
})

test('confirm it is you: mint, reconnect, back to idle on the new hello; a refusal stays with its reason', async () => {
  const capFns = new Set()
  const socket = { watchCapabilities: (fn) => (capFns.add(fn), () => capFns.delete(fn)) }
  let refreshed = 0
  const calls = []
  const ok = createSessionConfirm({ win: SECURE, connection: { refresh: () => refreshed++ }, socket, fetchImpl: async (url, init) => (calls.push([url, init.method, init.body]), { ok: true, status: 204 }) })
  assert.equal(await ok.confirm(), true)
  assert.deepEqual(calls, [['/api/chat/session', 'POST', undefined]])
  assert.equal(refreshed, 1)
  assert.equal(ok.state.phase, 'reconnecting')
  for (const fn of capFns) fn({ approval: 'here' })
  assert.equal(ok.state.phase, 'idle')

  const refused = createSessionConfirm({ win: SECURE, connection: { refresh: () => refreshed++ }, socket, fetchImpl: async () => ({ ok: false, status: 403, json: async () => ({ error: 'This device is not enrolled.' }) }) })
  assert.equal(await refused.confirm(), false)
  assert.deepEqual(refused.state, { phase: 'refused', reason: 'This device is not enrolled.' })
  assert.equal(await refused.confirm(), false, 'stays refused: no second request')
  assert.equal(refreshed, 1)
})

test('while an answer is unknown, only the same answer goes (same id); a changed body is refused at the boundary', async () => {
  const socket = fake()
  let n = 0
  const r = createResponder({ socket, newClientId: () => `k${++n}` })
  r.respond('a_1', { decision: 'deny', feedback: 'Use npm ci.' })
  socket.sent[0].reject(new CommandError('unknown', 'lost'))
  await tick()
  // Changed feedback, changed decision, answers instead: nothing is sent.
  assert.equal(await r.respond('a_1', { decision: 'deny', feedback: 'Use pnpm.' }), false)
  assert.equal(await r.respond('a_1', { decision: 'allow' }), false)
  assert.equal(await r.respond('a_1', { answers: { q: 'x' } }), false)
  assert.equal(socket.sent.length, 1)
  // The same answer goes again with the same id.
  r.respond('a_1', { decision: 'deny', feedback: 'Use npm ci.' })
  assert.equal(socket.sent.length, 2)
  assert.equal(socket.sent[1].c.clientId, 'k1')
  // A definite refusal of it ends the wait: a new answer may go, with a new id.
  socket.sent[1].reject(new CommandError('busy', 'busy'))
  await tick()
  r.respond('a_1', { decision: 'allow' })
  assert.equal(socket.sent[2].c.clientId, 'k2')
})

test('confirm it is you: a network or temporary server failure can be tried again; a refusal cannot', async () => {
  const socket = { watchCapabilities: () => () => {} }
  let refreshed = 0
  const answers = [() => Promise.reject(new TypeError('network')), async () => ({ ok: false, status: 503, json: async () => ({ error: 'Busy.' }) }), async () => ({ ok: true, status: 204 })]
  let calls = 0
  const s = createSessionConfirm({ win: SECURE, connection: { refresh: () => refreshed++ }, socket, fetchImpl: () => answers[calls++]() })
  assert.equal(await s.confirm(), false)
  assert.equal(s.state.phase, 'failed')
  assert.match(s.state.reason, /could not be reached/)
  assert.equal(await s.confirm(), false)
  assert.deepEqual(s.state, { phase: 'failed', reason: 'Busy. Try again.' })
  assert.equal(await s.confirm(), true, 'the third try works')
  assert.equal(refreshed, 1)
  assert.equal(calls, 3)
})

test('confirm it is you at the session cap: refused with what to do, no Try again; another 429 may be tried again', async () => {
  const socket = { watchCapabilities: () => () => {} }
  const cap = createSessionConfirm({ win: SECURE, connection: { refresh: () => {} }, socket, fetchImpl: async () => ({ ok: false, status: 429, json: async () => ({ error: 'too many', code: 'too_many_sessions' }) }) })
  assert.equal(await cap.confirm(), false)
  assert.equal(cap.state.phase, 'refused')
  assert.match(cap.state.reason, /^End a session on another device first/)
  const other = createSessionConfirm({ win: SECURE, connection: { refresh: () => {} }, socket, fetchImpl: async () => ({ ok: false, status: 429, json: async () => ({ error: 'slow down' }) }) })
  assert.equal(await other.confirm(), false)
  assert.equal(other.state.phase, 'failed')
})
