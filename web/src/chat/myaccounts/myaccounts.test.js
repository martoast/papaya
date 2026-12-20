import { test } from 'node:test'
import assert from 'node:assert/strict'
import { accountProblem, payerChoices } from './myaccounts.js'

test('a new own account: a name and a Claude setup token; never an OpenRouter key', () => {
  assert.equal(accountProblem({ label: '', token: 'sk-ant-oat01-x' }), 'Give it a name.')
  assert.match(accountProblem({ label: 'Mine', token: 'sk-or-v1-abc' }), /OpenRouter/)
  assert.match(accountProblem({ label: 'Mine', token: 'abc' }), /setup token/)
  assert.equal(accountProblem({ label: 'Mine', token: 'sk-ant-oat01-abc' }), '')
})

test('answering in a shared chat: the owner’s quota first, then your own Claude accounts', () => {
  const c = payerChoices([{ id: 'acct_1', driver: 'claude', label: 'Claude' }, { id: 'acct_2', driver: 'codex', label: 'X' }])
  assert.deepEqual(c.map((x) => x.label), ['Owner’s quota', 'Your Claude'])
  assert.deepEqual(c[1].driver, { agent: 'claude', account: 'hub:acct_1' })
  assert.equal(c[0].driver, null)
})
