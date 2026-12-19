import { test } from 'node:test'
import assert from 'node:assert/strict'
import { cleanProjects, createProjects, deleteProject, groupNav, isFolded, listProjects, projectName, projectProblem, saveProject, setFolded, PROJECTS_EVENT, MAX_NAME } from './projects.js'

const p = (id, name, over = {}) => ({ id, name, brief: '', rev: 1, createdAt: 1, updatedAt: 1, ...over })
const row = (id, over = {}) => ({ id, projectId: '', updatedAt: 0, ...over })

test('projects are kept well-formed, each once, sorted by name', () => {
  const out = cleanProjects([p('b', 'beta'), null, { id: '', name: 'x' }, { id: 'n', name: '  ' }, p('a', 'Alpha'), p('a', 'dup'), { id: 'c', name: ' Gamma ', brief: 7 }])
  assert.deepEqual(
    out.map((x) => [x.id, x.name, x.brief]),
    [
      ['a', 'Alpha', ''],
      ['b', 'beta', ''],
      ['c', 'Gamma', ''],
    ],
  )
  assert.deepEqual(cleanProjects('nope'), [])
})

test('a project needs a name, short enough, not taken by another', () => {
  const others = [p('a', 'Polycopy')]
  assert.equal(projectProblem({ name: ' ' }), 'Give the project a name.')
  assert.match(projectProblem({ name: 'x'.repeat(MAX_NAME + 1) }), /at most 60/)
  assert.match(projectProblem({ name: 'polycopy' }, others), /already a project/)
  assert.equal(projectProblem({ name: 'polycopy' }, others, 'a'), '', 'its own name is fine')
  assert.equal(projectProblem({ name: 'Boxly', brief: 'ship it' }, others), '')
  assert.equal(projectName(others, 'a'), 'Polycopy')
  assert.equal(projectName(others, 'zz'), '')
  assert.equal(projectName(others, ''), '')
})

test('chats of a known project go under it, newest first; the rest stay; settled stay settled', () => {
  const projects = [p('pa', 'Alpha'), p('pb', 'Beta'), p('pe', 'Empty')]
  const nav = {
    rows: [row('1', { projectId: 'pa', updatedAt: 5 }), row('2', { updatedAt: 4 }), row('3', { projectId: 'gone', updatedAt: 3 }), row('4', { projectId: 'pb', updatedAt: 2 })],
    working: [row('5', { projectId: 'pa', updatedAt: 9, status: 'working' }), row('6', { updatedAt: 8 })],
    settled: [row('7', { projectId: 'pa' })],
  }
  const g = groupNav(nav, projects)
  assert.deepEqual(
    g.groups.map((x) => [x.project.id, x.rows.map((r) => r.id)]),
    [
      ['pa', ['5', '1']],
      ['pb', ['4']],
      ['pe', []],
    ],
  )
  assert.deepEqual(
    g.rows.map((r) => r.id),
    ['2', '3'],
    'a chat of an unknown project stays in the list',
  )
  assert.deepEqual(
    g.working.map((r) => r.id),
    ['6'],
  )
  // Searching: only projects with a match.
  assert.deepEqual(
    groupNav({ rows: [row('1', { projectId: 'pa' })], working: [] }, projects, { query: 'x' }).groups.map((x) => x.project.id),
    ['pa'],
  )
})

test('folded groups are remembered per project', () => {
  const m = new Map()
  const storage = { getItem: (k) => m.get(k) ?? null, setItem: (k, v) => m.set(k, v), removeItem: (k) => m.delete(k) }
  assert.equal(isFolded('pa', storage), false)
  setFolded('pa', true, storage)
  assert.equal(isFolded('pa', storage), true)
  setFolded('pa', false, storage)
  assert.equal(isFolded('pa', storage), false)
})

function fakeFetch(answers) {
  const calls = []
  const fn = async (path, init = {}) => {
    calls.push({ path, method: init.method, body: init.body ? JSON.parse(init.body) : undefined })
    const a = answers.shift() ?? { status: 200, body: [] }
    if (a.throw) throw new Error('down')
    return { ok: a.status >= 200 && a.status < 300, status: a.status, json: async () => a.body }
  }
  fn.calls = calls
  return fn
}

test('the API: list (404 is none), create, change, delete; refusals in words', async () => {
  assert.deepEqual(await listProjects(fakeFetch([{ status: 404, body: { error: 'not found' } }])), [])
  const list = await listProjects(fakeFetch([{ status: 200, body: [p('b', 'B'), p('a', 'A')] }]))
  assert.deepEqual(
    list.map((x) => x.id),
    ['a', 'b'],
  )
  let f = fakeFetch([{ status: 201, body: p('n', 'New') }])
  assert.equal((await saveProject({ name: ' New ', brief: 'scope' }, f)).id, 'n')
  assert.deepEqual(f.calls[0], { path: '/api/projects', method: 'POST', body: { name: 'New', brief: 'scope' } })
  f = fakeFetch([{ status: 200, body: p('n', 'Newer') }])
  await saveProject({ id: 'n', name: 'Newer', brief: '' }, f)
  assert.equal(f.calls[0].method, 'PATCH')
  assert.equal(f.calls[0].path, '/api/projects/n')
  await assert.rejects(saveProject({ name: 'A' }, fakeFetch([{ status: 409, body: { error: 'there is already a project named "A"' } }])), (e) => e.status === 409 && /already/.test(e.words))
  await assert.rejects(saveProject({ name: 'A' }, fakeFetch([{ throw: true }])), (e) => e.status === 0 && /reached/.test(e.words))
  f = fakeFetch([{ status: 204 }])
  await deleteProject('n', f)
  assert.deepEqual(f.calls[0], { path: '/api/projects/n', method: 'DELETE', body: undefined })
})

test('the page list loads on first use and again on the event, after changes', async () => {
  const handlers = {}
  const win = { addEventListener: (k, fn) => (handlers[k] = fn) }
  const f = fakeFetch([{ status: 200, body: [p('a', 'A')] }, { status: 200, body: [p('a', 'A'), p('b', 'B')] }, { status: 201, body: p('c', 'C') }, { status: 200, body: [p('a', 'A'), p('b', 'B'), p('c', 'C')] }])
  const store = createProjects({ fetchImpl: f, win })
  const seen = []
  store.subscribe((l) => seen.push(l.map((x) => x.id).join(',')))
  await store.reload()
  assert.equal(store.list().length, 1)
  await handlers[PROJECTS_EVENT]()
  assert.equal(store.list().length, 2)
  await store.save({ name: 'C' })
  assert.equal(store.list().length, 3)
  assert.deepEqual(seen, ['a', 'a,b', 'a,b,c'])
})
