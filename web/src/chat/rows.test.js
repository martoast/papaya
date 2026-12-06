import { test } from 'node:test'
import assert from 'node:assert/strict'
import { buildRows, createRowBuilder, groupLabel, foldLabel, neverFolds } from './rows.js'

let pos = 0
const item = (id, type, extra = {}) => ({ id, type, runId: 'r_1', pos: ++pos, status: 'completed', payload: {}, ...extra })
const run = (status, extra = {}) => ({ id: 'r_1', status, startedAt: 1000, completedAt: 193000, ...extra })
const kinds = (rows) => rows.map((r) => `${'  '.repeat(r.depth)}${r.kind}:${r.id ?? r.label}`)

test('group labels count each kind of work', () => {
  const e = (type) => ({ type })
  assert.equal(groupLabel([e('command'), e('command'), e('command'), e('file_change'), e('file_change')]), 'Ran 3 commands, edited 2 files')
  assert.equal(groupLabel([e('file_read'), e('search')]), 'Read 1 file, searched once')
  assert.equal(groupLabel([e('search'), e('search'), e('web'), e('tool')]), 'Searched 2 times, fetched 1 page, used 1 tool')
})

test('fold labels say how the turn ended', () => {
  assert.equal(foldLabel({ status: 'completed' }, true, 192000), 'Worked for 3 m 12 s')
  assert.equal(foldLabel({ status: 'interrupted' }, true, 40000), 'You stopped after 40 s')
  assert.equal(foldLabel({ status: 'failed' }, true, 9000), 'Failed after 9 s')
  assert.equal(foldLabel({ status: 'completed' }, false, null), 'Worked')
})

test('a finished turn folds its work; the answer, errors, todos and notices stay', () => {
  const entries = [
    item('u', 'user_message'),
    item('think', 'reasoning', { payload: { text: 'Weighing the two scripts' } }),
    item('a1', 'assistant_message', { payload: { text: 'Let me look.' } }),
    item('c1', 'command'),
    item('c2', 'command'),
    item('todo', 'todo_list'),
    item('err', 'error'),
    item('n', 'notice'),
    item('ans', 'assistant_message', { payload: { text: 'Done.', final: true } }),
    item('cp', 'checkpoint'),
  ]
  assert.deepEqual(kinds(buildRows(entries, [run('completed')])), [
    'item:u',
    'fold:Worked for 3 m 12 s',
    'item:todo',
    'item:err',
    'item:n',
    'item:ans',
    'item:cp',
  ])
  const open = buildRows(entries, [run('completed')], new Set(['f:r_1:0']))
  assert.deepEqual(kinds(open), [
    'item:u',
    'fold:Worked for 3 m 12 s',
    '  item:think',
    '  item:a1',
    '  group:Ran 2 commands',
    'item:todo',
    'item:err',
    'item:n',
    'item:ans',
    'item:cp',
  ])
  assert.equal(open[1].count, 4)
})

test('without a final flag the last assistant message is the answer', () => {
  const entries = [item('u', 'user_message'), item('a1', 'assistant_message'), item('c', 'command'), item('a2', 'assistant_message')]
  assert.deepEqual(kinds(buildRows(entries, [run('completed')])), ['item:u', 'fold:Worked for 3 m 12 s', 'item:a2'])
})

test('a stopped turn says so; a pending approval is never folded', () => {
  const entries = [item('u', 'user_message'), item('c', 'command'), item('ap', 'approval', { status: 'waiting' })]
  assert.deepEqual(kinds(buildRows(entries, [run('interrupted')])), ['item:u', 'fold:You stopped after 3 m 12 s', 'item:ap'])
})

test('a stopped or failed turn that was only text still says so; a completed one has no line', () => {
  const entries = [item('u', 'user_message'), item('a', 'assistant_message')]
  const stopped = buildRows(entries, [run('interrupted')])
  assert.deepEqual(kinds(stopped), ['item:u', 'fold:You stopped after 3 m 12 s', 'item:a'])
  assert.equal(stopped[1].count, 0) // nothing to open
  assert.deepEqual(kinds(buildRows(entries, [run('failed')])), ['item:u', 'fold:Failed after 3 m 12 s', 'item:a'])
  assert.deepEqual(kinds(buildRows(entries, [run('completed')])), ['item:u', 'item:a'])
  // An earlier part (before a steer) of a stopped run gets no outcome of its own.
  const steered = [item('u', 'user_message'), item('a1', 'assistant_message'), item('u2', 'user_message'), item('a2', 'assistant_message')]
  assert.deepEqual(kinds(buildRows(steered, [run('interrupted')])), ['item:u', 'item:a1', 'item:u2', 'fold:You stopped after 3 m 12 s', 'item:a2'])
})

test('a running turn shows its rows, groups finished work, and keeps live work apart', () => {
  const entries = [
    item('u', 'user_message'),
    item('c1', 'command'),
    item('r1', 'file_read'),
    item('c2', 'command', { status: 'running' }),
  ]
  assert.deepEqual(kinds(buildRows(entries, [run('running', { completedAt: 0 })])), [
    'item:u',
    'group:Ran 1 command, read 1 file',
    'item:c2',
  ])
})

