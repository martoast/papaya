import { test } from 'node:test'
import assert from 'node:assert/strict'
import { age, badge, shortFolder, projectOf, chatTitle, buildNav, chatStatus, elapsed, isDeleting, deletingWords } from './navModel.js'

const NOW = 1764655200000
const t = (id, extra = {}) => ({ id, status: 'idle', agent: 'claude', sshUser: 'dev', cwd: '/home/dev', createdAt: NOW - 3600_000, updatedAt: NOW - 3600_000, ...extra })

test('ages, badges, folders and projects as the row shows them', () => {
  assert.equal(age(NOW - 30_000, NOW), '1m')
  assert.equal(age(NOW - 24 * 60_000, NOW), '24m')
  assert.equal(age(NOW - 2 * 3600_000, NOW), '2h')
  assert.equal(age(NOW - 26 * 3600_000, NOW), '1d')
  assert.equal(badge('web-store'), 'WS')
  assert.equal(badge('notes app'), 'NA')
  assert.equal(badge('~'), '~')
  assert.equal(shortFolder('/home/dev', 'dev'), '~')
  assert.equal(shortFolder('/home/dev/projects/notes', 'dev'), '~/projects/notes')
  assert.equal(shortFolder('/root/x', 'root'), '~/x')
  assert.equal(shortFolder('/srv/app', 'dev'), '/srv/app')
  assert.equal(projectOf('/home/dev', 'dev'), '~')
  assert.equal(projectOf('/home/dev/projects/notes', 'dev'), 'notes')
  assert.equal(projectOf('', 'dev'), '')
  assert.equal(chatTitle({ name: 'Deploy check', title: 'x' }), 'Deploy check')
  assert.equal(chatTitle({ title: 'Fix the flaky test' }), 'Fix the flaky test')
  assert.match(chatTitle({ createdAt: NOW }), /^New chat · \d\d:\d\d/)
})

test('one flat list: line 1 project + time or status, line 2 title, line 3 machine name (never a key) + agent', () => {
  const shell = {
    threads: [
      t('a', { cwd: '/home/dev/projects/notes', title: 'Fix sync', updatedAt: NOW - 24 * 60_000 }),
      t('b', { status: 'waiting', pendingKind: 'approval', machine: 'node:abc', updatedAt: NOW - 3 * 3600_000 }),
      t('c', { status: 'running', updatedAt: NOW - 60_000 }),
      t('d', { settledAt: NOW, updatedAt: NOW - 10 * 3600_000 }),
      t('e', { archivedAt: NOW }),
      t('f', { parentId: 'a' }),
    ],
    machines: [{ name: 'laptop', online: false }],
  }
  const names = { a: 'hub', b: 'hub', c: 'laptop', d: 'hub' }
  const nav = buildNav(shell, { now: NOW, machineName: (x) => names[x.id] ?? '' })
  assert.deepEqual(nav.rows.map((r) => [r.id, r.project, r.word || r.age, r.title.replace(/ · .*$/, ' · time'), r.machine]), [
    ['c', '~', 'Offline', 'New chat · time', 'laptop'],
    ['a', 'notes', '24m', 'Fix sync', 'hub'],
    ['b', '~', 'Approval', 'New chat · time', 'hub'],
  ])
  // A chat on an offline machine says so; it is not a working row then.
  assert.deepEqual(nav.working.map((r) => r.id), [])
  assert.deepEqual(nav.settled.map((r) => r.id), ['d'])
  // Sub-threads and archived chats are not in the list.
  assert.equal([...nav.rows, ...nav.working, ...nav.settled].some((r) => r.id === 'e' || r.id === 'f'), false)
})

