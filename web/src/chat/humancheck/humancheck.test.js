import { test } from 'node:test'
import assert from 'node:assert/strict'

test('the time left and the place of a touch on the picture', async () => {
  const { left, fraction } = await import('./humancheck.js')
  assert.equal(left(65_000, 0), '1:05')
  assert.equal(left(0, 5000), '0:00')
  assert.deepEqual(fraction({ clientX: 150, clientY: 60 }, { left: 100, top: 40, width: 200, height: 80 }), { x: 0.25, y: 0.25 })
  assert.deepEqual(fraction({ clientX: 0, clientY: 999 }, { left: 100, top: 40, width: 200, height: 80 }), { x: 0, y: 1 })
})

test('a check belongs only to its source and that project’s lead', async () => {
  const { sourceFor } = await import('./humancheck.js')
  const rows = [
    { id: 'a', name: 'Price check', projectId: 'p' },
    { id: 'b', projectLead: true, projectId: 'p' },
    { id: 'c', projectId: 'p' },
    { id: 'd', projectLead: true, projectId: 'q' },
  ]
  for (const check of [{ threadId: 'a' }, { threadName: 'Price-check' }]) {
    for (const id of ['a', 'b']) assert.equal(sourceFor(check, id, rows), rows[0])
    for (const id of ['c', 'd', '']) assert.equal(sourceFor(check, id, rows), null)
  }
  assert.equal(sourceFor({}, 'a', rows), null)
  assert.equal(sourceFor({ threadId: 'gone', threadName: 'Price check' }, 'a', rows), null)
  assert.equal(sourceFor({ threadName: 'Price-check' }, 'a', [...rows, { name: 'Price-check' }]), null)
})
