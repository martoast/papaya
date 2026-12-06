import { test } from 'node:test'
import assert from 'node:assert/strict'
import * as mod from './modelGroups.js'
import { modelGroups, providerOf, currentProvider, modelEfforts, providerInstances, effortLabel, resolveCatalogModel } from './modelGroups.js'

test('KNOWN_MODELS static list is deleted', () => {
  assert.equal(mod.KNOWN_MODELS, undefined)
})

test('today: the hello\'s names are one Claude group, with the thread\'s own model in it', () => {
  assert.deepEqual(modelGroups(['default', 'opus', 'sonnet', 'haiku'], 'claude-opus-5-5'), [
    { provider: 'claude', label: 'Claude', models: [{ id: 'opus', label: 'Opus' }, { id: 'sonnet', label: 'Sonnet' }, { id: 'haiku', label: 'Haiku' }, { id: 'claude-opus-5-5', label: 'Opus 5.5' }] },
  ])
  assert.deepEqual(modelGroups([], ''), [{ provider: 'claude', label: 'Claude', models: [] }])
})

test('with simple providers filter: grouped in T3\'s order, only ready ones, labels from the hub', () => {
  const models = [{ id: 'sonnet', provider: 'claude' }, { id: 'gpt-5-codex', provider: 'openai' }, { id: 'gemini-2.5-pro', provider: 'gemini', label: 'Gemini 2.5 Pro' }]
  const groups = modelGroups(models, '', [{ id: 'gemini', ready: true }, { id: 'claude', ready: true }, { id: 'openai', ready: false }])
  assert.deepEqual(groups.map((g) => g.provider), ['claude', 'gemini'])
  assert.equal(groups[1].models[0].label, 'Gemini 2.5 Pro')
  assert.deepEqual(modelGroups(models, '', [{ id: 'openai', label: 'OpenAI', ready: true }]).map((g) => g.label), ['OpenAI'])
})

test('per-machine caps.providers: shows discovered models, not-ready reasons, and Unavailable current model', () => {
  const providers = [
    {
      machine: 'hp', driver: 'codex', label: 'Codex', state: 'ready',
      models: [{ id: 'gpt-6.2-sol', label: 'GPT-6.2 Sol', isDefault: true, efforts: ['low', 'medium', 'high'], defaultEffort: 'medium' }],
    },
    {
      machine: 'hp', driver: 'gemini', label: 'Gemini', state: 'sign_in', message: 'Sign in on hp',
      models: [],
    },
    {
      machine: 'mini', driver: 'codex', label: 'Codex', state: 'ready',
      models: [{ id: 'gpt-mini-only', label: 'Mini Model' }],
    },
  ]
  const codexGroups = modelGroups([], 'gpt-old-gone', providers, 'codex', 'hp')
  assert.equal(codexGroups.length, 1)
  assert.equal(codexGroups[0].ready, true)
  assert.deepEqual(codexGroups[0].models.map((m) => m.id), ['gpt-6.2-sol', 'gpt-old-gone'])
  assert.equal(codexGroups[0].models[1].unavailable, true)
  assert.match(codexGroups[0].models[1].label, /Unavailable/)

  const gemGroups = modelGroups([], '', providers, 'gemini', 'hp')
  assert.equal(gemGroups.length, 1)
  assert.equal(gemGroups[0].ready, false)
  assert.equal(gemGroups[0].reason, 'Sign in on hp')
})

test('modelEfforts returns model efforts and falls back to defaultEffort when stored effort is unsupported', () => {
  const groups = [{
    provider: 'openai', label: 'Codex', ready: true,
    models: [
      { id: 'gpt-6.2-sol', label: 'GPT-6.2 Sol', isDefault: true, efforts: ['low', 'medium', 'high'], defaultEffort: 'medium' },
    ],
  }]
  assert.deepEqual(modelEfforts(groups, 'gpt-6.2-sol', 'high'), { efforts: ['low', 'medium', 'high'], value: 'high', defaultEffort: 'medium' })
  assert.deepEqual(modelEfforts(groups, 'gpt-6.2-sol', 'max'), { efforts: ['low', 'medium', 'high'], value: 'medium', defaultEffort: 'medium' })
})

test('the provider of a model, and the mark the pill shows', () => {
  assert.equal(providerOf('claude-opus-5-5'), 'claude')
  assert.equal(providerOf('gpt-5-codex'), 'openai')
  assert.equal(providerOf('gemini-2.5-pro'), 'gemini')
  assert.equal(providerOf({ id: 'x', provider: 'gemini' }), 'gemini')
  assert.equal(currentProvider(['opus'], ''), 'claude')
  assert.equal(currentProvider([{ id: 'gpt-5', provider: 'openai' }], 'gpt-5'), 'openai')
})

