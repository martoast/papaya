import { test } from 'node:test'
import assert from 'node:assert/strict'
import { requestBody, refusalWords, createThread, lastMachine, rememberMachine, machineChoices, agentChoices, lastAgent, rememberAgent, lastModelSelection, rememberModelSelection } from './newThread.js'

test('a chat starts at the home folder, the default model, Auto, no name: all of it changed in the chat', () => {
  assert.deepEqual(requestBody('hub'), { machine: 'hub', sshUser: '', cwd: '', agent: 'claude', name: '', model: 'default', permMode: 'auto' })
})

test('every refusal of the hub is said in words, keeping its reason', () => {
  assert.equal(refusalWords(503, 'chat cannot run on hub: papaya-runner is not installed'), 'The agent cannot start there yet. Chat cannot run on hub: papaya-runner is not installed.')
  assert.equal(refusalWords(503, ''), 'The agent cannot start there yet. The hub is not ready for chat.')
  assert.equal(refusalWords(403, 'forbidden'), 'You may not start an agent on that machine.')
  assert.equal(refusalWords(409, 'that account on that machine belongs to someone else; use another account'), 'That account on that machine belongs to someone else; use another account.')
  assert.equal(refusalWords(400, 'machine and cwd are required'), 'Machine and cwd are required.')
  assert.equal(refusalWords(0), 'The hub could not be reached. Check the connection and try again.')
  assert.equal(refusalWords(503, 'claude is not installed for dev on hub', 'machine_not_ready'), 'This machine is not ready for chat. Claude is not installed for dev on hub.')
  assert.equal(refusalWords(500, 'could not create the thread'), 'The thread could not be created: Could not create the thread.')
})

test('createThread posts the body and resolves with the thread, or rejects with the words', async () => {
  const calls = []
  const ok = async (url, init) => {
    calls.push([url, init.method, JSON.parse(init.body)])
    return { ok: true, status: 201, json: async () => ({ id: 't_1' }) }
  }
  assert.deepEqual(await createThread(requestBody('hub'), ok), { id: 't_1' })
  assert.deepEqual(calls, [['/api/threads', 'POST', requestBody('hub')]])
  const refused = async () => ({ ok: false, status: 409, json: async () => ({ error: 'machine hub is quarantined' }) })
  await assert.rejects(createThread(requestBody('hub'), refused), { status: 409, code: '', message: 'machine hub is quarantined', words: 'Machine hub is quarantined.' })
  const notReady = async () => ({ ok: false, status: 503, json: async () => ({ error: 'the install folder is not safe', code: 'machine_not_ready' }) })
  await assert.rejects(createThread(requestBody('hub'), notReady), { status: 503, code: 'machine_not_ready', words: 'This machine is not ready for chat. The install folder is not safe.' })
  const down = async () => {
    throw new TypeError('Failed to fetch')
  }
  await assert.rejects(createThread(requestBody('hub'), down), { status: 0 })
  const html = async () => ({ ok: false, status: 502, json: async () => JSON.parse('<') })
  await assert.rejects(createThread(requestBody('hub'), html), { status: 502, words: 'The thread could not be created.' })
})

test('the machines a chat can start on come first, the last one used at the top; the rest last, with why', () => {
  const shell = [
    { name: 'mini', online: true },
    { name: 'phone', online: true },
    { name: 'hub', online: true },
    { name: 'box', online: true },
    { name: 'laptop', online: false },
  ]
  const hosts = [
    { name: 'mini', user: '', online: true, known: true },
    { name: 'phone', user: '', online: true, known: true },
    { name: 'hub', user: 'dev', online: true, known: true },
    { name: 'box', user: 'dev', online: true, known: true },
    { name: 'laptop', user: 'dev', online: false, known: true },
  ]
  assert.deepEqual(machineChoices(shell, hosts), [
    { name: 'hub', reason: '' },
    { name: 'box', reason: '' },
    { name: 'mini', reason: 'no account set up' },
    { name: 'phone', reason: 'no account set up' },
    { name: 'laptop', reason: 'offline' },
  ])
  assert.deepEqual(machineChoices(shell, hosts, 'box').map((c) => c.name), ['box', 'hub', 'mini', 'phone', 'laptop'])
  // A last machine that cannot be used now stays where its reason puts it.
  assert.deepEqual(machineChoices(shell, hosts, 'laptop').map((c) => c.name), ['hub', 'box', 'mini', 'phone', 'laptop'])
  // A host configured but not seen on the tailnet stays usable.
  assert.deepEqual(machineChoices([], [{ name: 'far', user: 'dev', online: false, known: false }]), [{ name: 'far', reason: '' }])
  // Without the host list, the shell's machines as they are.
  assert.deepEqual(machineChoices(shell.slice(3)), [{ name: 'box', reason: '' }, { name: 'laptop', reason: 'offline' }])
})

