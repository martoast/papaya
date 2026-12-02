import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createTicker, formatElapsed, sharedTicker, TABULAR_CLASS } from './tick.js'
import { createManualClock } from '../fakes/manualClock.js'

function fakeElement() {
  const classes = new Set()
  let writes = 0
  let text = ''
  return {
    isConnected: true,
    classList: { add: (c) => classes.add(c), has: (c) => classes.has(c) },
    get textContent() {
      return text
    },
    set textContent(v) {
      writes++
      text = v
    },
    get writes() {
      return writes
    },
  }
}

test('formatElapsed says seconds, minutes and hours the way the chat does', () => {
  assert.equal(formatElapsed(0), '0 s')
  assert.equal(formatElapsed(-5), '0 s')
  assert.equal(formatElapsed(42_900), '42 s')
  assert.equal(formatElapsed(72_000), '1 m 12 s')
  assert.equal(formatElapsed(3_599_000), '59 m 59 s')
  assert.equal(formatElapsed(7_500_000), '2 h 5 m')
})

test('a registered element is written at once, then once a second, with tabular numerals', () => {
  const clock = createManualClock(10_000)
  const ticker = createTicker({ clock })
  const el = fakeElement()
  ticker.register(el, 10_000 - 41_000)
  assert.equal(el.textContent, '41 s')
  assert.ok(el.classList.has(TABULAR_CLASS))
  clock.advance(999)
  assert.equal(el.textContent, '41 s')
  clock.advance(1)
  assert.equal(el.textContent, '42 s')
  clock.advance(18_000)
  assert.equal(el.textContent, '1 m 0 s')
})

test('one timer serves every element, and it stops when the last one goes', () => {
  const clock = createManualClock()
  const ticker = createTicker({ clock })
  const a = fakeElement()
  const b = fakeElement()
  const offA = ticker.register(a, 0)
  ticker.register(b, 0)
  assert.equal(clock.pending(), 1)
  offA()
  assert.equal(ticker.size, 1)
  assert.equal(clock.pending(), 1)
  ticker.unregister(b)
  assert.equal(ticker.size, 0)
  assert.equal(clock.pending(), 0)
})

test('an element removed from the document is dropped on the next tick', () => {
  const clock = createManualClock()
  const ticker = createTicker({ clock })
  const el = fakeElement()
  ticker.register(el, 0)
  el.isConnected = false
  clock.advance(1000)
  assert.equal(ticker.size, 0)
  assert.equal(clock.pending(), 0)
  assert.equal(el.textContent, '0 s')
})

test('unchanged text is not rewritten', () => {
  const clock = createManualClock()
  const ticker = createTicker({ clock })
  const el = fakeElement()
  ticker.register(el, 0, () => 'same')
  clock.advance(5000)
  assert.equal(el.writes, 1)
})

test('sharedTicker is one ticker for the page', () => {
  assert.equal(sharedTicker(), sharedTicker())
})
