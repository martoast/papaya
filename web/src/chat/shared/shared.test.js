import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  groupShared,
  activeLinks,
  addShare,
  cleanShared,
  cleanShares,
  clientId,
  createShared,
  fetchItems,
  listShared,
  listShares,
  mergeItems,
  newestAt,
  ownerWord,
  removeShare,
  rewriteMediaUrl,
  sendShared,
  shareLine,
  shareProblem,
  sharedHeadLine,
  sharedKey,
  sharedMediaBase,
  sharedSub,
  sharedTitle,
  sharedWorking,
  stopShared,
} from './shared.js'

const res = (status, body) => ({ status, ok: status >= 200 && status < 300, json: async () => body })
const fake = (answers) => {
  const calls = []
  const f = async (path, init) => {
    calls.push({ path, method: init?.method ?? 'GET', body: init?.body ? JSON.parse(init.body) : undefined })
    const a = answers[`${init?.method ?? 'GET'} ${path}`] ?? answers[path]
    if (!a) return res(404, { error: 'not found' })
    return typeof a === 'function' ? a() : a
  }
  f.calls = calls
  return f
}

test('shares are well-formed, each once, newest first; roles default to viewer', () => {
  const out = cleanShares([
    { id: 'a', kind: 'thread', targetId: 't1', linkId: 'l1', linkLabel: 'Vel', login: 'vel@x', role: 'collaborator', createdAt: 1 },
    { id: 'b', kind: 'project', targetId: 'p1', linkId: 'l1', login: 'vel@x', role: 'owner', createdAt: 5 },
    { id: 'a', createdAt: 9 },
    null,
    { id: '' },
  ])
  assert.deepEqual(
    out.map((s) => [s.id, s.kind, s.role]),
    [
      ['b', 'project', 'viewer'],
      ['a', 'thread', 'collaborator'],
    ],
  )
  assert.deepEqual(cleanShares('x'), [])
  assert.equal(shareLine(out[1]), 'vel@x on Vel · Collaborator')
})

test('a new share needs a link, a login and a role', () => {
  assert.equal(shareProblem({ linkId: '', login: 'a', role: 'viewer' }), 'Pick who to share it with.')
  assert.equal(shareProblem({ linkId: 'l', login: ' ', role: 'viewer' }), 'Say whose login on that Papaya.')
  assert.match(shareProblem({ linkId: 'l', login: 'a b', role: 'viewer' }), /login/)
  assert.equal(shareProblem({ linkId: 'l', login: 'vel@x', role: 'admin' }), 'Pick Viewer or Collaborator.')
  assert.equal(shareProblem({ linkId: 'l', login: 'vel@x', role: 'collaborator' }), '')
})

test('the owner side talks to /api/shares and the active links only', async () => {
  const f = fake({
    'GET /api/shares?threadId=t%201': res(200, [{ id: 's1', kind: 'thread', targetId: 't 1', linkId: 'l1', login: 'v', role: 'viewer', createdAt: 1 }]),
    'GET /api/shares?projectId=p1': res(200, []),
    'POST /api/shares': res(201, { id: 's2', kind: 'thread', targetId: 't1', linkId: 'l1', login: 'v', role: 'collaborator', createdAt: 2 }),
    'DELETE /api/shares/s1': res(204, null),
    'GET /api/federation/links': res(200, { links: [{ id: 'l1', label: 'Vel', owner: 'vel@x', status: 'active' }, { id: 'l2', label: 'Other', owner: 'o', status: 'waiting' }] }),
  })
  assert.equal((await listShares({ threadId: 't 1' }, f))[0].id, 's1')
  assert.deepEqual(await listShares({ projectId: 'p1' }, f), [])
  const s = await addShare({ kind: 'thread', targetId: 't1', linkId: 'l1', login: ' v ', role: 'collaborator' }, f)
  assert.equal(s.role, 'collaborator')
  assert.deepEqual(f.calls.at(-1).body, { kind: 'thread', targetId: 't1', linkId: 'l1', login: 'v', role: 'collaborator' })
  await removeShare('s1', f)
  assert.deepEqual(await activeLinks(f), [{ id: 'l1', label: 'Vel', owner: 'vel@x' }])
  assert.deepEqual(await activeLinks(fake({ 'GET /api/federation/links': res(403, { error: 'forbidden' }) })), [], 'a member sees no links')
  // People on this Papaya's team come first, sent as linkId "local".
  const team = fake({
    'GET /api/team': res(200, { members: [{ login: 'vel@x', machines: [] }] }),
    'GET /api/federation/links': res(200, { links: [] }),
    'POST /api/shares': res(201, { id: 's3', kind: 'thread', targetId: 't1', linkId: 'local', login: 'vel@x', role: 'collaborator', createdAt: 3 }),
  })
  assert.deepEqual(await activeLinks(team), [{ id: 'local:vel@x', label: 'vel@x (on your Papaya)', owner: 'vel@x' }])
  await addShare({ kind: 'thread', targetId: 't1', linkId: 'local:vel@x', login: 'vel@x', role: 'collaborator' }, team)
  assert.equal(team.calls.at(-1).body.linkId, 'local')
  await assert.rejects(addShare({ kind: 'thread', targetId: 't', linkId: 'l', login: 'v', role: 'viewer' }, fake({ 'POST /api/shares': res(409, { error: 'already shared' }) })), { words: 'already shared' })
})

