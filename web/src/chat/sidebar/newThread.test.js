import { test } from 'node:test'
import assert from 'node:assert/strict'
import { checkForm, requestBody, refusalWords, createThread, lastFolder, rememberFolder, firstMachine, DEFAULT_MODE } from './newThread.js'

const machines = [
  { name: 'hub', online: true },
  { name: 'laptop', online: false },
]

test('the form needs a machine that is online and an absolute folder', () => {
  assert.deepEqual(checkForm({ machine: '', cwd: '' }, machines), { machine: 'Choose a machine.', cwd: 'Enter the folder the agent works in.' })
  assert.deepEqual(checkForm({ machine: 'laptop', cwd: '/srv/app' }, machines), { machine: 'laptop is offline.' })
  assert.deepEqual(checkForm({ machine: 'hub', cwd: 'projects/app' }, machines), { cwd: 'Use a full path, starting with /.' })
  assert.deepEqual(checkForm({ machine: 'hub', cwd: '~/app' }, machines), { cwd: 'Use a full path, starting with /.' })
  assert.deepEqual(checkForm({ machine: 'hub', cwd: '/srv/app\nx' }, machines), { cwd: 'That path is too long or holds a control character.' })
  assert.deepEqual(checkForm({ machine: 'hub', cwd: '/srv/app', name: 'x'.repeat(65) }, machines), { name: 'At most 64 characters.' })
  assert.deepEqual(checkForm({ machine: 'hub', cwd: ' /srv/app ', name: 'Echo' }, machines), {})
})

test('the request is what createThread reads, with the defaults', () => {
  assert.deepEqual(requestBody({ machine: ' hub ', cwd: ' /srv/app ', name: ' Echo ' }), {
    machine: 'hub', sshUser: '', cwd: '/srv/app', agent: 'claude', name: 'Echo', model: 'default', permMode: 'auto',
  })
  assert.equal(DEFAULT_MODE, 'auto')
  assert.equal(requestBody({ machine: 'hub', cwd: '/a', model: 'opus', permMode: 'supervised' }).permMode, 'supervised')
})

test('every refusal of the hub is said in words, keeping its reason', () => {
  assert.equal(refusalWords(503, 'chat cannot run on hub: papaya-runner is not installed'), 'The agent cannot start there yet. Chat cannot run on hub: papaya-runner is not installed.')
  assert.equal(refusalWords(503, ''), 'The agent cannot start there yet. The hub is not ready for chat.')
  assert.equal(refusalWords(403, 'forbidden'), 'You may not start an agent on that machine.')
  assert.equal(refusalWords(403, 'full access needs an enrolled device with an active session'), 'Full access needs an enrolled device with an active session.')
  assert.equal(refusalWords(409, 'that account on that machine belongs to someone else; use another account'), 'That account on that machine belongs to someone else; use another account.')
  assert.equal(refusalWords(422, 'plan mode is not available yet'), 'Plan mode is not available yet.')
  assert.equal(refusalWords(400, 'you already have an agent with that name'), 'You already have an agent with that name.')
  assert.equal(refusalWords(0), 'The hub could not be reached. Check the connection and try again.')
  assert.equal(refusalWords(500, 'could not create the thread'), 'The thread could not be created: Could not create the thread.')
})

test('createThread posts the body and resolves with the thread, or rejects with the words', async () => {
  const calls = []
  const ok = async (url, init) => {
    calls.push([url, init.method, JSON.parse(init.body)])
    return { ok: true, status: 201, json: async () => ({ id: 't_1', name: 'Echo' }) }
  }
  const body = requestBody({ machine: 'hub', cwd: '/srv/app', name: 'Echo' })
  assert.deepEqual(await createThread(body, ok), { id: 't_1', name: 'Echo' })
  assert.deepEqual(calls, [['/api/threads', 'POST', body]])

  const refused = async () => ({ ok: false, status: 409, json: async () => ({ error: 'machine hub is quarantined' }) })
  await assert.rejects(createThread(body, refused), { status: 409, message: 'machine hub is quarantined', words: 'Machine hub is quarantined.' })
  const down = async () => {
    throw new TypeError('Failed to fetch')
  }
  await assert.rejects(createThread(body, down), { status: 0 })
  const html = async () => ({ ok: false, status: 502, json: async () => JSON.parse('<') })
  await assert.rejects(createThread(body, html), { status: 502, words: 'The thread could not be created.' })
})

test('the folder last used is remembered per machine; the first online machine is preselected', () => {
  const mem = new Map()
  const storage = { getItem: (k) => mem.get(k) ?? null, setItem: (k, v) => mem.set(k, v) }
  assert.equal(lastFolder('hub', storage), '')
  rememberFolder('hub', '/srv/app', storage)
  rememberFolder('laptop', '/home/dev', storage)
  assert.equal(lastFolder('hub', storage), '/srv/app')
  assert.equal(lastFolder('laptop', storage), '/home/dev')
  mem.set('papaya.chat.folders.v1', 'not json')
  assert.equal(lastFolder('hub', storage), '')
  const broken = { getItem: () => { throw new Error('denied') }, setItem: () => { throw new Error('denied') } }
  assert.equal(lastFolder('hub', broken), '')
  rememberFolder('hub', '/x', broken)
  assert.equal(firstMachine(machines), 'hub')
  assert.equal(firstMachine([{ name: 'a', online: false }]), '')
})