test('an open group lists its members under it', () => {
  const entries = [item('u', 'user_message'), item('c1', 'command'), item('c2', 'command'), item('x', 'assistant_message', { overlay: true })]
  const rows = buildRows(entries, [run('running', { completedAt: 0 })], new Set(['g:c1']))
  assert.deepEqual(kinds(rows), ['item:u', 'group:Ran 2 commands', '  item:c1', '  item:c2', 'item:x'])
})

test('"Working for" follows an active run only while nothing in it is live', () => {
  const r = run('running', { completedAt: 0 })
  const quiet = buildRows([item('u', 'user_message'), item('c1', 'command')], [r])
  assert.deepEqual(kinds(quiet), ['item:u', 'item:c1', 'working:undefined'])
  assert.equal(quiet[2].since, 1000)
  const streaming = buildRows([item('u', 'user_message'), item('t', 'assistant_message', { overlay: true })], [r])
  assert.equal(streaming.some((x) => x.kind === 'working'), false)
  const waiting = buildRows([item('u', 'user_message')], [run('waiting', { completedAt: 0 })])
  assert.equal(waiting.some((x) => x.kind === 'working'), false)
})

test('a steer splits a turn into parts that fold on their own', () => {
  const entries = [
    item('u', 'user_message'),
    item('c1', 'command'),
    item('a1', 'assistant_message'),
    item('s', 'user_message', { payload: { intent: 'steer' } }),
    item('c2', 'command'),
    item('a2', 'assistant_message', { payload: { final: true } }),
  ]
  assert.deepEqual(kinds(buildRows(entries, [run('completed')])), [
    'item:u',
    'fold:Worked',
    'item:a1',
    'item:s',
    'fold:Worked for 3 m 12 s',
    'item:a2',
  ])
  // While the run is still going, the earlier part already folds.
  const live = buildRows(entries.slice(0, 5), [run('running', { completedAt: 0 })])
  assert.deepEqual(kinds(live), ['item:u', 'fold:Worked', 'item:a1', 'item:s', 'item:c2', 'working:undefined'])
})

test('items without a run are rows of their own', () => {
  const entries = [{ id: 'n', type: 'notice', pos: 1, status: 'completed', payload: {} }]
  assert.deepEqual(kinds(buildRows(entries, [])), ['item:n'])
})

test('the builder keeps unchanged rows and the unchanged list', () => {
  const build = createRowBuilder()
  const entries = [item('u', 'user_message'), item('c1', 'command'), item('c2', 'command'), item('a', 'assistant_message', { payload: { final: true } })]
  const runs = [run('completed')]
  const a = build(entries, runs, new Set())
  const b = build([...entries], [...runs], new Set())
  assert.equal(a, b)
  const c = build(entries, runs, new Set(['f:r_1:0']))
  assert.notEqual(c, a)
  assert.equal(c[0], a[0], 'the user row keeps its identity')
  assert.notEqual(c[1], a[1], 'the fold row changed (open)')
  assert.equal(c[c.length - 1], a[a.length - 1], 'the answer row keeps its identity')
})

test("a subagent's work nests under it and shows when it is open", () => {
  const entries = [
    item('u', 'user_message'),
    item('sa', 'subagent', { status: 'running' }),
    item('k1', 'command', { parentId: 'sa' }),
    item('k2', 'file_read', { parentId: 'sa' }),
  ]
  const r = [run('running', { completedAt: 0 })]
  assert.deepEqual(kinds(buildRows(entries, r)), ['item:u', 'item:sa'])
  assert.deepEqual(kinds(buildRows(entries, r, new Set(['s:sa']))), ['item:u', 'item:sa', '  group:Ran 1 command, read 1 file'])
})

test('a queued run is left out of the timeline (it shows above the composer)', () => {
  const entries = [item('u', 'user_message'), item('q', 'user_message', { runId: 'r_2', payload: { intent: 'queued' } })]
  const rows = buildRows(entries, [run('running', { completedAt: 0 }), { id: 'r_2', status: 'queued', queuePos: 1 }])
  assert.deepEqual(kinds(rows), ['item:u', 'working:undefined'])
})

test('a message taken off the queue is gone; one that could not be sent stays, to say so', () => {
  const runs = [run('running', { completedAt: 0 }), { id: 'r_2', status: 'cancelled' }, { id: 'r_3', status: 'cancelled' }]
  const entries = [
    item('u', 'user_message'),
    item('gone', 'user_message', { runId: 'r_2', status: 'cancelled', payload: { intent: 'queued', removed: true } }),
    item('kept', 'user_message', { runId: 'r_3', payload: { intent: 'queued' } }),
  ]
  assert.deepEqual(kinds(buildRows(entries, runs)), ['item:u', 'working:undefined', 'item:kept'])
})

