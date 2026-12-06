import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createAccountsApi, accountsHidden } from './api.js'
import { DeviceError } from '../devices/api.js'
import {
  CLAUDE_TOKEN_PREFIX,
  accountMeta,
  accountRowMeta,
  addressProblem,
  afterFinishFailure,
  ago,
  changeNotice,
  chatMachines,
  claudeTokenProblem,
  countdown,
  defaultSignInMachine,
  expired,
  groupAccounts,
  labelProblem,
  machineToggles,
  nextAccountLabel,
  providerName,
  remaining,
  signInMachines,
  stateBadge,
  stoppingWords,
} from './model.js'

function fakeFetch(answers) {
  const calls = []
  return {
    calls,
    fetch: async (url, init) => {
      calls.push({ url, method: init.method, body: init.body ? JSON.parse(init.body) : undefined, credentials: init.credentials })
      const a = answers.shift()
      if (a instanceof Error) throw a
      return {
        ok: a.status < 300,
        status: a.status,
        json: async () => {
          if (a.body === undefined) throw new SyntaxError('not JSON')
          return a.body
        },
      }
    },
  }
}

test('every route, with its method, path and body; ids and machine names are escaped', async () => {
  const f = fakeFetch(Array.from({ length: 12 }, () => ({ status: 200, body: {} })))
  const api = createAccountsApi(f.fetch)
  await api.list()
  await api.machines()
  await api.startSignIn('ChatGPT')
  await api.startSignIn('ChatGPT', 'ariosto')
  await api.pollSignIn('a/1')
  await api.cancelSignIn('a/1')
  await api.finishSignIn('a/1', 'http://127.0.0.1:1455/auth/callback?code=c')
  await api.addToken('claude', 'Claude 1', 'sk-ant-oat01-example123456')
  await api.rename('acc 1', 'Claude Work')
  await api.grant('acc 1', 'mac mini')
  await api.revoke('acc1', 'omarchy2')
  await api.remove('acc1')
  assert.deepEqual(f.calls.map((c) => [c.method, c.url, c.body]), [
    ['GET', '/api/chat/accounts', undefined],
    ['GET', '/api/chat/machines', undefined],
    ['POST', '/api/chat/accounts/signin', { driver: 'codex', label: 'ChatGPT' }],
    ['POST', '/api/chat/accounts/signin', { driver: 'codex', label: 'ChatGPT', machine: 'ariosto' }],
    ['GET', '/api/chat/accounts/signin/a%2F1', undefined],
    ['DELETE', '/api/chat/accounts/signin/a%2F1', undefined],
    ['POST', '/api/chat/accounts/signin/a%2F1', { address: 'http://127.0.0.1:1455/auth/callback?code=c' }],
    ['POST', '/api/chat/accounts/token', { driver: 'claude', label: 'Claude 1', token: 'sk-ant-oat01-example123456' }],
    ['PATCH', '/api/chat/accounts/acc%201', { label: 'Claude Work' }],
    ['PUT', '/api/chat/accounts/acc%201/machines/mac%20mini', undefined],
    ['DELETE', '/api/chat/accounts/acc1/machines/omarchy2', undefined],
    ['DELETE', '/api/chat/accounts/acc1', undefined],
  ])
  assert.ok(f.calls.every((c) => c.credentials === 'same-origin'))
})

