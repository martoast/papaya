import { test } from 'node:test'
import assert from 'node:assert/strict'
import { displayMachine, machineMonogram, shortFolder, phoneSubtitle, defaultOverflowItems } from './header.js'

test('displayMachine hides internal node: and ssh: identity keys', () => {
  assert.equal(displayMachine('harbor'), 'harbor')
  assert.equal(displayMachine('node:n1234'), '')
  assert.equal(displayMachine('ssh:SHA256:abc@10.0.0.1:22'), '')
  assert.equal(displayMachine(''), '')
  assert.equal(displayMachine(null), '')
})

test('machineMonogram produces 2-letter uppercase initials', () => {
  assert.equal(machineMonogram('harbor-api'), 'HA')
  assert.equal(machineMonogram('harbor'), 'HA')
  assert.equal(machineMonogram('dev_box'), 'DB')
  assert.equal(machineMonogram('x'), 'X')
  assert.equal(machineMonogram('node:n1'), '')
})

test('shortFolder collapses /home/<user> and /Users/<user> to ~', () => {
  assert.equal(shortFolder('/home/alice/projects/app'), '~/projects/app')
  assert.equal(shortFolder('/Users/bob/code'), '~/code')
  assert.equal(shortFolder('/home/alice'), '~')
  assert.equal(shortFolder('/srv/papaya'), '/srv/papaya')
  assert.equal(shortFolder(''), '')
})

test('phoneSubtitle is T3\'s "project · machine": the folder\'s last part, then the machine', () => {
  assert.equal(phoneSubtitle('harbor', '/home/alice/app'), 'app · harbor')
  assert.equal(phoneSubtitle('harbor', '/home/alice/projects/harbor-api'), 'harbor-api · harbor')
  assert.equal(phoneSubtitle('harbor', '/home/alice'), '~ · harbor')
  assert.equal(phoneSubtitle('harbor', ''), 'harbor')
  assert.equal(phoneSubtitle('node:n1', '/home/alice/app'), 'app')
  assert.equal(phoneSubtitle('', ''), '')
})

test('defaultOverflowItems lists Voice, Full screen, Machines in order (no separate Devices)', () => {
  const items = defaultOverflowItems({})
  assert.deepEqual(
    items.map((i) => [i.id, i.label]),
    [
      ['voice', 'Voice'],
      ['fullscreen', 'Full screen'],
      ['settings', 'Machines'],
    ],
  )
})