test('working chats go in the Working shelf, except the open one and any that needs the person; read and working rows recede', () => {
  const shell = { threads: [t('w1', { status: 'running' }), t('w2', { status: 'running' }), t('i', {}), t('q', { status: 'waiting', pendingKind: 'question' })] }
  const nav = buildNav(shell, { now: NOW, selected: 'w2', isUnread: (x) => x.id === 'i' })
  assert.deepEqual(nav.working.map((r) => r.id), ['w1'])
  assert.equal(nav.working[0].word, 'Working')
  assert.equal(nav.rows.some((r) => r.id === 'w1'), false)
  const byId = Object.fromEntries(nav.rows.map((r) => [r.id, r]))
  assert.equal(byId.w2.word, 'Working') // the open chat stays in the list while it works
  assert.equal(byId.w2.dim, false) // the open row never recedes
  assert.equal(byId.i.word, 'Done')
  assert.equal(byId.i.recede, false)
  assert.equal(byId.q.word, 'Input')
  assert.equal(byId.q.recede, false)
  // Once it is not the open chat, it joins the shelf; when its run ends it comes back.
  assert.deepEqual(buildNav(shell, { now: NOW }).working.map((r) => r.id).sort(), ['w1', 'w2'])
  const done = { threads: [t('w1', {}), t('w2', { status: 'running' })] }
  assert.deepEqual(buildNav(done, { now: NOW }).rows.map((r) => r.id), ['w1'])
})

test('search narrows by title, project and machine', () => {
  const shell = { threads: [t('a', { title: 'Fix sync', cwd: '/home/dev/notes' }), t('b', { title: 'Deploy' })] }
  assert.deepEqual(buildNav(shell, { now: NOW, query: 'sync' }).rows.map((r) => r.id), ['a'])
  assert.deepEqual(buildNav(shell, { now: NOW, query: 'NOTES' }).rows.map((r) => r.id), ['a'])
  assert.deepEqual(buildNav(shell, { now: NOW, query: 'hub', machineName: (x) => (x.id === 'b' ? 'hub' : '') }).rows.map((r) => r.id), ['b'])
})

test('each status comes from the hub fields that say it', () => {
  const st = (thread, o = {}) => chatStatus({ id: 'x', status: 'idle', lastSeq: 5, ...thread }, o).status
  assert.equal(st({}), 'idle')
  // This page's connection overrides everything.
  assert.equal(st({ status: 'waiting', pendingKind: 'approval' }, { connection: 'reconnecting' }), 'reconnecting')
  assert.equal(st({}, { connection: 'unreachable' }), 'offline')
  // The machine.
  assert.equal(st({ offline: true, status: 'running' }), 'offline')
  assert.equal(st({ status: 'running' }, { machineOffline: true }), 'offline')
  // Needs the person.
  assert.equal(st({ status: 'waiting', pendingKind: 'approval' }), 'approval')
  assert.equal(st({ status: 'waiting', pendingKind: 'plan' }), 'approval')
  assert.equal(st({ status: 'waiting', pendingKind: 'question' }), 'answer')
  // Running.
  assert.equal(st({ status: 'starting', phase: 'launching' }), 'setup')
  assert.equal(st({ status: 'running' }), 'working')
  assert.equal(st({ status: 'stopping' }), 'working')
  assert.equal(st({ status: 'limited' }), 'limited')
  // Failed only until opened.
  assert.equal(st({ status: 'failed' }, { hasNew: () => true }), 'failed')
  assert.equal(st({ status: 'failed' }, { hasNew: () => false }), 'idle')
  // Done: unread, and the last run completed (not interrupted or cancelled).
  assert.equal(st({}, { isUnread: () => true }), 'unread')
  assert.equal(st({ lastRunStatus: 'completed' }, { isUnread: () => true }), 'unread')
  assert.equal(st({ lastRunStatus: 'interrupted' }, { isUnread: () => true }), 'idle')
  assert.equal(st({ lastRunStatus: 'cancelled' }, { isUnread: () => true }), 'idle')
  // An idle agent the hub closed is not a status.
  assert.equal(st({ status: 'stopped' }), 'idle')
  assert.equal(st({ status: 'stopped' }, { isUnread: () => true }), 'unread')
})

test('tooltips say what each status means here; queued work and approving from this device included', () => {
  const tip = (thread, o = {}) => chatStatus({ id: 'x', status: 'idle', ...thread }, o).tip
  assert.equal(tip({ status: 'running', queuedCount: 2 }), 'Working. 2 queued.')
  assert.equal(tip({ status: 'waiting', pendingKind: 'approval' }, { approval: 'confirm' }), 'Needs approval. To approve from this device, Confirm it is you.')
  assert.equal(tip({ status: 'waiting', pendingKind: 'approval' }, { approval: 'paused' }), 'Needs approval. Approvals are paused until an admin verifies a machine.')
  assert.equal(tip({ status: 'waiting', pendingKind: 'approval' }), 'Needs approval.')
  assert.equal(tip({ status: 'failed', lastError: 'Process exited 1' }, { hasNew: () => true }), 'Process exited 1')
})