test('a refusal carries its status and code and the hub words; the page words only when the hub sent none', async () => {
  const f = fakeFetch([
    { status: 403, body: { error: 'this needs a person on an enrolled device', code: 'needs_session' } },
    { status: 403, body: { code: 'needs_session' } },
    { status: 409, body: { error: 'approvals are paused', code: 'paused' } },
    { status: 400, body: { error: 'that address is not from this sign-in', code: 'sign_in_failed' } },
    { status: 404, body: { error: 'this Papaya does not hold provider accounts', code: 'accounts_off' } },
    { status: 500, body: { error: 'the change could not be stored; nothing changed' } },
    { status: 502 },
    new TypeError('net'),
    { status: 418, body: {} },
  ])
  const api = createAccountsApi(f.fetch)
  await assert.rejects(api.grant('a', 'm'), (e) => e instanceof DeviceError && e.status === 403 && e.code === 'needs_session' && e.message === 'this needs a person on an enrolled device' && !e.temporary)
  await assert.rejects(api.grant('a', 'm'), (e) => e.code === 'needs_session' && /enrolled device with an active session/.test(e.message))
  await assert.rejects(api.remove('a'), (e) => e.status === 409 && e.code === 'paused' && e.message === 'approvals are paused')
  await assert.rejects(api.finishSignIn('x', 'y'), (e) => e.code === 'sign_in_failed' && e.message === 'that address is not from this sign-in')
  await assert.rejects(api.list(), (e) => accountsHidden(e) && e.code === 'accounts_off')
  await assert.rejects(api.remove('a'), (e) => e.status === 500 && e.temporary && e.message === 'the change could not be stored; nothing changed')
  await assert.rejects(api.list(), (e) => e.status === 502 && e.temporary && e.message === 'Papaya could not do it now (502).')
  await assert.rejects(api.list(), (e) => e.status === 0 && e.temporary && e.message === 'Papaya could not be reached.')
  await assert.rejects(api.list(), (e) => e.status === 418 && e.message === 'Papaya refused it.')
})

test('an error never carries what was sent: not the address, not the attempt', async () => {
  const address = 'http://127.0.0.1:1455/auth/callback?code=SECRETCODE&state=S'
  const f = fakeFetch([{ status: 400, body: { error: 'the sign-in was refused', code: 'sign_in_failed' } }, new TypeError(`fetch failed for ${address}`)])
  const api = createAccountsApi(f.fetch)
  for (let i = 0; i < 2; i++) {
    const err = await api.finishSignIn('ATTEMPT123', address).catch((e) => e)
    const all = JSON.stringify({ ...err, message: err.message, stack: err.stack })
    assert.ok(!all.includes('SECRETCODE') && !all.includes('ATTEMPT123'), all)
  }
})

test('the section is hidden for a hub without accounts and for anyone but the owner, and for nothing else', () => {
  assert.equal(accountsHidden(new DeviceError(404, 'accounts_off', 'x')), true)
  assert.equal(accountsHidden(new DeviceError(403, 'forbidden', 'x')), true)
  assert.equal(accountsHidden(new DeviceError(404, 'no_such_account', 'x')), false)
  assert.equal(accountsHidden(new DeviceError(500, '', 'x')), false)
  assert.equal(accountsHidden(new DeviceError(0, '', 'x')), false)
})

test('the countdown: minutes and padded seconds, never negative; expired at the moment it passes', () => {
  const t = 1_000_000
  assert.equal(countdown(t + 600_000, t), '10:00')
  assert.equal(countdown(t + 599_001, t), '10:00')
  assert.equal(countdown(t + 65_000, t), '1:05')
  assert.equal(countdown(t + 999, t), '0:01')
  assert.equal(countdown(t, t), '0:00')
  assert.equal(countdown(t - 5000, t), '0:00')
  assert.equal(remaining(t + 1, t), 1)
  assert.equal(remaining(t - 1, t), 0)
  assert.equal(expired(t + 1, t), false)
  assert.equal(expired(t, t), true)
  assert.equal(expired(t - 1, t), true)
  // Without a time there is nothing to wait for.
  assert.equal(expired(undefined, t), true)
})

test('a failed finish: only a refusal made before the hub takes the attempt leaves it usable', () => {
  for (const code of ['needs_session', 'worker', 'paused']) assert.equal(afterFinishFailure(new DeviceError(403, code, 'x')), 'again', code)
  assert.equal(afterFinishFailure(new DeviceError(400, 'sign_in_failed', 'x')), 'spent')
  assert.equal(afterFinishFailure(new DeviceError(404, 'sign_in_failed', 'x')), 'spent')
  assert.equal(afterFinishFailure(new DeviceError(500, '', 'x')), 'spent')
  // No answer: the hub may have taken it.
  assert.equal(afterFinishFailure(new DeviceError(0, '', 'x')), 'spent')
  assert.equal(afterFinishFailure(undefined), 'spent')
})