test('undisclosed thinking (no text, no body) shows nothing: a turn that was only an answer has no work line', () => {
  const entries = [item('u2', 'user_message'), item('t2', 'reasoning'), item('a2', 'assistant_message', { payload: { text: 'Hi', final: true } })]
  assert.deepEqual(kinds(buildRows(entries, [run('completed')])), ['item:u2', 'item:a2'])
  // Thinking with a body to load still counts.
  const withBody = [item('u3', 'user_message'), item('t3', 'reasoning', { bodyOmitted: true }), item('a3', 'assistant_message', { payload: { text: 'Hi', final: true } })]
  assert.equal(kinds(buildRows(withBody, [run('completed')]))[1].startsWith('fold:'), true)
})

test('in a failed run, a failed tool or command stays in view, its own row: never folded, never grouped (T3)', () => {
  const entries = [
    item('u', 'user_message'),
    item('c1', 'command', { payload: { exitCode: 0 } }),
    item('t1', 'tool', { status: 'failed', payload: { failed: true } }),
    item('c2', 'command', { payload: { exitCode: 0 } }),
    item('c3', 'command', { payload: { exitCode: 2 } }),
    item('a', 'assistant_message'),
  ]
  const rows = kinds(buildRows(entries, [run('failed')]))
  // The run folds what went well; both failures stay visible, in order.
  assert.deepEqual(rows, ['item:u', 'fold:Failed after 3 m 12 s', 'item:t1', 'item:c3', 'item:a'])
  // A completed run folds them as usual (a command exiting 1 is often not news).
  assert.deepEqual(kinds(buildRows(entries, [run('completed')])), ['item:u', 'fold:Worked for 3 m 12 s', 'item:a'])
})

test('a handoff stands before its run and each answer says who gave it once the thread has two agents', () => {
  const r1 = { id: 'r_1', status: 'completed', agent: 'claude', model: 'claude-opus-5-5', startedAt: 1000, completedAt: 5000 }
  const r2 = { id: 'r_2', status: 'running', agent: 'codex', model: 'gpt-6-astra', startedAt: 6000 }
  const entries = [
    item('u1', 'user_message'),
    item('c1', 'command'),
    item('a1', 'assistant_message', { payload: { text: 'Noted.' } }),
    item('h2', 'handoff', { runId: 'r_2' }),
    item('u2', 'user_message', { runId: 'r_2' }),
    item('a2', 'assistant_message', { runId: 'r_2', status: 'running', streaming: true }),
  ]
  const rows = buildRows(entries, [r1, r2])
  assert.deepEqual(kinds(rows), ['item:u1', 'by:Claude · Opus 5.5', 'fold:Worked for 4 s', 'item:a1', 'item:h2', 'item:u2', 'by:GPT-6 Astra', 'item:a2'])
  assert.equal(rows.find((r) => r.key === 'b:r_2').provider, 'openai')
  // Finished, the handoff still never folds away.
  const done = buildRows(entries.map((e) => ({ ...e, status: 'completed', streaming: false })), [r1, { ...r2, status: 'completed', completedAt: 9000 }])
  assert.deepEqual(kinds(done).slice(4), ['item:h2', 'item:u2', 'by:GPT-6 Astra', 'item:a2'])
})

test('one agent all along: no marks on answers', () => {
  const r1 = { id: 'r_1', status: 'completed', agent: 'claude', model: 'claude-opus-5-5', startedAt: 1000, completedAt: 5000 }
  const rows = buildRows([item('u1', 'user_message'), item('a1', 'assistant_message')], [r1])
  assert.deepEqual(kinds(rows), ['item:u1', 'item:a1'])
})

test('a cleared outage notice is not drawn', () => {
  const rows = buildRows([
    { id: 'u1', type: 'user_message', runId: 'r1', pos: 1, status: 'completed', payload: { text: 'hi' } },
    { id: 'n1', type: 'notice', runId: 'r1', pos: 2, status: 'completed', payload: { level: 'cleared', text: 'reached again' } },
    { id: 'n2', type: 'notice', runId: 'r1', pos: 3, status: 'completed', payload: { level: 'warn', text: 'still down' } },
  ], [{ id: 'r1', status: 'running' }])
  const text = JSON.stringify(rows)
  assert.ok(!text.includes('n1'), text)
  assert.ok(text.includes('n2'), text)
})

test('proof stays in view: a tool that returned pictures and a shared file never fold; a tool without pictures does', () => {
  assert.equal(neverFolds({ type: 'tool', status: 'completed', payload: { images: [{ id: 'med1', kind: 'image' }] } }, false), true)
  assert.equal(neverFolds({ type: 'tool', status: 'completed', payload: { images: [] } }, false), false)
  assert.equal(neverFolds({ type: 'tool', status: 'completed', payload: {} }, false), false)
  assert.equal(neverFolds({ type: 'media', status: 'completed', payload: { file: { id: 'med2', kind: 'video' } } }, false), true)
})
