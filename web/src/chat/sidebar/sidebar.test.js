import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { buildSidebar, rowStatus, recedes } from './model.js'
import { createUnread } from './unread.js'

const fixture = JSON.parse(readFileSync(new URL('../fixtures/11-sidebar.json', import.meta.url), 'utf8'))
const shell = fixture.frames[0].frame

test('status priority: approval, answer, failed, limited, working, unread, idle', () => {
  assert.equal(rowStatus({ status: 'waiting', pendingKind: 'approval' }), 'approval')
  assert.equal(rowStatus({ status: 'waiting', pendingKind: 'question' }), 'answer')
  assert.equal(rowStatus({ status: 'failed' }), 'failed')
  assert.equal(rowStatus({ status: 'limited' }), 'limited')
  assert.equal(rowStatus({ status: 'running' }), 'working')
  assert.equal(rowStatus({ status: 'idle' }, true), 'unread')
  assert.equal(rowStatus({ status: 'idle' }), 'idle')
})

test('only working and read idle rows recede; rows that need the person never do', () => {
  assert.deepEqual(['approval', 'answer', 'failed', 'limited', 'working', 'unread', 'idle'].map(recedes), [false, false, false, false, true, false, true])
})

test('agents first in pinned order, then tasks by machine, newest first; settled hidden', () => {
  const s = buildSidebar(shell)
  // All three were pinned at the same moment: by name.
  assert.deepEqual(s.agents.map((r) => r.name), ['Atlas', 'Echo', 'Robin'])
  const pinnedFirst = buildSidebar({ ...shell, threads: shell.threads.map((t) => (t.name === 'Robin' ? { ...t, pinnedAt: 1 } : t)) })
  assert.equal(pinnedFirst.agents[0].name, 'Robin')
  assert.deepEqual(s.groups.map((g) => [g.machine, g.online, g.rows.map((r) => r.id)]), [
    ['hub', true, ['t_queue', 't_php', 't_rename']],
    ['laptop', true, ['t_scrub']],
  ])
  assert.equal(s.settledCount, 1)
  const all = buildSidebar(shell, { showSettled: true })
  assert.deepEqual(all.groups[0].rows.map((r) => r.id), ['t_queue', 't_php', 't_rename', 't_old'])
})

test('labels and offline marks', () => {
  const s = buildSidebar(shell)
  const atlas = s.agents[0]
  assert.equal(atlas.label, 'Needs approval')
  assert.equal(atlas.needsYou, true)
  assert.equal(atlas.offline, true)
  assert.match(s.groups[0].rows[0].label, /^Usage limit · resets at /)
  assert.equal(s.groups[1].rows[0].label, 'Needs an answer')
})

function mem() {
  const m = new Map()
  return { getItem: (k) => m.get(k) ?? null, setItem: (k, v) => m.set(k, v) }
}

test('unread: the first shell is all read; a newer idle result is unread until seen', () => {
  const storage = mem()
  const u = createUnread({ storage })
  u.adopt(shell.threads)
  const echo = { id: 't_echo', status: 'idle', lastSeq: 4 }
  assert.equal(u.isUnread(echo), false)
  assert.equal(u.isUnread({ ...echo, lastSeq: 8 }), true)
  assert.equal(u.isUnread({ ...echo, lastSeq: 8, status: 'running' }), false, 'working is not a result yet')
  u.markSeen('t_echo', 8)
  assert.equal(u.isUnread({ ...echo, lastSeq: 8 }), false)
  // Kept across a reload; a later shell does not reset it.
  const again = createUnread({ storage })
  again.adopt([{ id: 't_echo', lastSeq: 99 }])
  assert.equal(again.isUnread({ ...echo, lastSeq: 9 }), true)
})

test('marking the shown thread before the first shell does not make the rest unread', () => {
  const u = createUnread({ storage: mem() })
  u.markSeen('t_robin', 6)
  u.adopt(shell.threads)
  assert.equal(u.isUnread({ id: 't_rename', status: 'idle', lastSeq: 7 }), false)
})