test('the machine switches: one per chat machine, on when granted; none on for a new account; a grant on a machine chat left keeps its switch', () => {
  const machines = chatMachines({ configured: [{ name: 'hp', chat: 'allowed' }, { name: 'mini', chat: 'not_allowed' }, { name: 'omarchy2', chat: 'allowed' }] })
  assert.deepEqual(machines, ['hp', 'omarchy2'])
  assert.deepEqual(machineToggles({ machines: [] }, machines), [
    { name: 'hp', on: false, stale: false },
    { name: 'omarchy2', on: false, stale: false },
  ])
  assert.deepEqual(machineToggles({ machines: ['omarchy2'] }, machines), [
    { name: 'hp', on: false, stale: false },
    { name: 'omarchy2', on: true, stale: false },
  ])
  assert.deepEqual(machineToggles({ machines: ['mini'] }, machines), [
    { name: 'hp', on: false, stale: false },
    { name: 'omarchy2', on: false, stale: false },
    { name: 'mini', on: true, stale: true },
  ])
  assert.deepEqual(machineToggles({}, []), [])
  // The default: every machine of the team, except the excluded ones.
  assert.deepEqual(machineToggles({ allMachines: true, excluded: ['mini'], machines: [] }, machines).map((t) => [t.name, t.on]),
    machines.map((n) => [n, n !== 'mini']))
  assert.deepEqual(chatMachines(null), [])
  assert.deepEqual(chatMachines({ configured: 'x' }), [])
  assert.deepEqual(
    signInMachines({ configured: [{ name: 'mini', chat: 'not_allowed' }, { name: 'hp', chat: 'allowed' }, { name: 'omarchy2', chat: 'allowed' }] }),
    ['hp', 'omarchy2', 'mini'],
  )
  assert.deepEqual(signInMachines(null), [])
  assert.equal(defaultSignInMachine(['hp', 'omarchy2', 'ariosto'], { currentMachine: 'ariosto', lastMachine: 'hp' }), 'ariosto')
  assert.equal(defaultSignInMachine(['hp', 'omarchy2'], { currentMachine: 'phone', lastMachine: 'omarchy2' }), 'omarchy2')
  assert.equal(defaultSignInMachine(['hp', 'omarchy2'], {}), 'hp')
  assert.equal(defaultSignInMachine([], { currentMachine: 'hp' }), '')
})

test('what a row says: provider, identity and plan when present, last used as a relative time', () => {
  const now = 10 * 86_400_000
  assert.equal(providerName('codex'), 'Codex · ChatGPT')
  assert.equal(providerName('other'), 'other')
  assert.equal(accountMeta({ driver: 'codex', kind: 'subscription' }, now), 'Codex · ChatGPT')
  assert.equal(accountMeta({ driver: 'codex', kind: 'subscription', identity: 'a…@example.com', plan: 'Plus', usedAt: now - 5 * 60_000 }, now), 'Codex · ChatGPT · a…@example.com · Plus · last used 5 min ago')
  assert.equal(accountMeta({ driver: 'codex', kind: 'api_key' }, now), 'Codex · ChatGPT · API key')
  assert.equal(ago(0, now), '')
  assert.equal(ago(now - 20_000, now), 'just now')
  assert.equal(ago(now + 5000, now), 'just now')
  assert.equal(ago(now - 59 * 60_000, now), '59 min ago')
  assert.equal(ago(now - 3 * 3_600_000, now), '3 h ago')
  assert.equal(ago(now - 49 * 3_600_000, now), '2 d ago')
  assert.equal(stateBadge('ok'), '')
  assert.equal(stateBadge(undefined), '')
  assert.equal(stateBadge('needs_sign_in'), 'Needs sign-in')
  assert.equal(stateBadge('rotating'), 'Refreshing')
})

