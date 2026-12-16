import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createLinksApi, linksHidden } from './api.js'
import { DeviceError } from '../devices/api.js'
import { agentAddress, defaultLabel, linkProblem, normalizeUrl, statusBadge } from './model.js'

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

test('every route, with its method, path and body; ids are escaped', async () => {
  const f = fakeFetch([{ status: 200, body: {} }, { status: 201, body: {} }, { status: 200, body: {} }, { status: 204 }])
  const api = createLinksApi(f.fetch)
  await api.list()
  await api.add({ url: 'https://p.tail1.ts.net', owner: 'v@example.com' })
  await api.setReachTeam('l/1', true)
  await api.remove('l/1')
  assert.deepEqual(
    f.calls.map((c) => [c.method, c.url, c.body]),
    [
      ['GET', '/api/federation/links', undefined],
      ['POST', '/api/federation/links', { url: 'https://p.tail1.ts.net', label: '', owner: 'v@example.com', reachTeam: false }],
      ['PATCH', '/api/federation/links/l%2F1', { reachTeam: true }],
      ['DELETE', '/api/federation/links/l%2F1', undefined],
    ],
  )
  assert.ok(f.calls.every((c) => c.credentials === 'same-origin'))
})

test("a refusal carries the hub's own words; off or forbidden hides the item", async () => {
  const f = fakeFetch([
    { status: 400, body: { error: 'another link is already called "bee"' } },
    { status: 404, body: { error: 'off', code: 'federation_off' } },
    new TypeError('network'),
  ])
  const api = createLinksApi(f.fetch)
  await assert.rejects(api.add({ url: 'x', owner: 'y' }), (e) => e instanceof DeviceError && e.status === 400 && e.message.includes('bee'))
  await assert.rejects(api.list(), (e) => linksHidden(e))
  await assert.rejects(api.list(), (e) => e.status === 0 && !linksHidden(e))
  assert.equal(linksHidden({ status: 403 }), true)
  assert.equal(linksHidden({ status: 500 }), false)
})

test('addresses: only a full tailnet name over HTTPS', () => {
  assert.equal(normalizeUrl('papaya.tail1234.ts.net'), 'https://papaya.tail1234.ts.net')
  assert.equal(normalizeUrl(' https://Papaya.Tail1234.ts.net/ '), 'https://papaya.tail1234.ts.net')
  assert.equal(normalizeUrl('https://papaya.tail1234.ts.net:8443'), 'https://papaya.tail1234.ts.net:8443')
  for (const bad of ['http://papaya.tail1234.ts.net', 'https://example.com', 'https://papaya.ts.net', 'https://papaya.tail1234.ts.net/api', 'https://papaya.tail1234.ts.net?x', '', 'not a url']) {
    assert.equal(normalizeUrl(bad), '', bad)
  }
  assert.equal(defaultLabel('https://vel-papaya.tail99.ts.net'), 'vel-papaya')
  assert.equal(defaultLabel('nope'), '')
})

test('what is wrong with a new link before the hub is asked', () => {
  const ok = { url: 'papaya.tail1.ts.net', owner: 'v@example.com' }
  assert.equal(linkProblem(ok), '')
  assert.equal(linkProblem({ ...ok, label: 'vel' }), '')
  assert.match(linkProblem({ ...ok, url: 'example.com' }), /tailnet name/)
  assert.match(linkProblem({ ...ok, label: 'Has Space' }), /short name/)
  assert.match(linkProblem({ ...ok, owner: '' }), /owner/)
  assert.match(linkProblem({ ...ok, owner: 'tag:server' }), /owner/)
  assert.match(linkProblem(ok, { url: 'https://papaya.tail1.ts.net' }), /own address/)
})

test('status badges and how agents name a linked agent', () => {
  assert.deepEqual(statusBadge('active'), { text: 'Active', tone: 'ok' })
  assert.equal(statusBadge('waiting').tone, 'wait')
  assert.equal(statusBadge('identity').tone, 'err')
  assert.equal(statusBadge('unreachable').tone, 'err')
  assert.equal(statusBadge('???').text, 'Unknown')
  assert.equal(agentAddress('bee'), 'name@bee')
})