test('chats shared with me: well-formed, newest first; labels', async () => {
  const list = cleanShared([
    { link: 'l1', linkLabel: 'Alex', id: 't1', name: 'Boxly', owner: 'alexmartos96@gmail.com', status: 'running', updatedAt: 5, role: 'collaborator' },
    { link: 'l1', id: 't2', title: 'A title', owner: '', updatedAt: 9, role: 'x' },
    { link: 'l1', id: 't1', updatedAt: 99 },
    { link: '', id: 't3' },
  ])
  assert.deepEqual(
    list.map((c) => [sharedKey(c), sharedTitle(c), c.role]),
    [
      ['l1/t2', 'A title', 'viewer'],
      ['l1/t1', 'Boxly', 'collaborator'],
    ],
  )
  assert.equal(sharedSub(list[1]), 'alexmartos96 · via Alex')
  assert.equal(sharedHeadLine(list[1]), "alexmartos96's chat · via Alex · Collaborator")
  assert.equal(sharedHeadLine(list[0]), "Someone's chat · via l1 · Viewer")
  assert.match(sharedHeadLine({ ...list[1], agent: 'claude', model: 'opus' }), /Collaborator · Claude.*alexmartos96's quota$/)
  assert.equal(ownerWord('vel'), 'vel')
  assert.equal(sharedWorking('running'), true)
  assert.equal(sharedWorking('idle'), false)
  assert.deepEqual(await listShared(fake({})), [], 'an older hub has none')
})

test('items merge by id (the newer copy), sorted by pos; since is the newest held', () => {
  const held = [
    { id: 'a', pos: 1, updatedAt: 10, payload: { text: 'old' } },
    { id: 'b', pos: 2, updatedAt: 10 },
  ]
  const got = [
    { id: 'b', pos: 2, updatedAt: 20, payload: { text: 'new' } },
    { id: 'a', pos: 1, updatedAt: 5, payload: { text: 'stale' } },
    { id: 'c', pos: 3, updatedAt: 21 },
    { pos: 9 },
  ]
  const out = mergeItems(held, got)
  assert.deepEqual(
    out.map((i) => i.id),
    ['a', 'b', 'c'],
  )
  assert.equal(out[0].payload.text, 'old', 'an older copy never replaces a newer one')
  assert.equal(out[1].payload.text, 'new')
  assert.equal(newestAt(out), 21)
  assert.equal(newestAt(null), 0)
})

test("a shared chat's files are fetched through this hub", () => {
  const c = { link: 'l 1', id: 't1' }
  assert.equal(sharedMediaBase(c), '/api/shared/l%201/t1/media')
  assert.equal(rewriteMediaUrl('/api/media/med123', c), '/api/shared/l%201/t1/media/med123')
  assert.equal(rewriteMediaUrl('/api/attachments/att9?x=1', c), '/api/shared/l%201/t1/media/att9?x=1')
  assert.equal(rewriteMediaUrl('https://example.com/a.png', c), 'https://example.com/a.png')
})

test('the receiver side: items since, send, stop', async () => {
  const c = { link: 'l1', id: 't1' }
  const f = fake({
    'GET /api/shared/l1/t1/items?since=0': res(200, { thread: { status: 'running' }, items: [{ id: 'a' }] }),
    'GET /api/shared/l1/t1/items?since=42': res(200, { items: 'nope' }),
    'POST /api/shared/l1/t1/messages': res(200, { delivery: 'started', runId: 'r1' }),
    'POST /api/shared/l1/t1/interrupt': res(200, {}),
  })
  assert.deepEqual(await fetchItems(c, 0, f), { thread: { status: 'running' }, items: [{ id: 'a' }] })
  assert.deepEqual(await fetchItems(c, 42.7, f), { thread: {}, items: [] })
  assert.deepEqual(await sendShared(c, 'hi', 'sh-1', f), { delivery: 'started', runId: 'r1' })
  assert.deepEqual(f.calls.at(-1).body, { text: 'hi', clientId: 'sh-1' })
  await stopShared(c, f)
  await assert.rejects(sendShared(c, 'x', 'y', fake({ 'POST /api/shared/l1/t1/messages': res(403, { error: 'You can only view this chat.' }) })), { words: 'You can only view this chat.' })
  assert.match(clientId(() => 0.5, () => 1000), /^sh-[a-z0-9]+-[a-z0-9]+$/)
})

test('the list is loaded on first use and on the shared event', async () => {
  let n = 0
  const listeners = {}
  const win = { addEventListener: (k, fn) => (listeners[k] = fn), setInterval: () => 1, clearInterval: () => {} }
  const s = createShared({ fetchImpl: async () => res(200, [{ link: 'l', id: String(++n), updatedAt: n }]), win, doc: { visibilityState: 'visible' } })
  const seen = []
  s.subscribe((l) => seen.push(l.length))
  await s.reload()
  assert.equal(s.loaded(), true)
  listeners['papaya:shared']()
  await s.reload()
  assert.ok(n >= 2)
  s.stop()
})

test('shared chats group by their owner\'s project, loose ones last', () => {
  const g = groupShared([
    { link: 'local', owner: 'a', project: '', id: 'x' },
    { link: 'local', owner: 'a', project: 'Boxly', id: 'y' },
    { link: 'local', owner: 'a', project: 'Boxly', id: 'z' },
  ])
  assert.deepEqual(g.map((x) => [x.project, x.chats.map((c) => c.id)]), [['Boxly', ['y', 'z']], ['', ['x']]])
})