test('after a revoke or removal: what is being stopped, then the hub note, once', () => {
  const note = 'A token already handed to a machine keeps working until it expires, up to about an hour.'
  assert.equal(stoppingWords(0, 'hp'), '')
  assert.equal(stoppingWords(1, 'hp'), 'Stopping 1 chat on hp.')
  assert.equal(stoppingWords(2, 'hp'), 'Stopping 2 chats on hp.')
  assert.equal(stoppingWords(3), 'Stopping 3 chats.')
  assert.equal(changeNotice({ stopping: 2, note }, 'omarchy2'), `Stopping 2 chats on omarchy2. ${note}`)
  assert.equal(changeNotice({ stopping: 0, note }, 'omarchy2'), note)
  assert.equal(changeNotice({ stopping: 0 }), '')
})

test('a name and a pasted address are checked before anything is sent', () => {
  assert.equal(labelProblem('ChatGPT'), '')
  assert.match(labelProblem('   '), /Give the account a name/)
  assert.match(labelProblem('x'.repeat(61)), /at most 60/)
  assert.equal(addressProblem(' http://127.0.0.1:1455/auth/callback?code=c&state=s \n'), '')
  assert.match(addressProblem(''), /Paste the address/)
  assert.match(addressProblem('https://auth.openai.com/authorize?x=1'), /starts with http:\/\/127\.0\.0\.1/)
  // The words never repeat what was pasted.
  assert.ok(!addressProblem('https://example.com/?code=SECRET').includes('SECRET'))
  assert.equal(claudeTokenProblem(`${CLAUDE_TOKEN_PREFIX}abcdefgh12345678`), '')
  assert.match(claudeTokenProblem(''), /Paste the token/)
  assert.match(claudeTokenProblem('not-a-token-SECRET'), /sk-ant-oat01-/)
  assert.ok(!claudeTokenProblem('not-a-token-SECRET').includes('SECRET'))
})

test('accounts are grouped by provider (Claude, ChatGPT, Gemini) with default labels and clean row details', () => {
  const now = 10 * 86_400_000
  const list = [
    { id: 'c1', driver: 'claude', label: 'Claude 1', usedAt: now - 60_000 },
    { id: 'g1', driver: 'codex', label: 'ChatGPT', identity: 'a…@example.com', plan: 'Plus', usedAt: now - 5 * 60_000 },
  ]
  const groups = groupAccounts(list)
  assert.deepEqual(
    groups.map((g) => [g.driver, g.name, g.accounts.map((a) => a.id)]),
    [
      ['claude', 'Claude', ['c1']],
      ['codex', 'ChatGPT', ['g1']],
      ['gemini', 'Gemini', []],
    ],
  )
  assert.equal(nextAccountLabel('claude', []), 'Claude 1')
  assert.equal(nextAccountLabel('claude', list), 'Claude 2')
  assert.equal(nextAccountLabel('codex', []), 'ChatGPT')
  assert.equal(nextAccountLabel('codex', list), 'ChatGPT 2')
  assert.equal(accountRowMeta(list[1], now), 'a…@example.com · Plus · last used 5 min ago')
  assert.equal(accountRowMeta({ driver: 'claude', label: 'Claude 1' }, now), '')
})

test('nothing in the accounts sources writes to storage, the page address or a log', () => {
  for (const name of ['api.js', 'model.js', 'index.js', 'AccountsPanel.jsx']) {
    const src = readFileSync(new URL(`./${name}`, import.meta.url), 'utf8').replace(/\/\/.*$/gm, '').replace(/\/\*[\s\S]*?\*\//g, '')
    for (const [what, re] of [
      ['storage', /localStorage|sessionStorage|indexedDB|document\.cookie/],
      ['the page address', /history\.(push|replace)State|location\.(href|hash|search|assign|replace)/],
      ['a log', /console\./],
      ['a beacon', /sendBeacon/],
    ]) {
      assert.ok(!re.test(src), `${name} touches ${what}`)
    }
  }
})