test('providerInstances lists all machine providers with team accounts and unavailable current model', () => {
  const providers = [
    { machine: 'hp', driver: 'claude', state: 'ready', models: [{ id: 'opus', label: 'Opus 4.6', isDefault: true, efforts: ['low', 'medium', 'high', 'max'], defaultEffort: 'medium' }] },
    { machine: 'hp', driver: 'codex', state: 'ready', models: [{ id: 'gpt-5.4', label: 'GPT-5.4', isDefault: true, efforts: ['none', 'minimal', 'low', 'medium', 'high', 'xhigh'], defaultEffort: 'medium' }] },
    { machine: 'hp', driver: 'gemini', state: 'sign_in', message: 'Sign in on hp', models: [] },
  ]
  const accounts = [
    { id: 'acct_cgpt', driver: 'codex', label: 'ChatGPT (team)', state: 'ok', allMachines: true },
    { id: 'acct_gem', driver: 'gemini', label: 'Gemini (team)', state: 'ok', machines: ['mini'] },
  ]
  const list = providerInstances({ providers, accounts, machine: 'hp', currentModel: 'old-opus', currentAgent: 'claude', currentAccount: '' })
  assert.deepEqual(list.map((i) => [i.key, i.driver, i.account, i.ready]), [
    ['claude', 'claude', '', true],
    ['codex:hub:acct_cgpt', 'codex', 'hub:acct_cgpt', true],
    ['gemini', 'gemini', '', false],
  ])
  assert.equal(list[0].models.some((m) => m.id === 'old-opus' && m.unavailable), true)
  assert.equal(effortLabel('xhigh'), 'Extra high')
  assert.equal(effortLabel('minimal'), 'Minimal')
  assert.equal(effortLabel('none'), 'None')
})

test('resolveCatalogModel maps Claude full IDs to aliases and old Gemini suffixed IDs to folded model + effort', () => {
  const providers = [
    { machine: 'hp', driver: 'claude', state: 'ready', models: [{ id: 'opus', label: 'Opus' }, { id: 'sonnet', label: 'Sonnet', isDefault: true, efforts: ['low', 'medium', 'high'], defaultEffort: 'medium' }] },
    { machine: 'hp', driver: 'gemini', state: 'ready', models: [{ id: 'gemini-4-neon', label: 'Gemini 4 Neon', isDefault: true, efforts: ['low', 'medium', 'high'], defaultEffort: 'medium' }] },
  ]
  const claudeList = providerInstances({ providers, machine: 'hp', currentModel: 'claude-sonnet-5-5', currentAgent: 'claude' })
  assert.equal(claudeList[0].models.some((m) => m.unavailable), false, 'claude-sonnet-5-5 should map to sonnet without Unavailable')
  assert.equal(resolveCatalogModel(claudeList[0], 'claude-sonnet-5-5').match?.id, 'sonnet')

  const gemList = providerInstances({ providers, machine: 'hp', currentModel: 'gemini-4-neon-high', currentAgent: 'gemini' })
  assert.equal(gemList[1].models.some((m) => m.unavailable), false, 'gemini-4-neon-high should map to gemini-4-neon without Unavailable')
  const res = resolveCatalogModel(gemList[1], 'gemini-4-neon-high')
  assert.equal(res.match?.id, 'gemini-4-neon')
  assert.equal(res.inferredEffort, 'high')
})

test('providerInstances expands multiple Claude hub accounts without This machine', () => {
  const providers = [
    { machine: 'hp', driver: 'claude', account: 'hub:acct_c1', label: 'Claude 1', state: 'ready', models: [{ id: 'opus', label: 'Opus', isDefault: true, efforts: ['low', 'medium', 'high'], defaultEffort: 'medium' }] },
    { machine: 'hp', driver: 'claude', account: 'hub:acct_c2', label: 'Claude 2', state: 'ready', models: [{ id: 'opus', label: 'Opus', isDefault: true, efforts: ['low', 'medium', 'high'], defaultEffort: 'medium' }] },
    { machine: 'hp', driver: 'codex', state: 'ready', models: [{ id: 'gpt-5.4', label: 'GPT-5.4', isDefault: true }] },
  ]
  const accounts = [
    { id: 'acct_c1', driver: 'claude', label: 'Claude 1', state: 'ok', allMachines: true },
    { id: 'acct_c2', driver: 'claude', label: 'Claude 2', state: 'ok', allMachines: true },
  ]
  const list = providerInstances({ providers, accounts, machine: 'hp' })
  assert.deepEqual(list.map((i) => [i.key, i.driver, i.account, i.shortLabel, i.accountLabel]), [
    ['claude:hub:acct_c1', 'claude', 'hub:acct_c1', 'Claude 1', 'Claude 1'],
    ['claude:hub:acct_c2', 'claude', 'hub:acct_c2', 'Claude 2', 'Claude 2'],
    ['codex', 'codex', '', 'GPT', ''],
  ])
})
