import { test } from 'node:test'
import assert from 'node:assert/strict'

test('the time left and the place of a touch on the picture', async () => {
  const { left, fraction } = await import('./humancheck.js')
  assert.equal(left(65_000, 0), '1:05')
  assert.equal(left(0, 5000), '0:00')
  assert.deepEqual(fraction({ clientX: 150, clientY: 60 }, { left: 100, top: 40, width: 200, height: 80 }), { x: 0.25, y: 0.25 })
  assert.deepEqual(fraction({ clientX: 0, clientY: 999 }, { left: 100, top: 40, width: 200, height: 80 }), { x: 0, y: 1 })
})
