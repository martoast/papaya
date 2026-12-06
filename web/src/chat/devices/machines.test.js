import { test } from 'node:test'
import assert from 'node:assert/strict'
import { buildMachineRows, selfSummary } from './machines.js'

test('selfSummary describes worker, enrolled, and not-enrolled devices in plain words', () => {
  const devices = [{ nodeId: 'nPhone', label: 'Alex iPhone', enrolledAt: 1000 }]
  assert.deepEqual(
    selfSummary({ self: { nodeId: 'nWorker', worker: true, enrolled: false }, devices, setupSelf: 'hp' }),
    {
      name: 'hp',
      status: "Runs agents · can't approve (by design)",
      canApprove: false,
      canEnrol: false,
      isWorker: true,
      enrolled: false,
      device: null,
    },
  )
  assert.deepEqual(
    selfSummary({ self: { nodeId: 'nPhone', worker: false, enrolled: true }, devices }),
    {
      name: 'Alex iPhone',
      status: 'Enrolled — can approve',
      canApprove: true,
      canEnrol: false,
      isWorker: false,
      enrolled: true,
      device: devices[0],
    },
  )
  const fresh = selfSummary({ self: { nodeId: 'nNew', worker: false, enrolled: false }, devices, ua: 'Mozilla/5.0 (iPhone)' })
  assert.equal(fresh.canEnrol, true)
  assert.equal(fresh.status, "Not enrolled — can't approve yet")
})

test('buildMachineRows merges tailnet machines and enrolled approving devices into one list', () => {
  const setupMachines = [
    { name: 'hp', os: 'linux', online: true, selected: true, user: 'hp', tailscaleSSH: true, ready: true },
    { name: 'macbook', os: 'macos', online: true, selected: false, user: '' },
  ]
  const devices = [
    { nodeId: 'nMac', label: 'macbook', enrolledBy: 'alex', enrolledAt: 1000 },
    { nodeId: 'nPhone', label: 'Alex iPhone', enrolledBy: 'alex', enrolledAt: 2000 },
  ]
  const rows = buildMachineRows({
    setupMachines,
    devices,
    self: { nodeId: 'nPhone', enrolled: true, worker: false },
    setupSelf: 'hp',
  })
  assert.equal(rows.length, 3)

  // hp runs agents -> cannot approve by design, never offers enrol
  assert.equal(rows[0].name, 'hp')
  assert.equal(rows[0].runsAgents, true)
  assert.equal(rows[0].workerBlocked, true)
  assert.equal(rows[0].canEnrolInline, false)
  assert.equal(rows[0].roleText, "Runs agents · can't approve (by design)")

  // macbook is matched with its enrolled approving device
  assert.equal(rows[1].name, 'macbook')
  assert.equal(rows[1].enrolled, true)
  assert.equal(rows[1].roleText, 'Approves')
  assert.equal(rows[1].device?.nodeId, 'nMac')

  // Alex iPhone is appended as an approving device marked as this device
  assert.equal(rows[2].name, 'Alex iPhone')
  assert.equal(rows[2].enrolled, true)
  assert.equal(rows[2].isSelf, true)
  assert.equal(rows[2].roleText, 'Approves')
})