test('the last machine is remembered in this browser', () => {
  const mem = new Map()
  const storage = { getItem: (k) => mem.get(k) ?? null, setItem: (k, v) => mem.set(k, v) }
  assert.equal(lastMachine(storage), '')
  rememberMachine('hub', storage)
  assert.equal(lastMachine(storage), 'hub')
  const broken = { getItem: () => { throw new Error('denied') }, setItem: () => { throw new Error('denied') } }
  assert.equal(lastMachine(broken), '')
  rememberMachine('hub', broken)
})

test('machines the operator has not allowed chat on are terminal only, last', () => {
  const shell = [
    { name: 'hub', online: true, chat: 'allowed' },
    { name: 'nas', online: true, chat: 'not_allowed' },
    { name: 'box', online: true, chat: 'allowed' },
  ]
  const hosts = shell.map((m) => ({ name: m.name, user: 'dev', online: true, known: true }))
  assert.deepEqual(machineChoices(shell, hosts), [
    { name: 'hub', reason: '' },
    { name: 'box', reason: '' },
    { name: 'nas', reason: 'terminal only' },
  ])
  assert.deepEqual(machineChoices(shell), [
    { name: 'hub', reason: '' },
    { name: 'box', reason: '' },
    { name: 'nas', reason: 'terminal only' },
  ])
})

test('Codex on a team account: the request names the agent and the account', () => {
  assert.deepEqual(requestBody('hub', { kind: 'codex', account: 'hub:acct_1', key: 'hub:acct_1' }),
    { machine: 'hub', sshUser: '', cwd: '', agent: 'codex', name: '', model: 'default', permMode: 'auto', account: 'hub:acct_1' })
})

test('the agents offered: Claude first, then Codex and Gemini on each signed-in team account; the last pick is kept', () => {
  const accounts = [
    { id: 'acct_1', driver: 'codex', label: 'ChatGPT (team)', state: 'ok' },
    { id: 'acct_2', driver: 'codex', label: 'Old', state: 'needs_sign_in' },
    { id: 'acct_3', driver: 'claude', label: 'Claude max', state: 'ok' },
    { id: 'acct_4', driver: 'gemini', label: 'Gemini (team)', state: 'ok' },
    { id: 'acct_5', driver: 'gemini', label: 'Expired', state: 'needs_sign_in' },
  ]
  const choices = agentChoices(accounts)
  assert.deepEqual(choices.map((c) => c.label), ['Claude', 'GPT · ChatGPT (team)', 'Gemini · Gemini (team)'])
  assert.deepEqual(choices[2], { key: 'hub:acct_4', label: 'Gemini · Gemini (team)', kind: 'gemini', account: 'hub:acct_4' })
  assert.deepEqual(agentChoices(undefined).map((c) => c.key), ['claude'])
  const mem = new Map()
  const storage = { getItem: (k) => mem.get(k) ?? null, setItem: (k, v) => mem.set(k, v) }
  assert.equal(lastAgent(choices, storage).key, 'claude')
  rememberAgent('hub:acct_1', storage)
  assert.equal(lastAgent(choices, storage).key, 'hub:acct_1')
  rememberAgent('hub:gone', storage)
  assert.equal(lastAgent(choices, storage).key, 'claude', 'an account no longer offered falls back to Claude')
})

test('new chat picks a model: sticky selection sets agent, account, model, and effort', () => {
  const instances = [
    { key: 'claude', driver: 'claude', account: '', ready: true, models: [{ id: 'opus', isDefault: true, efforts: ['low', 'medium', 'high'], defaultEffort: 'medium' }] },
    { key: 'codex:hub:acct_1', driver: 'codex', account: 'hub:acct_1', ready: true, models: [{ id: 'gpt-5.4', isDefault: true, efforts: ['minimal', 'low', 'medium', 'high'], defaultEffort: 'medium' }] },
  ]
  const mem = new Map()
  const storage = { getItem: (k) => mem.get(k) ?? null, setItem: (k, v) => mem.set(k, v) }
  assert.deepEqual(lastModelSelection(instances, storage), { agent: 'claude', account: '', model: 'opus', effort: 'medium' })
  rememberModelSelection({ agent: 'codex', account: 'hub:acct_1', model: 'gpt-5.4', effort: 'minimal' }, storage)
  const picked = lastModelSelection(instances, storage)
  assert.deepEqual(picked, { agent: 'codex', account: 'hub:acct_1', model: 'gpt-5.4', effort: 'minimal' })
  assert.deepEqual(requestBody('hp', picked), {
    machine: 'hp', sshUser: '', cwd: '', agent: 'codex', name: '', model: 'gpt-5.4', permMode: 'auto', account: 'hub:acct_1', effort: 'minimal',
  })
})
