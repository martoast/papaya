import { test } from 'node:test'
import assert from 'node:assert/strict'
import { briefByline, cleanProjects, createProjects, deleteProject, groupNav, settleProject, isFolded, listProjects, projectChipText, projectName, projectProblem, saveProject, setFolded, startProjectLead, swapLead, currentLead, leadItems, PROJECTS_EVENT, MAX_NAME } from './projects.js'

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
  assert.equal(isFolded('pa', storage), true) // closed by default
  setFolded('pa', false, storage)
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

test('a new project by its name alone; the lead keeps leadId and briefBy', async () => {
  const calls = []
  const f = async (path, init) => {
    calls.push(JSON.parse(init.body))
    return { ok: true, status: 201, json: async () => p('n', 'New', { leadId: 't_l', briefBy: 'New' }) }
  }
  const saved = await saveProject({ name: ' New ' }, f)
  assert.deepEqual(calls[0], { name: 'New' }, 'no brief asked or sent')
  assert.equal(saved.leadId, 't_l')
  assert.equal(saved.briefBy, 'New')
})

test('a project is made with its lead chat; a lead that cannot start takes the project back', async () => {
  const made = []
  const removed = []
  const save = async (x) => (made.push(x), { id: 'p9', name: x.name })
  const remove = async (id) => removed.push(id)
  const ok = await startProjectLead({ name: ' Boxly ', body: { machine: 'hp', agent: 'claude', name: '', model: 'default' } }, { save, create: async (b) => ({ id: 't1', ...b }), remove })
  assert.deepEqual(made, [{ name: 'Boxly' }])
  assert.deepEqual(ok.body, { machine: 'hp', agent: 'claude', name: 'Boxly', model: 'default', projectId: 'p9', projectLead: true })
  assert.equal(ok.thread.id, 't1')
  assert.deepEqual(removed, [])
  await assert.rejects(
    startProjectLead({ name: 'X', body: {} }, { save, create: async () => { throw { status: 409, words: 'that project has a lead' } }, remove }),
    (e) => e.words === 'that project has a lead',
  )
  assert.deepEqual(removed, ['p9'])
})

test('the lead is listed first in its project; its chip says Lead; who wrote the brief', () => {
  const g = groupNav({ rows: [row('a', { projectId: 'p', updatedAt: 9 }), row('l', { projectId: 'p', projectLead: true, updatedAt: 1 })], working: [] }, [p('p', 'P')])
  assert.deepEqual(g.groups[0].rows.map((r) => r.id), ['l', 'a'])
  const ps = [p('p', 'Boxly')]
  assert.equal(projectChipText(ps, { projectId: 'p', projectLead: true }), 'Lead · Boxly')
  assert.equal(projectChipText(ps, { projectId: 'p' }), 'Boxly')
  assert.equal(projectChipText(ps, { projectId: '' }), '')
  assert.equal(briefByline({ brief: '' }), '')
  assert.equal(briefByline({ brief: 'x', briefBy: 'you' }), 'Written by you')
  assert.equal(briefByline({ brief: 'x', briefBy: 'Boxly' }), 'Written by Boxly')
})

test('a lead switch: the current lead stops, then the new one starts; a refusal gives the role back', async () => {
  const chats = [{ id: 'a', projectId: 'p', projectLead: true }, { id: 'b', projectId: 'p' }, { id: 'c', projectId: 'q', projectLead: true }]
  assert.equal(currentLead(chats, 'p').id, 'a')
  assert.equal(currentLead(chats, 'x'), null)
  const sent = []
  await swapLead('b', 'p', chats, async (id, lead) => sent.push([id, lead]))
  assert.deepEqual(sent, [['a', false], ['b', true]])
  sent.length = 0
  await swapLead('a', 'p', chats, async (id, lead) => sent.push([id, lead]))
  assert.deepEqual(sent, [], 'already the lead')
  sent.length = 0
  await assert.rejects(
    swapLead('b', 'p', chats, async (id, lead) => {
      sent.push([id, lead])
      if (id === 'b') throw { words: 'Could not make it the lead: nope' }
    }),
    (e) => /nope/.test(e.words),
  )
  assert.deepEqual(sent, [['a', false], ['b', true], ['a', true]])
  assert.deepEqual(leadItems({ projectId: '' }), [])
  assert.deepEqual(leadItems({ projectId: 'p' }).map((i) => i.label), ['Make project lead'])
  assert.deepEqual(leadItems({ projectId: 'p', projectLead: true }).map((i) => i.label), ['Stop being lead'])
})

test("a project's heading status: the most pressing of its chats', counted, named in the tip", async () => {
  const { projectStatus } = await import('./projects.js')
  const r = (title, status) => ({ id: title, title, status })
  assert.equal(projectStatus([r('A', 'idle'), r('B', 'idle')]), null)
  assert.equal(projectStatus([]), null)
  const w = projectStatus([r('A', 'working'), r('B', 'setup'), r('C', 'unread')])
  assert.equal(w.status, 'working')
  assert.equal(w.word, 'Working')
  assert.equal(w.note, '2')
  assert.match(w.tip, /Working: A, B\./)
  const n = projectStatus([r('A', 'working'), r('B', 'answer')])
  assert.equal(n.status, 'answer')
  assert.equal(n.word, 'Needs you')
  assert.equal(n.note, '')
  assert.match(n.tip, /Also working: A\./)
  assert.equal(projectStatus([r('A', 'unread'), { ...r('B', 'working'), deleting: true }]).word, 'Done')
})

test('settling includes the lead and hidden chats, reports busy ones, and undo preserves prior settlements', async () => {
  const project = p('p', 'Work')
  const lead = row('l', { projectId: 'p', projectLead: true })
  const busy = row('b', { projectId: 'p', title: 'Busy' })
  const old = row('o', { projectId: 'p', settled: true })
  const all = { rows: [lead, row('other')], working: [busy], settled: [old] }
  const g = groupNav({ rows: [lead] }, [project], { query: 'lead', all }).groups[0]
  const sent = []
  const actions = { settle: async (id) => { sent.push(id); if (id === 'b') throw Error('busy') }, unsettle: (id) => sent.push('-' + id) }
  let notice
  await settleProject(g, actions, (text, undo) => { notice = { text, undo } })
  assert.match(notice.text, /Busy/)
  await notice.undo()
  assert.deepEqual(sent, ['l', 'b', '-l'])
  const done = groupNav({ settled: [old, { ...lead, settled: true }, row('loose', { settled: true })] }, [project])
  assert.equal(done.groups.length, 0)
  assert.deepEqual(done.settledGroups[0].rows.map((r) => r.id), ['l', 'o'])
  assert.deepEqual(done.settled.map((r) => r.id), ['loose'])
  assert.equal(groupNav({ settled: [old] }, [project], { query: 'old', all }).settledGroups.length, 0)
})
