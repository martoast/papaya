import { test } from 'node:test'
import assert from 'node:assert/strict'
import { ENROL_CODE, cleanCode, codeProblem, refusalWords, defaultLabel, needsHttps, createDevicesApi, DeviceError } from './api.js'

const CODE = 'abcdefghijklmnopqrstuvwxyzABCDEFGHIJ0123-_x'

test('a code is 43 base64url characters; spaces and line breaks from a paste are dropped', () => {
  assert.equal(CODE.length, 43)
  assert.ok(ENROL_CODE.test(CODE))
  assert.equal(cleanCode(`  ${CODE.slice(0, 20)}\n${CODE.slice(20)}  `), CODE)
  assert.equal(codeProblem(CODE), '')
  assert.equal(codeProblem(`\n ${CODE} \n`), '')
  assert.match(codeProblem(''), /Paste the code/)
  assert.match(codeProblem(CODE.slice(1)), /43 characters; this one is 42/)
  assert.match(codeProblem(CODE.slice(1) + '='), /characters a code never has/)
  assert.match(codeProblem(CODE.slice(2) + '+/'), /characters a code never has/)
})

test('every refusal code has its words; anything else keeps the hub words', () => {
  for (const code of ['bad_code', 'needs_session', 'worker', 'not_self', 'paused', 'not_enrolled', 'forbidden']) {
    assert.ok(refusalWords(code).length > 10, code)
  }
  assert.match(refusalWords('bad_code'), /wrong, already used, or expired/)
  assert.equal(refusalWords('something_new', 'The hub said so.'), 'The hub said so.')
})

test('a default label from the browser; HTTPS is required', () => {
  assert.equal(defaultLabel('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Safari/605.1.15'), 'Safari on Mac')
  assert.equal(defaultLabel('Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36'), 'Chrome on Linux')
  assert.equal(defaultLabel('Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) Version/17.0 Mobile Safari/604.1'), 'Safari on iPhone')
  assert.equal(needsHttps({ isSecureContext: false }), true)
  assert.equal(needsHttps({ isSecureContext: true }), false)
})

function fakeFetch(answers) {
  const calls = []
  return {
    calls,
    fetch: async (url, init) => {
      calls.push({ url, method: init.method, body: init.body ? JSON.parse(init.body) : undefined, credentials: init.credentials })
      const a = answers.shift()
      if (a instanceof Error) throw a
      return { ok: a.status < 300, status: a.status, json: async () => a.body }
    },
  }
}

test('enrol sends the label and the cleaned code to this node; refusals carry their code and words', async () => {
  const f = fakeFetch([{ status: 200, body: { nodeId: 'n1', label: 'Mac' } }, { status: 403, body: { error: 'that enrolment code is not valid', code: 'bad_code' } }, { status: 503, body: { error: 'try again' } }])
  const api = createDevicesApi(f.fetch)
  assert.deepEqual(await api.enrol('n1', 'Mac', ` ${CODE}\n`), { nodeId: 'n1', label: 'Mac' })
  assert.deepEqual(f.calls[0], { url: '/api/chat/devices/n1', method: 'PUT', body: { label: 'Mac', proof: CODE }, credentials: 'same-origin' })
  await assert.rejects(api.enrol('n1', 'Mac', CODE), (e) => e instanceof DeviceError && e.code === 'bad_code' && !e.temporary && /already used/.test(e.message))
  await assert.rejects(api.enrol('n1', 'Mac', CODE), (e) => e.status === 503 && e.temporary && e.message === 'try again')
})

test('a network failure is temporary; relabel, remove and the session use their routes', async () => {
  const f = fakeFetch([new TypeError('net'), { status: 200, body: {} }, { status: 204 }, { status: 204 }])
  const api = createDevicesApi(f.fetch)
  await assert.rejects(api.list(), (e) => e.status === 0 && e.temporary)
  await api.relabel('n/2', 'Phone')
  await api.remove('n2')
  await api.mintSession()
  assert.deepEqual(f.calls.slice(1).map((c) => [c.method, c.url, c.body]), [
    ['PUT', '/api/chat/devices/n%2F2', { label: 'Phone' }],
    ['DELETE', '/api/chat/devices/n2', undefined],
    ['POST', '/api/chat/session', undefined],
  ])
})

test('the session cap is not temporary and says what to do; any other 429 may be tried again', async () => {
  const f = fakeFetch([{ status: 429, body: { error: 'too many sessions', code: 'too_many_sessions' } }, { status: 429, body: { error: 'slow down' } }])
  const api = createDevicesApi(f.fetch)
  await assert.rejects(api.mintSession(), (e) => e.code === 'too_many_sessions' && !e.temporary && /^End a session on another device first/.test(e.message))
  await assert.rejects(api.mintSession(), (e) => e.status === 429 && e.temporary)
})

test('Conductor calls: list and switch use their routes', async () => {
  const f = fakeFetch([{ status: 200, body: { devices: [{ nodeId: 'nMac', name: 'macbook', on: false }] } }, { status: 204 }, { status: 403, body: { code: 'needs_session', error: 'needs a session' } }])
  const api = createDevicesApi(f.fetch)
  assert.deepEqual(await api.voiceDevices(), { devices: [{ nodeId: 'nMac', name: 'macbook', on: false }] })
  await api.setVoiceDevice('nMac', true)
  await assert.rejects(api.setVoiceDevice('nMac', false), (e) => e.code === 'needs_session')
  assert.deepEqual(f.calls.map((c) => [c.method, c.url, c.body]), [
    ['GET', '/api/chat/voice/devices', undefined],
    ['PUT', '/api/chat/voice/devices/nMac', { on: true }],
    ['PUT', '/api/chat/voice/devices/nMac', { on: false }],
  ])
})
