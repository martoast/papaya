import { test } from 'node:test'
import assert from 'node:assert/strict'
import { age, badge, shortFolder, projectOf, chatTitle, buildNav } from './navModel.js'

const NOW = 1764655200000
const t = (id, extra = {}) => ({ id, status: 'idle', agent: 'claude', sshUser: 'dev', cwd: '/home/dev', createdAt: NOW - 3600_000, updatedAt: NOW - 3600_000, ...extra })

test('ages, badges, folders and projects as the row shows them', () => {
  assert.equal(age(NOW - 30_000, NOW), '1m')
  assert.equal(age(NOW - 24 * 60_000, NOW), '24m')
  assert.equal(age(NOW - 2 * 3600_000, NOW), '2h')
  assert.equal(age(NOW - 26 * 3600_000, NOW), '1d')
  assert.equal(badge('hp-prodesk'), 'HP')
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

test('working chats go to the Working shelf, except the one shown; read and working rows recede', () => {
  const shell = { threads: [t('w1', { status: 'running' }), t('w2', { status: 'running' }), t('i', {}), t('q', { status: 'waiting', pendingKind: 'question' })] }
  const nav = buildNav(shell, { now: NOW, selected: 'w2', isUnread: (x) => x.id === 'i' })
  assert.deepEqual(nav.working.map((r) => r.id), ['w1'])
  const byId = Object.fromEntries(nav.rows.map((r) => [r.id, r]))
  assert.equal(byId.w2.word, 'Working')
  assert.equal(byId.w2.dim, true)
  assert.equal(byId.i.word, 'Done')
  assert.equal(byId.i.recede, false)
  assert.equal(byId.q.word, 'Input')
  assert.equal(byId.q.recede, false)
})

test('search narrows by title, project and machine', () => {
  const shell = { threads: [t('a', { title: 'Fix sync', cwd: '/home/dev/notes' }), t('b', { title: 'Deploy' })] }
  assert.deepEqual(buildNav(shell, { now: NOW, query: 'sync' }).rows.map((r) => r.id), ['a'])
  assert.deepEqual(buildNav(shell, { now: NOW, query: 'NOTES' }).rows.map((r) => r.id), ['a'])
  assert.deepEqual(buildNav(shell, { now: NOW, query: 'hub', machineName: (x) => (x.id === 'b' ? 'hub' : '') }).rows.map((r) => r.id), ['b'])
})
