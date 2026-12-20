import { test } from 'node:test'
import assert from 'node:assert/strict'
import { driverFor, driverLabel, engineChange } from './driver.js'

test('a pick for one message names only what differs from the chat', () => {
  const t = { agent: 'claude', account: '', model: 'sonnet' }
  assert.equal(driverFor(t, { agent: 'claude', account: '', model: '', effort: '' }), null)
  assert.deepEqual(driverFor(t, { agent: 'claude', account: '', model: 'opus' }), { model: 'opus' })
  assert.deepEqual(driverFor(t, { agent: 'codex', account: '', model: 'gpt-6' }), { agent: 'codex', account: 'machine', model: 'gpt-6' })
  assert.deepEqual(driverFor(t, { agent: 'claude', account: 'hub:acct_1', model: 'opus' }), { account: 'hub:acct_1', model: 'opus' })
  // While another message's driver is loaded, the default (home) is the reference.
  assert.deepEqual(driverFor({ agent: 'codex', homeAgent: 'claude' }, { agent: 'claude', model: 'opus' }), { model: 'opus' })
  assert.equal(driverLabel(t, { agent: 'codex', model: 'gpt-6' }), 'Codex · gpt-6')
  assert.equal(driverLabel(t, { model: 'opus', effort: 'high' }), 'Claude · opus · high')
})

test('the timeline divider shows only what changed between runs', () => {
  assert.equal(engineChange({ agent: 'claude', model: 'sonnet' }, { agent: 'claude', model: 'sonnet' }), null)
  assert.equal(engineChange({ agent: 'claude', model: 'sonnet' }, { agent: 'claude', model: 'opus' }), 'Claude sonnet → opus')
  assert.equal(engineChange({ agent: 'claude', model: '' }, { agent: 'codex', model: 'gpt-6' }), 'Claude default → Codex gpt-6')
  assert.equal(engineChange({}, { agent: 'codex' }), null)
})

import { answeredBy } from '../rows.js'

test('answers say who paid once a chat had more than one payer', () => {
  const one = answeredBy([{ id: 'r1', agent: 'claude', model: 'opus', payer: 'alex@x' }, { id: 'r2', agent: 'claude', model: 'opus', payer: 'alex@x' }], [])
  assert.equal(one.size, 0)
  const two = answeredBy([{ id: 'r1', agent: 'claude', model: 'opus', payer: 'alex@x' }, { id: 'r2', agent: 'claude', model: 'opus', payer: 'vel@y' }], [])
  assert.match(two.get('r2').label, /paid by vel$/)
  assert.match(two.get('r1').label, /paid by alex$/)
})
