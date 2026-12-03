import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { threadMachineName, hasMachineKey } from './machineName.js'
import { machineNameOf, sessionFor } from './liveState.js'
import { buildNav } from './sidebar/navModel.js'
import { buildSidebar } from './sidebar/model.js'
import { phoneSubtitle, machineMonogram } from './header/header.js'

const keyed = { id: 't_1', machine: 'node:nEXAMPLEKEY01', sshUser: 'dev', cwd: '/home/dev/app', status: 'idle', updatedAt: 1 }
const named = { ...keyed, id: 't_2', machineName: 'devbox' }
const mem = () => ({ m: new Map(), getItem(k) { return this.m.get(k) ?? null }, setItem(k, v) { this.m.set(k, v) } })

test('a thread\'s machine is named by thread.machineName, else nothing; never its key', () => {
  assert.equal(threadMachineName(named), 'devbox')
  assert.equal(threadMachineName(keyed), '')
  assert.equal(threadMachineName({ machine: 'laptop' }), '')
  assert.equal(threadMachineName({ machineName: 'node:abc' }), '')
  assert.equal(threadMachineName({ machineName: 'ssh:SHA256:x@1.2.3.4:22' }), '')
  assert.equal(threadMachineName(null), '')
})

test('no string built for a person from a thread carries "node:"', () => {
  const shell = { seq: 1, threads: [keyed, named], machines: [{ name: 'node:nEXAMPLEKEY01', online: false }] }
  const strings = []
  const nav = buildNav(shell, { machineName: (t) => machineNameOf(t, mem()), now: 2 })
  for (const r of [...nav.rows, ...nav.working, ...nav.settled]) strings.push(r.machine, r.tip, r.word, r.title, r.project)
  const side = buildSidebar(shell)
  for (const g of side.groups) strings.push(g.label, ...g.rows.map((r) => r.machine))
  for (const r of side.agents) strings.push(r.machine)
  for (const t of [keyed, named]) {
    const m = threadMachineName(t)
    strings.push(m, phoneSubtitle(m, t.cwd), machineMonogram(m), `${m || 'The machine'} is offline. Messages wait until it is back.`, sessionFor(t).host, machineNameOf(t, mem()))
  }
  const leaks = strings.filter(hasMachineKey)
  assert.deepEqual(leaks, [])
  assert.ok(strings.includes('devbox'))
})

// Every component names a thread's machine through threadMachineName: none
// reads thread.machine for display.
test('no component renders thread.machine directly', () => {
  const root = new URL('./', import.meta.url).pathname
  const files = []
  const walk = (d) => {
    for (const f of readdirSync(d)) {
      const p = join(d, f)
      if (statSync(p).isDirectory()) walk(p)
      else if (p.endsWith('.jsx')) files.push(p)
    }
  }
  walk(root)
  const bad = []
  for (const f of files) {
    readFileSync(f, 'utf8')
      .split('\n')
      .forEach((line, i) => {
        if (/\b(thread|t)\??\.machine\b(?!Name)/.test(line)) bad.push(`${f.slice(root.length)}:${i + 1}: ${line.trim()}`)
      })
  }
  assert.deepEqual(bad, [])
})
