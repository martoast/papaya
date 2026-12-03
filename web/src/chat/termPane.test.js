import { test } from 'node:test'
import assert from 'node:assert/strict'
import { DRAWER_DEFAULT, clampHeight, heightFor, rememberHeight, layoutFor, heightAt, terminalRequest } from './termPane.js'

test('a drawer on a desktop, a page below 768 px', () => {
  assert.equal(layoutFor(1280), 'drawer')
  assert.equal(layoutFor(768), 'drawer')
  assert.equal(layoutFor(767), 'page')
  assert.equal(layoutFor(390), 'page')
})

test('the drawer is 280 px by default, 180 px to 75% of the window, remembered per chat', () => {
  assert.equal(DRAWER_DEFAULT, 280)
  assert.equal(clampHeight(100, 800), 180)
  assert.equal(clampHeight(700, 800), 600)
  assert.equal(clampHeight(NaN, 800), 280)
  // The top edge dragged to y: the main column's bottom minus y.
  assert.equal(heightAt(500, 800, 800), 300)
  assert.equal(heightAt(100, 800, 800), 600)
  const mem = new Map()
  const storage = { getItem: (k) => mem.get(k) ?? null, setItem: (k, v) => mem.set(k, v) }
  assert.equal(heightFor('t_1', 800, storage), 280)
  rememberHeight('t_1', 350, storage)
  assert.equal(heightFor('t_1', 800, storage), 350)
  // A smaller window keeps it within 75%.
  assert.equal(heightFor('t_1', 400, storage), 300)
  mem.set('papaya.chat.drawer.v1', 'nope')
  assert.equal(heightFor('t_1', 800, storage), 280)
  const broken = { getItem: () => { throw new Error('denied') }, setItem: () => { throw new Error('denied') } }
  assert.equal(heightFor('t_1', 800, broken), 280)
  rememberHeight('t_1', 300, broken)
})

test('a chat terminal is asked for by thread: the hub resolves machine, account and folder', () => {
  assert.deepEqual(terminalRequest('t_1', 120, 40), { thread: 't_1', cols: 120, rows: 40 })
  assert.deepEqual(terminalRequest('t_1'), { thread: 't_1', cols: 80, rows: 24 })
})
