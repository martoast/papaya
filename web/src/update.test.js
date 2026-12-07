import { test } from 'node:test'
import assert from 'node:assert/strict'

// update.js touches the DOM only when the sheet opens; its fetch side is
// checked with a stub.
test('watchUpdates: reads /api/update and reports a newer release once', async () => {
  const calls = []
  globalThis.fetch = async (url) => {
    calls.push(url)
    return { ok: true, json: async () => ({ current: '0.4.1', latest: '0.4.2', available: true, command: 'curl … | sh' }) }
  }
  const realSetInterval = globalThis.setInterval
  globalThis.setInterval = () => 0
  const { watchUpdates, updateStatus } = await import('./update.js')
  const seen = []
  watchUpdates((s) => seen.push(s.latest))
  await new Promise((r) => setTimeout(r, 0))
  globalThis.setInterval = realSetInterval
  assert.deepEqual(calls, ['/api/update'])
  assert.equal(updateStatus().available, true)
  assert.deepEqual(seen, ['0.4.2'])
})