test('working rows tick from activeRunStartedAt; needs-you rows are counted for the page title', () => {
  const shell = {
    threads: [
      t('w', { status: 'running', activeRunStartedAt: NOW - 134_000 }),
      t('a', { status: 'waiting', pendingKind: 'approval' }),
      t('q', { status: 'waiting', pendingKind: 'question' }),
      t('i', {}),
    ],
  }
  const nav = buildNav(shell, { now: NOW, selected: 'w' })
  const w = nav.rows.find((r) => r.id === 'w')
  assert.equal(w.since, NOW - 134_000)
  assert.equal(elapsed(NOW - w.since), '2m 14s')
  assert.equal(elapsed(4000), '4s')
  assert.equal(elapsed(3_780_000), '1h 3m')
  assert.equal(nav.needsYou, 2)
  // Rows that need the person never recede; the open row never does.
  assert.equal(nav.rows.find((r) => r.id === 'a').recede, false)
  assert.equal(w.recede, false)
  assert.equal(nav.rows.find((r) => r.id === 'i').recede, true)
})

test("the hub's attention shows as Failed with its words until the chat is opened", () => {
  const a = { id: 'x', status: 'idle', attention: { kind: 'not_ready', text: 'claude is not installed for dev on hub' } }
  assert.deepEqual(chatStatus(a), { status: 'failed', tip: 'claude is not installed for dev on hub' })
  assert.equal(chatStatus(a, { attentionSeen: () => true }).status, 'idle')
  assert.equal(chatStatus({ ...a, attention: { kind: 'quarantined' } }).tip, 'The machine is quarantined until an admin verifies it.')
  // The open chat's attention is seen.
  const nav = buildNav({ threads: [{ ...a, cwd: '/home/dev', sshUser: 'dev' }] }, { selected: 'x' })
  assert.equal(nav.rows[0].status, 'idle')
  assert.equal(buildNav({ threads: [{ ...a }] }).rows[0].status, 'failed')
})

test('a chat being deleted (the hub answered 202): muted in the list, never needs you, says the machine it waits for', () => {
  const now = 1_000_000
  const shell = {
    seq: 1,
    machines: [],
    threads: [
      { id: 'a', name: 'Alpha', machine: 'node:a', machineName: 'hp', status: 'waiting', pendingKind: 'approval', attention: { kind: 'deleting', text: 'Deleting: waiting for hp' }, updatedAt: now },
      { id: 'b', name: 'Bravo', machine: 'node:a', status: 'running', updatedAt: now - 1 },
      { id: 'c', name: 'Charlie', machine: 'node:a', status: 'idle', updatedAt: now - 2 },
    ],
  }
  const nav = buildNav(shell, { machineName: (t) => t.machineName || 'box', deleting: (t) => t.id === 'b', now })
  const byId = Object.fromEntries([...nav.rows, ...nav.working].map((r) => [r.id, r]))
  assert.equal(byId.a.status, 'deleting')
  assert.equal(byId.a.word, 'Deleting: waiting for hp') // the hub's words
  assert.equal(byId.a.deleting, true)
  assert.equal(byId.a.needsYou, false)
  assert.equal(byId.a.recede, true)
  // Marked here (before the shell says so): the same, and not in Working.
  assert.equal(byId.b.word, 'Deleting · waiting for box')
  assert.deepEqual(nav.working, [])
  assert.equal(nav.needsYou, 0)
  assert.equal(byId.c.status, 'idle')
  assert.equal(isDeleting({ attention: { kind: 'deleting', text: '' } }), true)
  assert.equal(isDeleting({ attention: { kind: 'not_sent', text: '' } }), false)
  assert.equal(isDeleting({ status: 'deleting', deletingAt: 5, deleting: true }), false) // not on the wire
  assert.equal(isDeleting({ status: 'idle' }), false)
  assert.equal(isDeleting(null), false)
  assert.equal(deletingWords(''), 'Deleting')
})

test('attention stays in view (Sol): a pending action through a reconnect and an offline machine; a quarantine after opening; paused vs other device and queued vs unsent in words', () => {
  const waiting = { id: 't', status: 'waiting', pendingKind: 'approval', title: 'Deploy' }
  // Reconnecting / unreachable / machine offline: the state, with what it was waiting for.
  for (const [o, status] of [[{ connection: 'reconnecting' }, 'reconnecting'], [{ connection: 'unreachable' }, 'offline'], [{ machineOffline: true }, 'offline']]) {
    const r = chatStatus(waiting, o)
    assert.equal(r.status, status)
    assert.equal(r.pending, 'approval')
    assert.equal(r.note, 'Approval')
    assert.match(r.tip, /waiting for approval/)
  }
  assert.equal(chatStatus({ ...waiting, pendingKind: 'question' }, { connection: 'reconnecting' }).note, 'Input')
  // Paused or another device: said in the note, not only the tooltip.
  assert.equal(chatStatus(waiting, { approval: 'paused' }).note, 'paused')
  assert.equal(chatStatus(waiting, { approval: 'other_device' }).note, 'other device')
  assert.equal(chatStatus(waiting, { approval: 'here' }).note, undefined)
  assert.match(chatStatus(waiting, { connection: 'reconnecting', approval: 'paused' }).tip, /\(paused\)/)
  // A quarantine stays after the chat is opened (seen); other attention goes.
  const q = { id: 't', status: 'idle', attention: { kind: 'quarantined' } }
  assert.equal(chatStatus(q, { attentionSeen: () => true }).word, 'Quarantined')
  assert.equal(chatStatus({ ...q, attention: { kind: 'not_ready' } }, { attentionSeen: () => true }).status, 'idle')
  // Unsent vs queued.
  assert.equal(chatStatus({ id: 't', status: 'idle', attention: { kind: 'not_sent' } }).word, 'Not sent')
  assert.equal(chatStatus({ id: 't', status: 'running', queuedCount: 2 }).note, '2 queued')
  // In the rows: still needs you, does not recede, and the spoken text has it all.
  const nav = buildNav({ threads: [{ ...waiting, cwd: '/home/dev/site', updatedAt: 1 }] }, { connection: 'reconnecting', approval: 'paused' })
  const row = nav.rows[0]
  assert.equal(row.needsYou, true)
  assert.equal(row.recede, false)
  assert.equal(nav.needsYou, 1)
  assert.match(row.spoken, /^Deploy\. Reconnecting, Approval\. .*waiting for approval \(paused\)/)
})

test('a chat with only background work running goes in the Working shelf too', () => {
  const shell = { threads: [t('bg', { background: [{ kind: 'subagent' }, { kind: 'subagent' }] }), t('i', {})] }
  const nav = buildNav(shell, { now: NOW })
  assert.deepEqual(nav.working.map((r) => r.id), ['bg'])
  assert.equal(nav.working[0].status, 'background')
  assert.deepEqual(nav.rows.map((r) => r.id), ['i'])
  // The open chat stays in the list, as for any working chat.
  assert.deepEqual(buildNav(shell, { now: NOW, selected: 'bg' }).working, [])
})

test("the Conductor's chat is not a row; its need marks the place and still counts", async () => {
  const { buildNav } = await import('./navModel.js')
  const shell = { seq: 1, machines: [], threads: [
    { id: 'c', name: 'Conductor', conductor: true, status: 'waiting', pendingKind: 'approval', updatedAt: 3 },
    { id: 'a', name: 'Alpha', status: 'idle', updatedAt: 2 },
  ] }
  const nav = buildNav(shell, { now: 10 })
  assert.deepEqual([...nav.rows, ...nav.working, ...nav.settled].map((r) => r.id), ['a'])
  assert.equal(nav.conductorNeedsYou, true)
  assert.equal(nav.needsYou, 1)
  assert.deepEqual(buildNav(shell, { query: 'conductor', now: 10 }).rows, [], 'not found by search either')
})
